// Package traffic persists forwarded connection summaries in a local SQLite
// database. Per-connection rows are kept for a short debugging window while
// hourly aggregates power the seven-day traffic report.
package traffic

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite"
)

const (
	// DetailRetention is how long individual connection rows are kept.
	DetailRetention = 24 * time.Hour
	// SummaryRetention is how long hourly aggregates are kept.
	SummaryRetention = 7 * 24 * time.Hour

	maxDetailRows  = 1000
	batchSize      = 256
	flushInterval  = 500 * time.Millisecond
	queueSize      = 4096
	cleanupPeriod  = time.Hour
	schemaVersion  = 4
	databaseName   = "traffic.db"
	siteConfigName = "traffic-sites.json"
)

// Entry is one forwarded connection. ClientIP must be a bare address (no
// port); Host is the target host name when the proxy protocol exposed one.
type Entry struct {
	TS         time.Time `json:"ts"`
	User       string    `json:"user"`
	ClientIP   string    `json:"client_ip"`
	ClientMAC  string    `json:"client_mac,omitempty"`
	ClientName string    `json:"client_name,omitempty"`
	// ClientScope is "lan" for a directly attached client (MAC observable)
	// and "wan" for one that only reaches the proxy through a router.
	ClientScope string `json:"client_scope,omitempty"`
	Host        string `json:"host"`
	// Protocol is the target application protocol (HTTPS/HTTP/QUIC/DNS/TCP…).
	Protocol string `json:"protocol,omitempty"`
	// Node is the proxy node that actually carried the connection, Group is
	// the outermost policy group that selected it, and Chain is the full
	// kernel path from the group down to the node. They are empty when the
	// kernel did not expose the connection (e.g. a very short explicit-proxy
	// connection).
	Node       string `json:"node,omitempty"`
	Group      string `json:"group,omitempty"`
	Chain      string `json:"chain,omitempty"`
	Site       string `json:"site"`
	Status     string `json:"status"`
	Up         int64  `json:"up"`
	Down       int64  `json:"down"`
	DurationMS int64  `json:"duration_ms"`
}

// Filter selects recent detail rows.
type Filter struct {
	IP     string
	User   string
	Site   string
	Status string
	Query  string
	From   time.Time
	To     time.Time
	Offset int
	Limit  int
}

// SummaryFilter selects hourly aggregates.
type SummaryFilter struct {
	IP    string
	Site  string
	From  time.Time
	To    time.Time
	Group string // site (default), ip or day
}

// SiteSummary is one row of the seven-day traffic report.
type SiteSummary struct {
	Site   string `json:"site"`
	Name   string `json:"name"`
	Up     int64  `json:"up"`
	Down   int64  `json:"down"`
	Conns  int64  `json:"conns"`
	Errors int64  `json:"errors"`
}

// IPSummary aggregates traffic per client address.
type IPSummary struct {
	IP     string `json:"ip"`
	Up     int64  `json:"up"`
	Down   int64  `json:"down"`
	Conns  int64  `json:"conns"`
	Errors int64  `json:"errors"`
}

// DaySummary aggregates traffic per calendar day in local time.
type DaySummary struct {
	Day    string `json:"day"`
	Up     int64  `json:"up"`
	Down   int64  `json:"down"`
	Conns  int64  `json:"conns"`
	Errors int64  `json:"errors"`
}

// Options configures the traffic store.
type Options struct {
	Dir      string
	GeoSite  string
	Logger   *slog.Logger
	Location *time.Location
}

