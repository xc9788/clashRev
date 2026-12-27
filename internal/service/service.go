// Package service implements ClashRev's application logic: source lifecycle,
// refresh scheduling, health probing, profile generation and stable
// subscription endpoints.
package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"clashrev/internal/builder"
	"clashrev/internal/config"
	"clashrev/internal/core"
	"clashrev/internal/device"
	"clashrev/internal/fetch"
	"clashrev/internal/gateway"
	"clashrev/internal/health"
	"clashrev/internal/model"
	"clashrev/internal/netgate"
	"clashrev/internal/store"
	"clashrev/internal/traffic"
)

var (
	ErrNotFound = errors.New("not found")
	ErrConflict = errors.New("conflict")
	ErrInvalid  = errors.New("invalid")
	// ErrUpstream marks failures caused by the subscription provider: an HTTP
	// error status, a transport failure or a body that is not a valid Clash
	// document. The API reports these as 502 with the provider's message
	// instead of a misleading "internal error".
	ErrUpstream = errors.New("upstream error")
)

// upstreamFailure keeps the provider's original message while also matching
// ErrUpstream, so callers can classify the failure without losing detail.
type upstreamFailure struct{ err error }

func (e *upstreamFailure) Error() string { return e.err.Error() }
func (e *upstreamFailure) Unwrap() []error {
	return []error{ErrUpstream, e.err}
}

func wrapUpstream(err error) error {
	if err == nil {
		return nil
	}
	return &upstreamFailure{err: err}
}

// Error is an API-safe domain error.
type Error struct {
	Kind    error
	Message string
}

func (e *Error) Error() string { return e.Message }
func (e *Error) Unwrap() error { return e.Kind }

func invalid(format string, args ...any) error {
	return &Error{Kind: ErrInvalid, Message: fmt.Sprintf(format, args...)}
}

func conflict(format string, args ...any) error {
	return &Error{Kind: ErrConflict, Message: fmt.Sprintf(format, args...)}
}

func notFound(format string, args ...any) error {
	return &Error{Kind: ErrNotFound, Message: fmt.Sprintf(format, args...)}
}

// Service owns all mutable application state.
type Service struct {
	cfg     config.Config
	store   *store.Store
	log     *slog.Logger
	version string

	mu        sync.RWMutex
	state     model.State
	snapshots map[string]*model.Snapshot
	served    map[string]time.Time

	fetcher      *fetch.Client
	checker      health.Prober
	core         *core.Manager
	gateway      *gateway.Server
	gwAuth       *gatewayAuth
	traffic      *traffic.Store
	netgate      *netgate.Manager
	devices      *device.Resolver
	transparent  transparentMonitor
	coreKick     chan struct{}
	gatewayMu    sync.RWMutex
	gatewayCfgMu sync.Mutex
	proxyMu      sync.Mutex
	startCtx     context.Context

	sourceLocks sync.Map // source id -> *sync.Mutex
	// refreshMu guards refreshStarted, the start time of in-flight fetches.
	// It lets the console show "refreshing" and reject duplicate clicks while
	// the upstream request is still running.
	refreshMu      sync.Mutex
	refreshStarted map[string]time.Time
	refreshSem     chan struct{}
	healthLock     chan struct{}
	healthKick     chan struct{}

	startOnce sync.Once
	now       func() time.Time
}

