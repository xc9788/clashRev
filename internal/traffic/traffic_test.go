package traffic

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func newTestStore(t *testing.T, mutate func(*Options)) *Store {
	t.Helper()
	dir := t.TempDir()
	opts := Options{Dir: dir, Location: time.UTC}
	if mutate != nil {
		mutate(&opts)
	}
	store, err := Open(opts)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func waitLogs(t *testing.T, store *Store, want int) []Entry {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		logs, err := store.Logs(Filter{Limit: 50})
		if err != nil {
			t.Fatalf("Logs: %v", err)
		}
		if len(logs) >= want {
			return logs
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %d traffic rows", want)
	return nil
}

func TestStoreRecordsSitesAndSummary(t *testing.T) {
	store := newTestStore(t, nil)
	now := time.Now().UTC().Add(-time.Hour)
	entries := []Entry{
		{TS: now, User: "alice", ClientIP: "192.168.1.10", ClientMAC: "aa:bb:cc:dd:ee:01", ClientName: "phone", ClientScope: "lan", Host: "www.douyin.com:443", Protocol: "HTTPS", Node: "🇯🇵 日本 01", Chain: "Proxy → 🇯🇵 日本 01", Status: "ok", Up: 100, Down: 1000, DurationMS: 20},
		{TS: now.Add(time.Minute), User: "alice", ClientIP: "192.168.1.10", ClientMAC: "aa:bb:cc:dd:ee:01", ClientName: "phone", ClientScope: "lan", Host: "api.bilibili.com:443", Protocol: "HTTPS", Node: "DIRECT", Status: "ok", Up: 200, Down: 2000, DurationMS: 30},
		{TS: now.Add(2 * time.Minute), User: "bob", ClientIP: "192.168.1.11", ClientScope: "wan", Host: "example.com:443", Status: "error", Up: 300, Down: 3000, DurationMS: 40},
	}
	for _, entry := range entries {
		store.Record(entry)
	}
	logs := waitLogs(t, store, 3)
	seen := map[string]string{}
	for _, log := range logs {
		seen[log.Host] = log.Site
	}
	if seen["www.douyin.com"] != "douyin" {
		t.Fatalf("douyin site = %q, want douyin (logs %+v)", seen["www.douyin.com"], seen)
	}
	if seen["api.bilibili.com"] != "bilibili" {
		t.Fatalf("bilibili site = %q, want bilibili", seen["api.bilibili.com"])
	}
	if seen["example.com"] != "other" {
		t.Fatalf("example.com site = %q, want other", seen["example.com"])
	}

	summary, err := store.Summary(SummaryFilter{From: now.Add(-time.Hour), To: now.Add(time.Hour), Group: "site"})
	if err != nil {
		t.Fatalf("Summary: %v", err)
	}
	sites, ok := summary.([]SiteSummary)
	if !ok {
		t.Fatalf("summary type = %T", summary)
	}
	totals := map[string]SiteSummary{}
	for _, item := range sites {
		totals[item.Site] = item
	}
	if got := totals["douyin"]; got.Down != 1000 || got.Conns != 1 {
		t.Fatalf("douyin summary = %+v", got)
	}
	if got := totals["bilibili"]; got.Up != 200 || got.Conns != 1 {
		t.Fatalf("bilibili summary = %+v", got)
	}
	if got := totals["other"]; got.Errors != 1 {
		t.Fatalf("other summary errors = %+v", got)
	}

	byIP, err := store.Summary(SummaryFilter{From: now.Add(-time.Hour), To: now.Add(time.Hour), Group: "ip"})
	if err != nil {
		t.Fatalf("Summary ip: %v", err)
	}
	ips, ok := byIP.([]IPSummary)
	if !ok || len(ips) != 2 {
		t.Fatalf("ip summary = %T %+v", byIP, byIP)
	}

	filtered, err := store.Logs(Filter{IP: "192.168.1.10", Limit: 10})
	if err != nil {
		t.Fatalf("Logs ip: %v", err)
	}
	if len(filtered) != 2 {
		t.Fatalf("ip filter rows = %d, want 2", len(filtered))
	}
	if filtered, _ := store.Logs(Filter{IP: "not-an-ip"}); len(filtered) != 0 {
		t.Fatalf("invalid ip filter returned %d rows", len(filtered))
	}
	byMAC, err := store.Logs(Filter{Query: "aa:bb:cc:dd:ee:01", Limit: 10})
	if err != nil {
		t.Fatalf("Logs mac query: %v", err)
	}
	if len(byMAC) != 2 || byMAC[0].ClientMAC != "aa:bb:cc:dd:ee:01" || byMAC[0].ClientName != "phone" {
		t.Fatalf("mac query rows = %+v", byMAC)
	}
	if byMAC[0].ClientScope != "lan" {
		t.Fatalf("client scope = %q, want lan", byMAC[0].ClientScope)
	}
	if byMAC[0].Protocol != "HTTPS" || byMAC[0].Node != "DIRECT" {
		t.Fatalf("protocol/node = %q / %q", byMAC[0].Protocol, byMAC[0].Node)
	}

	page, total, err := store.LogsPage(Filter{Limit: 2, Offset: 0})
	if err != nil {
		t.Fatalf("LogsPage: %v", err)
	}
	if total != 3 || len(page) != 2 {
		t.Fatalf("first page rows=%d total=%d", len(page), total)
	}
	next, total, err := store.LogsPage(Filter{Limit: 2, Offset: 2})
	if err != nil {
		t.Fatalf("LogsPage offset: %v", err)
	}
	if total != 3 || len(next) != 1 {
		t.Fatalf("second page rows=%d total=%d", len(next), total)
	}
	if page[1].Host == next[0].Host {
		t.Fatalf("pages overlap: %+v / %+v", page, next)
	}

	if err := store.Clear(); err != nil {
		t.Fatalf("Clear: %v", err)
	}
	if logs, _ := store.Logs(Filter{Limit: 10}); len(logs) != 0 {
		t.Fatalf("logs after clear = %d", len(logs))
	}
}

func TestCleanupExpiresDetailButKeepsSummary(t *testing.T) {
	store := newTestStore(t, nil)
	base := time.Now().UTC()
	store.now = func() time.Time { return base }
	store.Record(Entry{TS: base.Add(-25 * time.Hour), ClientIP: "10.0.0.1", Host: "old.example.com", Status: "ok", Up: 1, Down: 2})
	store.Record(Entry{TS: base.Add(-time.Hour), ClientIP: "10.0.0.2", Host: "new.example.com", Status: "ok", Up: 3, Down: 4})
	waitLogs(t, store, 1)

	store.cleanup()

	var detail int
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM traffic_conn`).Scan(&detail); err != nil {
		t.Fatalf("count detail: %v", err)
	}
	if detail != 1 {
		t.Fatalf("detail rows = %d, want 1", detail)
	}
	var summary int
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM traffic_hour`).Scan(&summary); err != nil {
		t.Fatalf("count summary: %v", err)
	}
	if summary != 2 {
		t.Fatalf("summary rows = %d, want 2 (one day old still inside 7d)", summary)
	}
}

func TestSiteRulesConfigAndGeoSite(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, siteConfigName)
	geoPath := filepath.Join(dir, "GeoSite.dat")
	writeGeoSite(t, geoPath, map[string][]geoDomain{
		"DOUYIN": {
			{typ: geoSiteRootDomain, value: "douyin.com"},
			{typ: geoSiteFull, value: "exact.test"},
		},
	})
	if err := os.WriteFile(configPath, []byte(`{
		"version": 1,
		"sites": [
			{"id": "douyin", "name": "抖音", "geosite": "DOUYIN", "domains": ["douyin.com"]},
			{"id": "custom", "name": "自定义", "domains": ["custom.test"]}
		]
	}`), 0o600); err != nil {
		t.Fatal(err)
	}
	rules := newSiteRules(siteRulesOptions{configPath: configPath, geoSitePath: geoPath})
	if err := rules.load(); err != nil {
		t.Fatalf("load: %v", err)
	}
	cases := map[string]string{
		"www.douyin.com":   "douyin",
		"exact.test":       "douyin",
		"sub.exact.test":   "other", // full rule only covers the exact host
		"api.custom.test":  "custom",
		"www.bilibili.com": "bilibili", // built-in fallback
		"example.org":      "other",
	}
	for host, want := range cases {
		if got := rules.classify(host); got != want {
			t.Errorf("classify(%q) = %q, want %q", host, got, want)
		}
	}
}