// Store owns the SQLite database and the asynchronous writer.
type Store struct {
	db     *sql.DB
	log    *slog.Logger
	sites  *siteRules
	queue  chan Entry
	closed atomic.Bool
	drops  atomic.Int64
	now    func() time.Time
	loc    *time.Location

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// Open creates or opens the traffic database in dir.
func Open(opts Options) (*Store, error) {
	if strings.TrimSpace(opts.Dir) == "" {
		return nil, errors.New("traffic data directory is empty")
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Location == nil {
		opts.Location = time.Local
	}
	if err := os.MkdirAll(opts.Dir, 0o700); err != nil {
		return nil, fmt.Errorf("create traffic directory: %w", err)
	}
	path := filepath.Join(opts.Dir, databaseName)
	dsn := "file:" + path +
		"?_pragma=journal_mode(WAL)" +
		"&_pragma=synchronous(NORMAL)" +
		"&_pragma=busy_timeout(5000)" +
		"&_pragma=temp_store(MEMORY)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open traffic database: %w", err)
	}
	// WAL permits concurrent readers; the writer still serialises through a
	// single transaction at a time.
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(4)
	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("ping traffic database: %w", err)
	}
	// The database contains client addresses, so keep it private even though
	// the parent directory is already 0700.
	for _, name := range []string{path, path + "-wal", path + "-shm"} {
		_ = os.Chmod(name, 0o600)
	}
	if err := migrate(db); err != nil {
		_ = db.Close()
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &Store{
		db:     db,
		log:    opts.Logger,
		queue:  make(chan Entry, queueSize),
		now:    time.Now,
		loc:    opts.Location,
		ctx:    ctx,
		cancel: cancel,
	}
	s.sites = newSiteRules(siteRulesOptions{
		configPath:  filepath.Join(opts.Dir, siteConfigName),
		geoSitePath: opts.GeoSite,
		logger:      opts.Logger,
	})
	if err := s.sites.load(); err != nil {
		opts.Logger.Warn("加载流量站点规则失败，已使用内置规则", "error", err)
		if rebuildErr := s.sites.rebuild(); rebuildErr != nil {
			opts.Logger.Warn("初始化内置流量站点规则失败", "error", rebuildErr)
		}
	}
	s.wg.Add(1)
	go s.writerLoop()
	s.wg.Add(1)
	go s.maintenanceLoop()
	go func() {
		if err := s.sites.refreshRemoteIfDue(ctx); err != nil {
			s.log.Warn("拉取流量站点规则失败", "error", err)
		}
	}()
	s.cleanup()
	return s, nil
}