// New constructs a service and loads persisted state.
func New(cfg config.Config, st *store.Store, logger *slog.Logger, version string) (*Service, error) {
	if logger == nil {
		logger = slog.Default()
	}
	s := &Service{
		cfg:            cfg,
		store:          st,
		log:            logger,
		version:        version,
		state:          model.State{Version: model.StateVersion, Health: map[string]model.Health{}},
		snapshots:      map[string]*model.Snapshot{},
		served:         map[string]time.Time{},
		refreshStarted: map[string]time.Time{},
		fetcher:        fetch.New(cfg.FetchTimeout, cfg.MaxBodyBytes, cfg.UserAgent),
		refreshSem:     make(chan struct{}, maxInt(1, cfg.RefreshConcurrency)),
		coreKick:       make(chan struct{}, 1),
		healthLock:     make(chan struct{}, 1),
		healthKick:     make(chan struct{}, 1),
		transparent:    newTransparentMonitor(),
		devices: device.New(device.Options{
			Logger:     logger,
			Probe:      device.ProbeUDP,
			LookupAddr: device.ReverseLookup,
		}),
		now: time.Now,
	}
	if err := s.load(); err != nil {
		return nil, err
	}
	// The public proxy range must stay continuous. Older .env files may still
	// set the internal port to 18788; relocate it outside the range.
	if s.cfg.CoreInternalPort >= model.ProxyPortMin && s.cfg.CoreInternalPort <= model.ProxyPortMax {
		logger.Warn("内核内部端口落在公开代理范围内，已自动改为 18786",
			"configured", s.cfg.CoreInternalPort)
		s.cfg.CoreInternalPort = 18786
	}
	// Persisted proxy settings override environment defaults so a port/profile/
	// mode change survives a restart.
	s.mu.Lock()
	proxyChanged := false
	if s.state.Proxy.Mode == "" {
		s.state.Proxy.Mode = cfg.CoreMode
		proxyChanged = true
	}
	if s.state.Proxy.Port == 0 {
		s.state.Proxy.Port = cfg.CoreMixedPort
		proxyChanged = true
	}
	if s.state.Proxy.Port < model.ProxyPortMin || s.state.Proxy.Port > model.ProxyPortMax || s.state.Proxy.Port == s.cfg.CoreInternalPort {
		s.state.Proxy.Port = cfg.CoreMixedPort
		proxyChanged = true
	}
	if proxyChanged {
		s.persistLocked()
	}
	s.cfg.CoreMixedPort = s.state.Proxy.Port
	s.cfg.CoreMode = s.state.Proxy.Mode
	s.mu.Unlock()

	s.ensureGatewaySettings()

	tcpProber := health.New(cfg.ProbeTimeout, cfg.ProbeConcurrency)
	s.checker = tcpProber
	if cfg.CoreEnabled {
		manager, err := core.New(core.Options{
			Enabled:           true,
			DataDir:           cfg.DataDir,
			BinaryPath:        cfg.CoreBinary,
			DownloadBase:      cfg.CoreDownloadBase,
			AutoDownload:      cfg.CoreAutoDownload,
			InternalPort:      s.cfg.CoreInternalPort,
			Mode:              s.cfg.CoreMode,
			TestURL:           cfg.CoreTestURL,
			Concurrency:       cfg.CoreConcurrency,
			TestTimeout:       cfg.CoreTestTimeout,
			GeoAutoUpdate:     cfg.GeoAutoUpdate,
			GeoUpdateInterval: cfg.GeoUpdateInterval,
			GeoIPURL:          cfg.GeoIPURL,
			GeoSiteURL:        cfg.GeoSiteURL,
			GeoMMDBURL:        cfg.GeoMMDBURL,
			GeoASNURL:         cfg.GeoASNURL,
			VersionCheck:      cfg.MihomoVersionCheck,
			GatewayEnabled:    s.cfg.GatewayEnabled,
			GatewayMode:       s.cfg.GatewayMode,
			GatewayIP:         s.cfg.GatewayIP,
			GatewayTProxyPort: s.cfg.GatewayTProxyPort,
			GatewayDNSPort:    s.cfg.GatewayDNSPort,
			GatewayTUNDevice:  s.cfg.GatewayTUNDevice,
			GatewayTUNStack:   s.cfg.GatewayTUNStack,
		}, logger)
		if err != nil {
			return nil, err
		}
		s.core = manager
		s.netgate = netgate.New(netgate.Options{
			Enabled:    s.cfg.GatewayEnabled,
			Mode:       s.cfg.GatewayMode,
			IP:         s.cfg.GatewayIP,
			Interface:  s.cfg.GatewayInterface,
			TProxyPort: s.cfg.GatewayTProxyPort,
			DNSPort:    s.cfg.GatewayDNSPort,
			Firewall:   s.cfg.GatewayFirewall,
			TUNDevice:  s.cfg.GatewayTUNDevice,
			IPv6Block:  s.cfg.GatewayIPv6Block,
			BlockQUIC:  s.cfg.GatewayBlockQUIC,
		}, logger)
		s.gwAuth = &gatewayAuth{svc: s, kick: make(chan struct{}, 1)}
		s.gateway = gateway.New(gateway.Options{
			ListenAddr:   proxyListenAddr(s.cfg),
			UpstreamAddr: fmt.Sprintf("127.0.0.1:%d", s.cfg.CoreInternalPort),
			Auth:         s.gwAuth,
			OnLog:        s.recordTraffic,
		}, logger)
		trafficStore, trafficErr := traffic.Open(traffic.Options{
			Dir:      st.Dir(),
			GeoSite:  filepath.Join(st.Dir(), "mihomo", "GeoSite.dat"),
			Logger:   logger,
			Location: cfg.Location,
		})
		if trafficErr != nil {
			logger.Warn("流量记录未启用", "error", trafficErr)
		} else {
			s.traffic = trafficStore
		}
		s.checker = core.NewProber(manager, tcpProber, cfg.CoreTestURL, cfg.CoreTestTimeout, cfg.CoreConcurrency, cfg.CoreTestSamples, logger)
	}
	if cfg.CoreEnabled && cfg.CoreAllowLAN && cfg.CoreAuth == "" && len(s.state.ProxyUsers) == 0 {
		logger.Warn("局域网代理未配置账号，任何设备都可直接使用", "port", s.cfg.CoreMixedPort)
	}
	return s, nil
}