func TestRemoteSiteRules(t *testing.T) {
	var requestCount atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestCount.Add(1)
		if r.Header.Get("If-None-Match") == `"v1"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"v1"`)
		_, _ = w.Write([]byte(`{"version":1,"sites":[{"id":"remote","name":"远端","domains":["remote.test"]}]}`))
	}))
	defer server.Close()

	dir := t.TempDir()
	configPath := filepath.Join(dir, siteConfigName)
	if err := os.WriteFile(configPath, []byte(`{"version":1,"remote_url":"`+server.URL+`","refresh_hours":24,"sites":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	rules := newSiteRules(siteRulesOptions{configPath: configPath})
	if err := rules.load(); err != nil {
		t.Fatalf("load: %v", err)
	}
	if err := rules.refreshRemote(context.Background()); err != nil {
		t.Fatalf("refreshRemote: %v", err)
	}
	if got := rules.classify("a.remote.test"); got != "remote" {
		t.Fatalf("remote site = %q, want remote", got)
	}
	if err := rules.refreshRemote(context.Background()); err != nil {
		t.Fatalf("refreshRemote 304: %v", err)
	}
	if got := requestCount.Load(); got != 2 {
		t.Fatalf("request count = %d, want 2", got)
	}
}

func TestMigrationAddsDeviceColumns(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, databaseName)
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatalf("open legacy db: %v", err)
	}
	legacy := []string{
		`CREATE TABLE traffic_conn (
			id INTEGER PRIMARY KEY, ts INTEGER NOT NULL, client_ip BLOB NOT NULL,
			user TEXT NOT NULL, host TEXT NOT NULL, site TEXT NOT NULL,
			status TEXT NOT NULL, up INTEGER NOT NULL, down INTEGER NOT NULL, ms INTEGER NOT NULL
		)`,
		`CREATE TABLE traffic_hour (
			hour INTEGER NOT NULL, client_ip BLOB NOT NULL, site TEXT NOT NULL,
			up INTEGER NOT NULL, down INTEGER NOT NULL, conns INTEGER NOT NULL, errors INTEGER NOT NULL,
			PRIMARY KEY (hour, client_ip, site)
		) WITHOUT ROWID`,
		`PRAGMA user_version = 1`,
	}
	for _, stmt := range legacy {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("create legacy schema: %v", err)
		}
	}
	if _, err := db.Exec(`INSERT INTO traffic_conn(ts, client_ip, user, host, site, status, up, down, ms)
		VALUES(?, ?, 'alice', 'example.com', 'other', 'ok', 1, 2, 3)`, time.Now().Unix(), []byte{192, 168, 1, 10}); err != nil {
		t.Fatalf("insert legacy row: %v", err)
	}
	_ = db.Close()

	store, err := Open(Options{Dir: dir, Location: time.UTC})
	if err != nil {
		t.Fatalf("Open after migration: %v", err)
	}
	defer store.Close()
	logs := waitLogs(t, store, 1)
	if logs[0].ClientMAC != "" || logs[0].ClientScope != "" || logs[0].Protocol != "" || logs[0].Node != "" || logs[0].Group != "" || logs[0].Chain != "" {
		t.Fatalf("legacy row should have empty new fields: %+v", logs[0])
	}

	store.Record(Entry{TS: time.Now(), User: "bob", ClientIP: "192.168.1.20", ClientMAC: "aa:bb:cc:dd:ee:02", ClientName: "tv", ClientScope: "lan", Host: "example.org", Protocol: "HTTPS", Node: "🇯🇵 日本 01", Group: "Proxy", Chain: "Proxy → 🇯🇵 日本 01", Status: "ok"})
	logs = waitLogs(t, store, 2)
	if logs[0].ClientMAC != "aa:bb:cc:dd:ee:02" || logs[0].ClientName != "tv" || logs[0].ClientScope != "lan" {
		t.Fatalf("new row device fields = %+v", logs[0])
	}
	if logs[0].Protocol != "HTTPS" || logs[0].Node != "🇯🇵 日本 01" || logs[0].Group != "Proxy" || logs[0].Chain != "Proxy → 🇯🇵 日本 01" {
		t.Fatalf("new row protocol/node/chain = %+v", logs[0])
	}
}

func TestMigrationAddsProtocolColumnsFromV2(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, databaseName)
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatalf("open legacy db: %v", err)
	}
	legacy := []string{
		`CREATE TABLE traffic_conn (
			id INTEGER PRIMARY KEY, ts INTEGER NOT NULL, client_ip BLOB NOT NULL,
			client_mac TEXT NOT NULL DEFAULT '', client_name TEXT NOT NULL DEFAULT '',
			client_scope TEXT NOT NULL DEFAULT '', user TEXT NOT NULL, host TEXT NOT NULL,
			site TEXT NOT NULL, status TEXT NOT NULL, up INTEGER NOT NULL,
			down INTEGER NOT NULL, ms INTEGER NOT NULL
		)`,
		`CREATE TABLE traffic_hour (
			hour INTEGER NOT NULL, client_ip BLOB NOT NULL, site TEXT NOT NULL,
			up INTEGER NOT NULL, down INTEGER NOT NULL, conns INTEGER NOT NULL, errors INTEGER NOT NULL,
			PRIMARY KEY (hour, client_ip, site)
		) WITHOUT ROWID`,
		`PRAGMA user_version = 2`,
	}
	for _, stmt := range legacy {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("create legacy schema: %v", err)
		}
	}
	if _, err := db.Exec(`INSERT INTO traffic_conn(ts, client_ip, user, host, site, status, up, down, ms)
		VALUES(?, ?, 'alice', 'old.example.com', 'other', 'ok', 1, 2, 3)`, time.Now().Unix(), []byte{192, 168, 1, 10}); err != nil {
		t.Fatalf("insert legacy row: %v", err)
	}
	_ = db.Close()

	store, err := Open(Options{Dir: dir, Location: time.UTC})
	if err != nil {
		t.Fatalf("Open after migration: %v", err)
	}
	defer store.Close()
	logs := waitLogs(t, store, 1)
	if logs[0].Host != "old.example.com" || logs[0].Protocol != "" || logs[0].Node != "" {
		t.Fatalf("legacy v2 row = %+v", logs[0])
	}

	store.Record(Entry{TS: time.Now(), User: "bob", ClientIP: "192.168.1.20", Host: "new.example.com", Protocol: "QUIC", Node: "DIRECT", Status: "ok"})
	logs = waitLogs(t, store, 2)
	if logs[0].Protocol != "QUIC" || logs[0].Node != "DIRECT" {
		t.Fatalf("new v2 migration row = %+v", logs[0])
	}
}

func TestMigrationHealsPartialSchema(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, databaseName)
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatalf("open legacy db: %v", err)
	}
	legacy := []string{
		// A start was interrupted after adding `protocol`: the version stamp
		// still says 2 and `node` / `chain` are missing.
		`CREATE TABLE traffic_conn (
			id INTEGER PRIMARY KEY, ts INTEGER NOT NULL, client_ip BLOB NOT NULL,
			client_mac TEXT NOT NULL DEFAULT '', client_name TEXT NOT NULL DEFAULT '',
			client_scope TEXT NOT NULL DEFAULT '', user TEXT NOT NULL, host TEXT NOT NULL,
			protocol TEXT NOT NULL DEFAULT '',
			site TEXT NOT NULL, status TEXT NOT NULL, up INTEGER NOT NULL,
			down INTEGER NOT NULL, ms INTEGER NOT NULL
		)`,
		`CREATE TABLE traffic_hour (
			hour INTEGER NOT NULL, client_ip BLOB NOT NULL, site TEXT NOT NULL,
			up INTEGER NOT NULL, down INTEGER NOT NULL, conns INTEGER NOT NULL, errors INTEGER NOT NULL,
			PRIMARY KEY (hour, client_ip, site)
		) WITHOUT ROWID`,
		`PRAGMA user_version = 2`,
	}
	for _, stmt := range legacy {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("create legacy schema: %v", err)
		}
	}
	_ = db.Close()

	store, err := Open(Options{Dir: dir, Location: time.UTC})
	if err != nil {
		t.Fatalf("Open after partial migration: %v", err)
	}
	defer store.Close()

	var version int
	if err := store.db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		t.Fatalf("read user_version: %v", err)
	}
	if version != schemaVersion {
		t.Fatalf("user_version = %d, want %d", version, schemaVersion)
	}
	store.Record(Entry{TS: time.Now(), User: "alice", ClientIP: "192.168.1.10", Host: "example.com:443", Protocol: "HTTPS", Node: "DIRECT", Chain: "DIRECT", Status: "ok"})
	logs := waitLogs(t, store, 1)
	if logs[0].Protocol != "HTTPS" || logs[0].Node != "DIRECT" || logs[0].Chain != "DIRECT" {
		t.Fatalf("healed row = %+v", logs[0])
	}
}