func migrate(db *sql.DB) error {
	var version int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		return fmt.Errorf("read schema version: %w", err)
	}
	if version > schemaVersion {
		return fmt.Errorf("traffic schema version %d is newer than supported version %d", version, schemaVersion)
	}
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS traffic_conn (
			id INTEGER PRIMARY KEY,
			ts INTEGER NOT NULL,
			client_ip BLOB NOT NULL,
			client_mac TEXT NOT NULL DEFAULT '',
			client_name TEXT NOT NULL DEFAULT '',
			client_scope TEXT NOT NULL DEFAULT '',
			user TEXT NOT NULL,
			host TEXT NOT NULL,
			protocol TEXT NOT NULL DEFAULT '',
			node TEXT NOT NULL DEFAULT '',
			group_name TEXT NOT NULL DEFAULT '',
			chain TEXT NOT NULL DEFAULT '',
			site TEXT NOT NULL,
			status TEXT NOT NULL,
			up INTEGER NOT NULL,
			down INTEGER NOT NULL,
			ms INTEGER NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_traffic_conn_ts ON traffic_conn(ts)`,
		`CREATE INDEX IF NOT EXISTS idx_traffic_conn_ip_ts ON traffic_conn(client_ip, ts)`,
		`CREATE TABLE IF NOT EXISTS traffic_hour (
			hour INTEGER NOT NULL,
			client_ip BLOB NOT NULL,
			site TEXT NOT NULL,
			up INTEGER NOT NULL,
			down INTEGER NOT NULL,
			conns INTEGER NOT NULL,
			errors INTEGER NOT NULL,
			PRIMARY KEY (hour, client_ip, site)
		) WITHOUT ROWID`,
		`CREATE INDEX IF NOT EXISTS idx_traffic_hour_ip ON traffic_hour(client_ip, hour)`,
		`CREATE INDEX IF NOT EXISTS idx_traffic_hour_site ON traffic_hour(site, hour)`,
	}
	for _, stmt := range stmts {
		if _, err := db.Exec(stmt); err != nil {
			return fmt.Errorf("migrate traffic database: %w", err)
		}
	}
	// Add every historical column that is missing instead of trusting the
	// version number alone. This keeps the upgrade safe if an earlier start was
	// interrupted between two ALTER TABLE statements: the next start simply
	// adds the remaining columns and stamps the new version.
	wanted := []struct {
		name string
		ddl  string
	}{
		{"client_mac", `ALTER TABLE traffic_conn ADD COLUMN client_mac TEXT NOT NULL DEFAULT ''`},
		{"client_name", `ALTER TABLE traffic_conn ADD COLUMN client_name TEXT NOT NULL DEFAULT ''`},
		{"client_scope", `ALTER TABLE traffic_conn ADD COLUMN client_scope TEXT NOT NULL DEFAULT ''`},
		{"protocol", `ALTER TABLE traffic_conn ADD COLUMN protocol TEXT NOT NULL DEFAULT ''`},
		{"node", `ALTER TABLE traffic_conn ADD COLUMN node TEXT NOT NULL DEFAULT ''`},
		{"group_name", `ALTER TABLE traffic_conn ADD COLUMN group_name TEXT NOT NULL DEFAULT ''`},
		{"chain", `ALTER TABLE traffic_conn ADD COLUMN chain TEXT NOT NULL DEFAULT ''`},
	}
	existing, err := tableColumns(db, "traffic_conn")
	if err != nil {
		return err
	}
	for _, column := range wanted {
		if _, ok := existing[column.name]; ok {
			continue
		}
		if _, err := db.Exec(column.ddl); err != nil {
			// Tolerate a concurrent/partially applied migration that won the
			// race between our check and the ALTER.
			if now, checkErr := tableColumns(db, "traffic_conn"); checkErr == nil {
				if _, ok := now[column.name]; ok {
					continue
				}
			}
			return fmt.Errorf("migrate traffic database to schema %d: %w", schemaVersion, err)
		}
	}
	if _, err := db.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, schemaVersion)); err != nil {
		return fmt.Errorf("write schema version: %w", err)
	}
	return nil
}

// tableColumns returns the column names of a table. The database schema is
// small and fixed, so the returned set is enough for idempotent migrations.
func tableColumns(db *sql.DB, table string) (map[string]struct{}, error) {
	rows, err := db.Query(`PRAGMA table_info(` + table + `)`)
	if err != nil {
		return nil, fmt.Errorf("read %s columns: %w", table, err)
	}
	defer rows.Close()
	out := map[string]struct{}{}
	for rows.Next() {
		var (
			cid        int
			name       string
			kind       string
			notNull    int
			defaultV   any
			primaryKey int
		)
		if err := rows.Scan(&cid, &name, &kind, &notNull, &defaultV, &primaryKey); err != nil {
			return nil, fmt.Errorf("scan %s columns: %w", table, err)
		}
		out[name] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read %s columns: %w", table, err)
	}
	return out, nil
}

// Record enqueues one connection summary. It never blocks the proxy data path;
// when the queue is full the row is dropped and counted.
func (s *Store) Record(entry Entry) {
	if s == nil || s.closed.Load() {
		return
	}
	if entry.TS.IsZero() {
		entry.TS = s.now()
	}
	select {
	case s.queue <- entry:
	default:
		s.drops.Add(1)
	}
}

func (s *Store) writerLoop() {
	defer s.wg.Done()
	ticker := time.NewTicker(flushInterval)
	defer ticker.Stop()
	batch := make([]Entry, 0, batchSize)
	flush := func() {
		if len(batch) == 0 {
			return
		}
		if err := s.writeBatch(batch); err != nil {
			s.log.Warn("写入流量记录失败", "rows", len(batch), "error", err)
		}
		batch = batch[:0]
	}
	for {
		select {
		case entry := <-s.queue:
			batch = append(batch, entry)
			if len(batch) >= batchSize {
				flush()
			}
		case <-ticker.C:
			flush()
		case <-s.ctx.Done():
			for {
				select {
				case entry := <-s.queue:
					batch = append(batch, entry)
					if len(batch) >= batchSize {
						flush()
					}
				default:
					flush()
					return
				}
			}
		}
	}
}

func (s *Store) writeBatch(batch []Entry) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	connStmt, err := tx.Prepare(`INSERT INTO traffic_conn(ts, client_ip, client_mac, client_name, client_scope, user, host, protocol, node, group_name, chain, site, status, up, down, ms)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	defer connStmt.Close()
	hourStmt, err := tx.Prepare(`INSERT INTO traffic_hour(hour, client_ip, site, up, down, conns, errors)
		VALUES(?, ?, ?, ?, ?, 1, ?)
		ON CONFLICT(hour, client_ip, site) DO UPDATE SET
			up = up + excluded.up,
			down = down + excluded.down,
			conns = conns + 1,
			errors = errors + excluded.errors`)
	if err != nil {
		return err
	}
	defer hourStmt.Close()
	for _, entry := range batch {
		ts := entry.TS
		if ts.IsZero() {
			ts = s.now()
		}
		host := normalizeHost(entry.Host)
		site := s.sites.classify(host)
		ip := ipBytes(entry.ClientIP)
		user := strings.TrimSpace(entry.User)
		if user == "" {
			user = "anonymous"
		}
		status := strings.TrimSpace(entry.Status)
		if status == "" {
			status = "ok"
		}
		var errors int64
		if status != "ok" {
			errors = 1
		}
		unix := ts.Unix()
		hour := unix / 3600
		protocol := strings.TrimSpace(entry.Protocol)
		node := strings.TrimSpace(entry.Node)
		group := strings.TrimSpace(entry.Group)
		chain := strings.TrimSpace(entry.Chain)
		if _, err := connStmt.Exec(unix, ip, entry.ClientMAC, entry.ClientName, entry.ClientScope, user, host, protocol, node, group, chain, site, status, entry.Up, entry.Down, entry.DurationMS); err != nil {
			return err
		}
		if _, err := hourStmt.Exec(hour, ip, site, entry.Up, entry.Down, errors); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) maintenanceLoop() {
	defer s.wg.Done()
	ticker := time.NewTicker(cleanupPeriod)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			s.cleanup()
			s.sites.reloadIfChanged()
			_ = s.sites.refreshRemoteIfDue(s.ctx)
		case <-s.ctx.Done():
			return
		}
	}
}