func (s *Service) load() error {
	state, snapshots, err := s.store.Load()
	if err != nil {
		return err
	}
	now := s.now()
	s.mu.Lock()
	s.state = state
	s.snapshots = snapshots
	changed := false
	if s.state.NodeHistory == nil {
		s.state.NodeHistory = make(map[string]model.NodeRecord)
		changed = true
	}
	if s.seedNodeHistoryLocked(now) {
		changed = true
	}
	s.pruneNodeHistoryLocked(now)
	existingSources := make(map[string]struct{}, len(state.Sources))
	for _, source := range state.Sources {
		existingSources[source.ID] = struct{}{}
	}
	var orphanSnapshots []string
	for id := range s.snapshots {
		if _, ok := existingSources[id]; !ok {
			delete(s.snapshots, id)
			orphanSnapshots = append(orphanSnapshots, id)
			changed = true
		}
	}
	for i := range s.state.Sources {
		source := &s.state.Sources[i]
		if source.Kind == "" {
			source.Kind = model.SourceKindURL
			changed = true
		}
		if source.Headers == nil {
			source.Headers = map[string]string{}
		}
		if source.RefreshPolicy == "" {
			source.RefreshPolicy = model.RefreshInterval
			changed = true
		}
		if source.RefreshPolicy == model.RefreshInterval && source.IntervalMinutes <= 0 {
			source.IntervalMinutes = 60
			changed = true
		}
		if snap := snapshots[source.ID]; snap != nil {
			if source.ProxyCount != len(snap.Proxies) {
				source.ProxyCount = len(snap.Proxies)
				changed = true
			}
		} else if source.ProxyCount != 0 {
			source.ProxyCount = 0
			changed = true
		}
		if source.Enabled && (source.RefreshPolicy == model.RefreshInterval || source.RefreshPolicy == model.RefreshDaily) && !source.IsFile() {
			if source.NextRefreshAt == nil {
				next := now.Add(5 * time.Second)
				source.NextRefreshAt = &next
				changed = true
			}
		}
		if source.IsFile() && source.NextRefreshAt != nil {
			source.NextRefreshAt = nil
			changed = true
		}
	}
	for i := range s.state.Profiles {
		if normalizeProfileDefaults(&s.state.Profiles[i]) {
			changed = true
		}
	}
	s.pruneHealthLocked()
	if changed {
		s.persistLocked()
	}
	s.mu.Unlock()
	for _, id := range orphanSnapshots {
		if err := s.store.DeleteSnapshot(id); err != nil {
			s.log.Warn("清理孤立快照失败", "source_id", id, "error", err)
		}
	}
	return nil
}

// Start launches the scheduler and background health loops. It is safe to call
// more than once.
func (s *Service) Start(ctx context.Context) {
	s.startOnce.Do(func() {
		go s.schedulerLoop(ctx)
		go s.healthLoop(ctx)
		if s.gwAuth != nil {
			go s.usageLoop(ctx)
		}
		s.gatewayMu.Lock()
		s.startCtx = ctx
		gatewayServer := s.gateway
		s.gatewayMu.Unlock()
		if gatewayServer != nil {
			go func() {
				if err := gatewayServer.Start(ctx); err != nil {
					s.log.Error("局域网代理启动失败", "error", err)
				}
			}()
		}
		if s.core != nil {
			go s.coreLoop(ctx)
		}
		if s.netgate != nil {
			// Start the observer even when gateway mode is currently off: the
			// console can enable it later without restarting the process.
			go s.transparentLoop(ctx)
			if s.core != nil {
				go s.quicLoop(ctx)
			}
		}
	})
}

// Close stops the embedded mihomo core. It is safe to call more than once.
func (s *Service) Close() {
	s.gatewayMu.RLock()
	gatewayServer := s.gateway
	s.gatewayMu.RUnlock()
	if gatewayServer != nil {
		_ = gatewayServer.Close()
	}
	s.gatewayCfgMu.Lock()
	if s.netgate != nil {
		s.netgate.Stop()
	}
	s.gatewayCfgMu.Unlock()
	if s.core != nil {
		s.core.Close()
	}
	if s.traffic != nil {
		if err := s.traffic.Close(); err != nil {
			s.log.Warn("关闭流量记录失败", "error", err)
		}
	}
	s.flushUsage(true)
}

func proxyListenAddr(cfg config.Config) string {
	return proxyListenAddrFor(cfg, cfg.CoreMixedPort)
}

func proxyListenAddrFor(cfg config.Config, port int) string {
	host := strings.TrimSpace(cfg.CoreBindAddress)
	if !cfg.CoreAllowLAN {
		host = "127.0.0.1"
	}
	if host == "" {
		host = "0.0.0.0"
	}
	return net.JoinHostPort(host, fmt.Sprint(port))
}

// Version returns the build version.
func (s *Service) Version() string { return s.version }

// Settings returns public runtime settings used by the UI.
func (s *Service) Settings() Settings {
	return Settings{
		AdminRequired:       s.cfg.AdminToken != "",
		AdminAddr:           s.cfg.Addr,
		PublicBaseURL:       s.cfg.PublicBaseURL,
		Version:             s.version,
		Timezone:            s.cfg.Timezone,
		ProbeTTLSeconds:     int(s.cfg.ProbeTTL.Seconds()),
		ProbeTimeoutSeconds: int(s.cfg.ProbeTimeout.Seconds()),
		ProbeWaitSeconds:    int(s.cfg.ProbeWait.Seconds()),
		MaxBodyMB:           s.cfg.MaxBodyBytes >> 20,
		DefaultRules:        builder.DefaultRules(),
	}
}

func (s *Service) sourceLock(id string) *sync.Mutex {
	value, _ := s.sourceLocks.LoadOrStore(id, &sync.Mutex{})
	return value.(*sync.Mutex)
}

// markRefreshing records that a fetch for id is running. The console reads it
// through SourceView.Refreshing; the lock is the source-specific mutex, so the
// map only carries the start time.
func (s *Service) markRefreshing(id string) {
	s.refreshMu.Lock()
	if s.refreshStarted == nil {
		s.refreshStarted = map[string]time.Time{}
	}
	s.refreshStarted[id] = s.now()
	s.refreshMu.Unlock()
}

func (s *Service) clearRefreshing(id string) {
	s.refreshMu.Lock()
	delete(s.refreshStarted, id)
	s.refreshMu.Unlock()
}

func (s *Service) refreshingAt(id string) (time.Time, bool) {
	s.refreshMu.Lock()
	defer s.refreshMu.Unlock()
	started, ok := s.refreshStarted[id]
	return started, ok
}

func (s *Service) eventLocked(level, message, sourceID, profileID string) {
	event := model.Event{
		At:        s.now(),
		Level:     level,
		Message:   message,
		SourceID:  sourceID,
		ProfileID: profileID,
	}
	s.state.Events = append(s.state.Events, event)
	if len(s.state.Events) > 200 {
		s.state.Events = append([]model.Event(nil), s.state.Events[len(s.state.Events)-200:]...)
	}
}

func (s *Service) persistLocked() {
	s.state.UpdatedAt = s.now()
	if err := s.store.SaveState(s.state); err != nil {
		s.log.Error("保存状态失败", "error", err)
	}
}

func (s *Service) pruneHealthLocked() {
	now := s.now()
	live := make(map[string]struct{})
	for _, snap := range s.snapshots {
		for _, proxy := range snap.Proxies {
			live[builder.Fingerprint(proxy)] = struct{}{}
		}
	}
	for fingerprint, health := range s.state.Health {
		if _, ok := live[fingerprint]; ok {
			continue
		}
		// Keep recent history for disappeared nodes so the cemetery and
		// churn report can still show their last latency.
		last := health.CheckedAt
		if health.LastSuccessAt != nil && (last == nil || health.LastSuccessAt.After(*last)) {
			last = health.LastSuccessAt
		}
		if last != nil && now.Sub(*last) <= healthHistoryRetention {
			continue
		}
		delete(s.state.Health, fingerprint)
	}
}