func (s *Store) cleanup() {
	now := s.now()
	detailCutoff := now.Add(-DetailRetention).Unix()
	summaryCutoff := now.Add(-SummaryRetention).Unix() / 3600
	res, err := s.db.Exec(`DELETE FROM traffic_conn WHERE ts < ?`, detailCutoff)
	if err != nil {
		s.log.Warn("清理流量明细失败", "error", err)
	} else if rows, _ := res.RowsAffected(); rows > 0 {
		s.log.Info("已清理过期流量明细", "rows", rows)
	}
	res, err = s.db.Exec(`DELETE FROM traffic_hour WHERE hour < ?`, summaryCutoff)
	if err != nil {
		s.log.Warn("清理流量汇总失败", "error", err)
	} else if rows, _ := res.RowsAffected(); rows > 0 {
		s.log.Info("已清理过期流量汇总", "rows", rows)
	}
	_, _ = s.db.Exec(`PRAGMA wal_checkpoint(PASSIVE)`)
}

// Close flushes pending rows and closes the database.
func (s *Store) Close() error {
	if s == nil {
		return nil
	}
	if s.closed.Swap(true) {
		return nil
	}
	s.cancel()
	s.wg.Wait()
	_, _ = s.db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`)
	return s.db.Close()
}

// Logs returns detail rows, newest first.
func (s *Store) Logs(filter Filter) ([]Entry, error) {
	out, _, err := s.LogsPage(filter)
	return out, err
}

// LogsPage returns one page of detail rows plus the total number of rows that
// match the filter (ignoring the page window).
func (s *Store) LogsPage(filter Filter) ([]Entry, int, error) {
	limit := filter.Limit
	if limit <= 0 {
		limit = 200
	}
	if limit > maxDetailRows {
		limit = maxDetailRows
	}
	offset := filter.Offset
	if offset < 0 {
		offset = 0
	}
	clause, args, empty := s.logWhere(filter)
	if empty {
		return []Entry{}, 0, nil
	}
	var total int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM traffic_conn`+clause, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	queryArgs := append(append([]any(nil), args...), limit, offset)
	sqlText := `SELECT ts, client_ip, client_mac, client_name, client_scope, user, host, protocol, node, group_name, chain, site, status, up, down, ms FROM traffic_conn` +
		clause + ` ORDER BY ts DESC, id DESC LIMIT ? OFFSET ?`
	rows, err := s.db.Query(sqlText, queryArgs...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := make([]Entry, 0, limit)
	for rows.Next() {
		var (
			ts    int64
			ip    []byte
			entry Entry
			durMS int64
		)
		if err := rows.Scan(&ts, &ip, &entry.ClientMAC, &entry.ClientName, &entry.ClientScope, &entry.User, &entry.Host, &entry.Protocol, &entry.Node, &entry.Group, &entry.Chain, &entry.Site, &entry.Status, &entry.Up, &entry.Down, &durMS); err != nil {
			return nil, 0, err
		}
		entry.TS = time.Unix(ts, 0).In(s.loc)
		entry.ClientIP = formatIP(ip)
		entry.DurationMS = durMS
		out = append(out, entry)
	}
	return out, total, rows.Err()
}

// logWhere builds the shared WHERE clause used by paging and counting.
func (s *Store) logWhere(filter Filter) (string, []any, bool) {
	var where []string
	var args []any
	if ip := parseIP(filter.IP); ip.IsValid() {
		where = append(where, "client_ip = ?")
		args = append(args, ip.AsSlice())
	} else if strings.TrimSpace(filter.IP) != "" {
		return "", nil, true
	}
	if user := strings.TrimSpace(filter.User); user != "" {
		where = append(where, "user = ?")
		args = append(args, user)
	}
	if site := strings.TrimSpace(filter.Site); site != "" {
		where = append(where, "site = ?")
		args = append(args, site)
	}
	if status := strings.TrimSpace(filter.Status); status != "" {
		where = append(where, "status = ?")
		args = append(args, status)
	}
	if query := strings.ToLower(strings.TrimSpace(filter.Query)); query != "" {
		where = append(where, `(instr(lower(user), ?) > 0 OR instr(lower(host), ?) > 0 OR instr(lower(site), ?) > 0 OR instr(lower(status), ?) > 0 OR instr(lower(client_mac), ?) > 0 OR instr(lower(client_name), ?) > 0 OR instr(lower(protocol), ?) > 0 OR instr(lower(node), ?) > 0 OR instr(lower(group_name), ?) > 0 OR instr(lower(chain), ?) > 0)`)
		args = append(args, query, query, query, query, query, query, query, query, query, query)
	}
	from, to := filter.From, filter.To
	if from.IsZero() {
		from = s.now().Add(-DetailRetention)
	}
	if to.IsZero() {
		to = s.now()
	}
	where = append(where, "ts >= ?", "ts <= ?")
	args = append(args, from.Unix(), to.Unix())
	return " WHERE " + strings.Join(where, " AND "), args, false
}

// Summary returns hourly aggregates grouped by site, client IP or day.
func (s *Store) Summary(filter SummaryFilter) (any, error) {
	from := filter.From
	if from.IsZero() {
		from = s.now().Add(-SummaryRetention)
	}
	to := filter.To
	if to.IsZero() {
		to = s.now()
	}
	var where []string
	var args []any
	where = append(where, "hour >= ?", "hour <= ?")
	args = append(args, from.Unix()/3600, to.Unix()/3600)
	if ip := parseIP(filter.IP); ip.IsValid() {
		where = append(where, "client_ip = ?")
		args = append(args, ip.AsSlice())
	} else if strings.TrimSpace(filter.IP) != "" {
		return emptySummary(filter.Group), nil
	}
	if site := strings.TrimSpace(filter.Site); site != "" {
		where = append(where, "site = ?")
		args = append(args, site)
	}
	clause := " WHERE " + strings.Join(where, " AND ")
	switch strings.ToLower(strings.TrimSpace(filter.Group)) {
	case "ip":
		rows, err := s.db.Query(`SELECT client_ip, SUM(up), SUM(down), SUM(conns), SUM(errors) FROM traffic_hour`+
			clause+` GROUP BY client_ip ORDER BY SUM(up + down) DESC LIMIT 200`, args...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		out := make([]IPSummary, 0, 16)
		for rows.Next() {
			var (
				ip  []byte
				row IPSummary
			)
			if err := rows.Scan(&ip, &row.Up, &row.Down, &row.Conns, &row.Errors); err != nil {
				return nil, err
			}
			row.IP = formatIP(ip)
			out = append(out, row)
		}
		return out, rows.Err()
	case "day":
		rows, err := s.db.Query(`SELECT hour, SUM(up), SUM(down), SUM(conns), SUM(errors) FROM traffic_hour`+
			clause+` GROUP BY hour ORDER BY hour ASC`, args...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		grouped := make(map[string]*DaySummary, 8)
		order := make([]string, 0, 8)
		for rows.Next() {
			var (
				hour                  int64
				up, down, conns, errs int64
			)
			if err := rows.Scan(&hour, &up, &down, &conns, &errs); err != nil {
				return nil, err
			}
			day := time.Unix(hour*3600, 0).In(s.loc).Format("2006-01-02")
			item := grouped[day]
			if item == nil {
				item = &DaySummary{Day: day}
				grouped[day] = item
				order = append(order, day)
			}
			item.Up += up
			item.Down += down
			item.Conns += conns
			item.Errors += errs
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
		out := make([]DaySummary, 0, len(order))
		for _, day := range order {
			out = append(out, *grouped[day])
		}
		return out, nil
	default:
		rows, err := s.db.Query(`SELECT site, SUM(up), SUM(down), SUM(conns), SUM(errors) FROM traffic_hour`+
			clause+` GROUP BY site ORDER BY SUM(up + down) DESC`, args...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		out := make([]SiteSummary, 0, 16)
		for rows.Next() {
			var row SiteSummary
			if err := rows.Scan(&row.Site, &row.Up, &row.Down, &row.Conns, &row.Errors); err != nil {
				return nil, err
			}
			row.Name = s.sites.name(row.Site)
			out = append(out, row)
		}
		return out, rows.Err()
	}
}

func emptySummary(group string) any {
	switch strings.ToLower(group) {
	case "ip":
		return []IPSummary{}
	case "day":
		return []DaySummary{}
	default:
		return []SiteSummary{}
	}
}

// Clear removes all detail and aggregate rows.
func (s *Store) Clear() error {
	if _, err := s.db.Exec(`DELETE FROM traffic_conn`); err != nil {
		return err
	}
	if _, err := s.db.Exec(`DELETE FROM traffic_hour`); err != nil {
		return err
	}
	_, _ = s.db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`)
	return nil
}

// Sites returns the effective site rules for filters and the settings UI.
func (s *Store) Sites() SitesConfig {
	return s.sites.config()
}

// SaveSites persists local site-rule overrides and reloads the classifier.
func (s *Store) SaveSites(input SitesConfig) error {
	return s.sites.save(input)
}

// RefreshSites fetches the configured remote rule file immediately.
func (s *Store) RefreshSites(ctx context.Context) error {
	return s.sites.refreshRemote(ctx)
}

// ReloadSites re-reads local rules and the GeoSite file.
func (s *Store) ReloadSites() {
	s.sites.reloadIfChanged()
}

func (s *Store) Dropped() int64 { return s.drops.Load() }

func normalizeHost(host string) string {
	host = strings.TrimSpace(host)
	if host == "" {
		return "—"
	}
	if strings.Contains(host, "://") {
		if u, err := urlParse(host); err == nil {
			host = u
		}
	}
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	host = strings.TrimSuffix(host, ".")
	return strings.ToLower(host)
}

func parseIP(value string) netip.Addr {
	value = strings.TrimSpace(value)
	if value == "" {
		return netip.Addr{}
	}
	if host, _, err := net.SplitHostPort(value); err == nil {
		value = host
	}
	value = strings.Trim(value, "[]")
	addr, err := netip.ParseAddr(value)
	if err != nil {
		return netip.Addr{}
	}
	return addr.Unmap()
}

func ipBytes(value string) []byte {
	addr := parseIP(value)
	if !addr.IsValid() {
		return []byte{}
	}
	return addr.AsSlice()
}

func formatIP(raw []byte) string {
	switch len(raw) {
	case 4, 16:
		if addr, ok := netip.AddrFromSlice(raw); ok {
			return addr.Unmap().String()
		}
	}
	return ""
}

// urlParse is a tiny indirection so tests can avoid pulling net/url logic into
// the hot path; it only accepts absolute URLs with a host.
func urlParse(value string) (string, error) {
	idx := strings.Index(value, "://")
	if idx < 0 {
		return value, errors.New("not a url")
	}
	rest := value[idx+3:]
	if slash := strings.IndexAny(rest, "/?#"); slash >= 0 {
		rest = rest[:slash]
	}
	if rest == "" {
		return value, errors.New("no host")
	}
	return rest, nil
}