func (s *Service) snapshotState() (model.State, map[string]*model.Snapshot) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	state := model.State{
		Version:     s.state.Version,
		Sources:     append([]model.Source(nil), s.state.Sources...),
		Profiles:    append([]model.Profile(nil), s.state.Profiles...),
		Health:      make(map[string]model.Health, len(s.state.Health)),
		NodeHistory: make(map[string]model.NodeRecord, len(s.state.NodeHistory)),
		Proxy:       s.state.Proxy,
		ProxyUsers:  append([]model.ProxyUser(nil), s.state.ProxyUsers...),
		Events:      append([]model.Event(nil), s.state.Events...),
		UpdatedAt:   s.state.UpdatedAt,
	}
	for fingerprint, record := range s.state.NodeHistory {
		state.NodeHistory[fingerprint] = record
	}
	for fingerprint, h := range s.state.Health {
		state.Health[fingerprint] = h
	}
	snapshots := make(map[string]*model.Snapshot, len(s.snapshots))
	for id, snap := range s.snapshots {
		snapshots[id] = snap
	}
	return state, snapshots
}

func (s *Service) findSourceLocked(id string) *model.Source {
	for i := range s.state.Sources {
		if s.state.Sources[i].ID == id {
			return &s.state.Sources[i]
		}
	}
	return nil
}

func (s *Service) findProfileLocked(id string) *model.Profile {
	for i := range s.state.Profiles {
		if s.state.Profiles[i].ID == id {
			return &s.state.Profiles[i]
		}
	}
	return nil
}

func normalizeProfileDefaults(profile *model.Profile) bool {
	changed := false
	if profile.Sort == "" {
		profile.Sort = model.SortLatency
		changed = true
	}
	if profile.ClientUpdateHours <= 0 {
		profile.ClientUpdateHours = 6
		changed = true
	}
	if profile.NormalizeGrouping() {
		changed = true
	}
	return changed
}

// Sources returns all sources.
func (s *Service) Sources() []model.Source {
	state, _ := s.snapshotState()
	return state.Sources
}

// Profiles returns all profiles.
func (s *Service) Profiles() []model.Profile {
	state, _ := s.snapshotState()
	return state.Profiles
}

// Events returns recent operation events, newest first.
func (s *Service) Events(limit int) []model.Event {
	state, _ := s.snapshotState()
	if limit <= 0 || limit > len(state.Events) {
		limit = len(state.Events)
	}
	out := make([]model.Event, 0, limit)
	for i := len(state.Events) - 1; i >= 0 && len(out) < limit; i-- {
		out = append(out, state.Events[i])
	}
	return out
}

// FindSource returns one source.
func (s *Service) FindSource(id string) (model.Source, error) {
	state, _ := s.snapshotState()
	for _, source := range state.Sources {
		if source.ID == id {
			return source, nil
		}
	}
	return model.Source{}, notFound("订阅源不存在")
}

// FindProfile returns one profile.
func (s *Service) FindProfile(id string) (model.Profile, error) {
	state, _ := s.snapshotState()
	for _, profile := range state.Profiles {
		if profile.ID == id {
			return profile, nil
		}
	}
	return model.Profile{}, notFound("输出配置不存在")
}

func (s *Service) sourceDataLocked(profile model.Profile) []builder.SourceData {
	out := make([]builder.SourceData, 0, len(profile.SourceIDs))
	for _, id := range profile.SourceIDs {
		for _, source := range s.state.Sources {
			if source.ID != id || !source.Enabled {
				continue
			}
			data := builder.SourceData{Source: source}
			if snap := s.snapshots[id]; snap != nil {
				data.Proxies = snap.Proxies
				data.ProxyGroups = snap.ProxyGroups
			}
			out = append(out, data)
		}
	}
	return out
}

func (s *Service) gatherProfileLocked(profile model.Profile) (*builder.Collection, error) {
	collection, err := builder.Collect(profile, s.sourceDataLocked(profile))
	if err != nil {
		return nil, invalid("%s", err.Error())
	}
	builder.ApplyHealth(collection.Nodes, s.state.Health)
	return collection, nil
}

func (s *Service) kickHealth() {
	select {
	case s.healthKick <- struct{}{}:
	default:
	}
}

func (s *Service) schedulerLoop(ctx context.Context) {
	timer := time.NewTimer(500 * time.Millisecond)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			s.refreshDue(ctx)
			timer.Reset(s.cfg.SchedulerInterval)
		}
	}
}

func (s *Service) healthLoop(ctx context.Context) {
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.healthKick:
			s.checkAllStale(ctx, false)
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(s.cfg.HealthInterval)
		case <-timer.C:
			s.checkAllStale(ctx, false)
			timer.Reset(s.cfg.HealthInterval)
		}
	}
}

func (s *Service) dueSources(now time.Time) []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var ids []string
	for _, source := range s.state.Sources {
		if !source.Enabled || source.NextRefreshAt == nil || source.IsFile() {
			continue
		}
		if source.RefreshPolicy != model.RefreshInterval && source.RefreshPolicy != model.RefreshDaily {
			continue
		}
		if source.NextRefreshAt.After(now) {
			continue
		}
		ids = append(ids, source.ID)
	}
	return ids
}

func (s *Service) refreshDue(ctx context.Context) {
	ids := make([]string, 0)
	for _, id := range s.dueSources(s.now()) {
		source, err := s.FindSource(id)
		if err != nil {
			continue
		}
		if source.Expired(s.now()) {
			s.markExpired(id)
			continue
		}
		ids = append(ids, id)
	}
	s.refreshIDs(ctx, ids, false)
}

// refreshIDs refreshes sources with bounded concurrency. The per-source lock
// still guarantees that a manual refresh and a scheduled refresh never overlap.
func (s *Service) refreshIDs(ctx context.Context, ids []string, force bool) {
	var wg sync.WaitGroup
	for _, id := range ids {
		id := id
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case s.refreshSem <- struct{}{}:
				defer func() { <-s.refreshSem }()
			case <-ctx.Done():
				return
			}
			cctx, cancel := context.WithTimeout(ctx, s.cfg.FetchTimeout+5*time.Second)
			defer cancel()
			_, _ = s.RefreshSource(cctx, id, force)
		}()
	}
	wg.Wait()
}

func (s *Service) markExpired(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	source := s.findSourceLocked(id)
	if source == nil {
		return
	}
	source.NextRefreshAt = nil
	if !source.ExpiryNotified {
		source.ExpiryNotified = true
		s.eventLocked("warn", fmt.Sprintf("订阅源「%s」已过期，自动刷新已暂停；更新订阅地址后可手动刷新", source.Name), source.ID, "")
	}
	s.persistLocked()
}

// TriggerRefreshAll starts refreshes for every enabled source and returns the
// number started. It is used by the "refresh all" UI action.
func (s *Service) TriggerRefreshAll(ctx context.Context) int {
	sources := s.Sources()
	ids := make([]string, 0, len(sources))
	for _, source := range sources {
		if !source.Enabled || source.IsFile() {
			continue
		}
		if _, busy := s.refreshingAt(source.ID); busy {
			continue
		}
		ids = append(ids, source.ID)
	}
	if len(ids) == 0 {
		return 0
	}
	go func() {
		cctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		s.refreshIDs(cctx, ids, true)
	}()
	return len(ids)
}

// ensureHealth probes stale or missing health records for the supplied nodes,
// waiting at most cfg.ProbeWait. The caller gets a fresh snapshot afterwards.
func (s *Service) ensureHealth(ctx context.Context, nodes []model.Node) {
	candidates := builder.Candidates(nodes)
	if len(candidates) == 0 {
		return
	}
	now := s.now()
	s.mu.RLock()
	missing := make([]health.Candidate, 0, len(candidates))
	for _, candidate := range candidates {
		h, ok := s.state.Health[candidate.Fingerprint]
		if !ok || !h.Checked() || now.Sub(*h.CheckedAt) > s.cfg.ProbeTTL {
			missing = append(missing, candidate)
		}
	}
	s.mu.RUnlock()
	if len(missing) == 0 {
		return
	}
	wait := s.cfg.ProbeWait
	if deadline, ok := ctx.Deadline(); ok {
		if remaining := time.Until(deadline); remaining < wait {
			wait = remaining
		}
	}
	if wait <= 0 {
		return
	}
	waitCtx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	if !s.acquireHealth(waitCtx) {
		return
	}
	defer s.releaseHealth()
	s.probeAndStore(waitCtx, missing, false)
}

func (s *Service) acquireHealth(ctx context.Context) bool {
	select {
	case s.healthLock <- struct{}{}:
		return true
	case <-ctx.Done():
		return false
	}
}

func (s *Service) releaseHealth() {
	<-s.healthLock
}

func (s *Service) probeAndStore(ctx context.Context, candidates []health.Candidate, report bool) {
	if len(candidates) == 0 {
		return
	}
	results := s.checker.Check(ctx, candidates)
	s.mu.Lock()
	alive, dead, unverified := 0, 0, 0
	for fingerprint, result := range results {
		if result.CheckedAt == nil {
			continue
		}
		previous := s.state.Health[fingerprint]
		result.Samples = append([]model.HealthSample(nil), previous.Samples...)
		result.Checks = previous.Checks
		result.Successes = previous.Successes
		result.TotalLatencyMS = previous.TotalLatencyMS
		result.LastSuccessAt = previous.LastSuccessAt
		result.ProbeAttempts = previous.ProbeAttempts
		result.ProbeFailures = previous.ProbeFailures
		result.TLSProbeAttempts = previous.TLSProbeAttempts
		result.TLSHandshakeFailures = previous.TLSHandshakeFailures
		result.Record()
		s.state.Health[fingerprint] = result
		s.recordHealthLocked(fingerprint, result)
		switch {
		case result.Alive:
			alive++
		case result.Unverified:
			unverified++
		default:
			dead++
		}
	}
	if report {
		s.eventLocked("info", fmt.Sprintf("健康检测完成：%d 个可用，%d 个不可用，%d 个 UDP 未验证", alive, dead, unverified), "", "")
	}
	s.persistLocked()
	s.mu.Unlock()
}

// checkAllStale probes every node whose cached result is older than ProbeTTL.
func (s *Service) checkAllStale(ctx context.Context, force bool) {
	state, snapshots := s.snapshotState()
	now := s.now()
	seen := make(map[string]struct{})
	var candidates []health.Candidate
	for _, snap := range snapshots {
		for _, proxy := range snap.Proxies {
			fingerprint := builder.Fingerprint(proxy)
			if _, ok := seen[fingerprint]; ok {
				continue
			}
			seen[fingerprint] = struct{}{}
			if !force {
				if h, ok := state.Health[fingerprint]; ok && h.Checked() && now.Sub(*h.CheckedAt) <= s.cfg.ProbeTTL {
					continue
				}
			}
			typ, _ := proxy["type"].(string)
			server, _ := proxy["server"].(string)
			port, _ := proxy["port"].(int)
			candidates = append(candidates, health.Candidate{
				Fingerprint: fingerprint,
				Type:        typ,
				Server:      server,
				Port:        port,
				Proxy:       proxy,
			})
		}
	}
	if len(candidates) == 0 {
		return
	}
	maxWait := time.Duration((len(candidates)/s.cfg.ProbeConcurrency)+1)*s.cfg.ProbeTimeout + 15*time.Second
	if maxWait > 10*time.Minute {
		maxWait = 10 * time.Minute
	}
	cctx, cancel := context.WithTimeout(ctx, maxWait)
	defer cancel()
	if !s.acquireHealth(cctx) {
		return
	}
	defer s.releaseHealth()
	s.probeAndStore(cctx, candidates, true)
}

// CheckAll triggers a forced health check of every node.
func (s *Service) CheckAll(ctx context.Context) int {
	_, snapshots := s.snapshotState()
	count := 0
	seen := make(map[string]struct{})
	for _, snap := range snapshots {
		for _, proxy := range snap.Proxies {
			fp := builder.Fingerprint(proxy)
			if _, ok := seen[fp]; ok {
				continue
			}
			seen[fp] = struct{}{}
			count++
		}
	}
	go func() {
		cctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		s.checkAllStale(cctx, true)
	}()
	return count
}

// CheckSource triggers a forced health check of one source.
func (s *Service) CheckSource(ctx context.Context, id string) (int, error) {
	s.mu.RLock()
	_, ok := s.snapshots[id]
	s.mu.RUnlock()
	if !ok {
		if _, err := s.FindSource(id); err != nil {
			return 0, err
		}
		return 0, nil
	}
	s.mu.RLock()
	snap := s.snapshots[id]
	candidates := make([]health.Candidate, 0, len(snap.Proxies))
	seen := make(map[string]struct{}, len(snap.Proxies))
	for _, proxy := range snap.Proxies {
		fingerprint := builder.Fingerprint(proxy)
		if _, ok := seen[fingerprint]; ok {
			continue
		}
		seen[fingerprint] = struct{}{}
		typ, _ := proxy["type"].(string)
		server, _ := proxy["server"].(string)
		port, _ := proxy["port"].(int)
		candidates = append(candidates, health.Candidate{
			Fingerprint: fingerprint,
			Type:        typ,
			Server:      server,
			Port:        port,
			Proxy:       proxy,
		})
	}
	s.mu.RUnlock()
	go func() {
		cctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		if !s.acquireHealth(cctx) {
			return
		}
		defer s.releaseHealth()
		s.probeAndStore(cctx, candidates, true)
	}()
	return len(candidates), nil
}

// TriggerOnDemand refreshes sources used by a profile when their data is older
// than their configured interval. Errors are logged and do not fail the
// subscription request.
func (s *Service) triggerOnDemand(ctx context.Context, profile model.Profile) {
	now := s.now()
	var ids []string
	s.mu.RLock()
	for _, source := range s.state.Sources {
		if !source.Enabled {
			continue
		}
		used := false
		for _, id := range profile.SourceIDs {
			if id == source.ID {
				used = true
				break
			}
		}
		if !used || source.RefreshPolicy != model.RefreshOnDemand {
			continue
		}
		if source.Expired(now) {
			continue
		}
		interval := time.Duration(source.IntervalMinutes) * time.Minute
		if interval <= 0 {
			interval = 30 * time.Minute
		}
		if source.LastFetchAt == nil || now.Sub(*source.LastFetchAt) > interval {
			ids = append(ids, source.ID)
		}
	}
	s.mu.RUnlock()
	if len(ids) == 0 {
		return
	}
	wait := s.cfg.OnDemandTimeout
	if deadline, ok := ctx.Deadline(); ok {
		if remaining := time.Until(deadline); remaining < wait {
			wait = remaining
		}
	}
	if wait <= 0 {
		return
	}
	cctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	var wg sync.WaitGroup
	for _, id := range ids {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			select {
			case s.refreshSem <- struct{}{}:
				defer func() { <-s.refreshSem }()
			case <-cctx.Done():
				return
			}
			_, _ = s.RefreshSource(cctx, id, false)
		}(id)
	}
	wg.Wait()
}

func (s *Service) isSourceUsedLocked(id string) []string {
	var names []string
	for _, profile := range s.state.Profiles {
		for _, sourceID := range profile.SourceIDs {
			if sourceID == id {
				names = append(names, profile.Name)
				break
			}
		}
	}
	return names
}

func (s *Service) healthStatsForSource(id string) (alive, total int) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	snap := s.snapshots[id]
	if snap == nil {
		return 0, 0
	}
	seen := make(map[string]struct{})
	for _, proxy := range snap.Proxies {
		fp := builder.Fingerprint(proxy)
		if _, ok := seen[fp]; ok {
			continue
		}
		seen[fp] = struct{}{}
		total++
		if h, ok := s.state.Health[fp]; ok && h.Alive {
			alive++
		}
	}
	return alive, total
}

// SubscriptionUserInfo aggregates traffic and expiry across sources.
func (s *Service) subscriptionUserInfo(profile model.Profile) *model.SubscriptionUserInfo {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var info model.SubscriptionUserInfo
	found := false
	for _, id := range profile.SourceIDs {
		for _, source := range s.state.Sources {
			if source.ID != id || !source.Enabled || source.UserInfo == nil {
				continue
			}
			found = true
			info.Upload += source.UserInfo.Upload
			info.Download += source.UserInfo.Download
			info.Total += source.UserInfo.Total
			if source.UserInfo.Expire > 0 && (info.Expire == 0 || source.UserInfo.Expire < info.Expire) {
				info.Expire = source.UserInfo.Expire
			}
		}
	}
	if !found {
		return nil
	}
	return &info
}

func sourceStatus(source model.Source, now time.Time) string {
	switch {
	case !source.Enabled:
		return "disabled"
	case source.Expired(now):
		return "expired"
	case source.LastError != "":
		return "error"
	case source.LastSuccessAt == nil:
		return "pending"
	case source.NextRefreshAt != nil && source.NextRefreshAt.Before(now.Add(-time.Minute)):
		return "stale"
	default:
		return "ok"
	}
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func trimMessage(s string) string {
	s = strings.TrimSpace(s)
	const limit = 300
	if runes := []rune(s); len(runes) > limit {
		return string(runes[:limit]) + "…"
	}
	return s
}
