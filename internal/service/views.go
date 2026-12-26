package service

import (
	"sort"
	"strings"
	"time"

	"clashrev/internal/builder"
	"clashrev/internal/model"
	"clashrev/internal/netgate"
	"clashrev/internal/region"
)

// Settings is the public subset of runtime configuration exposed to the UI.
type Settings struct {
	AdminRequired       bool     `json:"admin_required"`
	AdminAddr           string   `json:"admin_addr,omitempty"`
	PublicBaseURL       string   `json:"public_base_url,omitempty"`
	Version             string   `json:"version"`
	Timezone            string   `json:"timezone"`
	ProbeTTLSeconds     int      `json:"probe_ttl_seconds"`
	ProbeTimeoutSeconds int      `json:"probe_timeout_seconds"`
	ProbeWaitSeconds    int      `json:"probe_wait_seconds"`
	MaxBodyMB           int64    `json:"max_body_mb"`
	DefaultRules        []string `json:"default_rules"`
}

// SourceView adds live status to a source.
type SourceView struct {
	model.Source
	Status      string `json:"status"`
	AliveCount  int    `json:"alive_count"`
	HealthTotal int    `json:"health_total"`
	UsedBy      int    `json:"used_by"`
	// Refreshing is true while a fetch for this source is in flight. It lets
	// the console disable the refresh action and show progress even when the
	// refresh was started by the scheduler or another tab.
	Refreshing       bool       `json:"refreshing"`
	RefreshStartedAt *time.Time `json:"refresh_started_at,omitempty"`
}

// ProfileView adds generated node statistics to a profile.
type ProfileView struct {
	model.Profile
	SubscriptionPath string     `json:"subscription_path"`
	NodeCount        int        `json:"node_count"`
	AliveCount       int        `json:"alive_count"`
	IncludedCount    int        `json:"included_count"`
	RegionCount      int        `json:"region_count"`
	Ready            bool       `json:"ready"`
	Warning          string     `json:"warning,omitempty"`
	LastServedAt     *time.Time `json:"last_served_at,omitempty"`
}

// Overview is the dashboard summary.
type Overview struct {
	Sources         int        `json:"sources"`
	SourcesEnabled  int        `json:"sources_enabled"`
	SourcesError    int        `json:"sources_error"`
	SourcesExpired  int        `json:"sources_expired"`
	Profiles        int        `json:"profiles"`
	ProfilesEnabled int        `json:"profiles_enabled"`
	Nodes           int        `json:"nodes"`
	Alive           int        `json:"alive"`
	Dead            int        `json:"dead"`
	Unverified      int        `json:"unverified"`
	Pending         int        `json:"pending"`
	Regions         int        `json:"regions"`
	LastRefreshAt   *time.Time `json:"last_refresh_at,omitempty"`
	GeneratedAt     time.Time  `json:"generated_at"`
}

// Bootstrap is the single payload used to render the control panel.
type Bootstrap struct {
	Sources         []SourceView        `json:"sources"`
	Profiles        []ProfileView       `json:"profiles"`
	Overview        Overview            `json:"overview"`
	Events          []model.Event       `json:"events"`
	Settings        Settings            `json:"settings"`
	Core            model.CoreStatus    `json:"core"`
	Proxy           ProxySettingsView   `json:"proxy"`
	ProxyUsers      []ProxyUserView     `json:"proxy_users"`
	Gateway         netgate.Status      `json:"gateway"`
	GatewaySettings GatewaySettingsView `json:"gateway_settings"`
}

// BootstrapData builds a consistent control-panel snapshot without probing the
// network.
func (s *Service) BootstrapData() Bootstrap {
	now := s.now()
	state, snapshots := s.snapshotState()
	usedBy := make(map[string]int)
	for _, profile := range state.Profiles {
		for _, id := range profile.SourceIDs {
			usedBy[id]++
		}
	}

	sources := make([]SourceView, 0, len(state.Sources))
	sourceByID := make(map[string]model.Source, len(state.Sources))
	for _, source := range state.Sources {
		sourceByID[source.ID] = source
		alive, total := sourceHealthStats(source.ID, snapshots, state.Health)
		view := SourceView{
			Source:      source,
			Status:      sourceStatus(source, now),
			AliveCount:  alive,
			HealthTotal: total,
			UsedBy:      usedBy[source.ID],
		}
		if started, refreshing := s.refreshingAt(source.ID); refreshing {
			view.Refreshing = true
			view.RefreshStartedAt = &started
		}
		sources = append(sources, view)
	}

	profiles := make([]ProfileView, 0, len(state.Profiles))
	for _, profile := range state.Profiles {
		view := s.profileView(profile, sourceByID, snapshots, state.Health, now)
		profiles = append(profiles, view)
	}

	overview := buildOverview(state, snapshots, sources, profiles, now)
	events := make([]model.Event, 0, 50)
	for i := len(state.Events) - 1; i >= 0 && len(events) < 50; i-- {
		events = append(events, state.Events[i])
	}
	return Bootstrap{
		Sources:         sources,
		Profiles:        profiles,
		Overview:        overview,
		Events:          events,
		Settings:        s.Settings(),
		Core:            s.CoreStatus(),
		Proxy:           s.ProxySettings(),
		ProxyUsers:      s.ProxyUsers(),
		Gateway:         s.GatewayStatus(),
		GatewaySettings: s.GatewaySettings(),
	}
}

func (s *Service) profileView(profile model.Profile, sources map[string]model.Source, snapshots map[string]*model.Snapshot, healthMap map[string]model.Health, now time.Time) ProfileView {
	data := make([]builder.SourceData, 0, len(profile.SourceIDs))
	missing := 0
	for _, id := range profile.SourceIDs {
		source, ok := sources[id]
		if !ok {
			missing++
			continue
		}
		if !source.Enabled {
			continue
		}
		data = append(data, builder.SourceData{Source: source, Proxies: snapshotProxies(snapshots[id]), ProxyGroups: snapshotProxyGroups(snapshots[id])})
	}
	view := ProfileView{
		Profile:          profile,
		SubscriptionPath: "/sub/" + profile.Token,
		LastServedAt:     s.lastServed(profile.ID),
	}
	collection, err := builder.Collect(profile, data)
	if err != nil {
		view.Warning = err.Error()
		return view
	}
	builder.ApplyHealth(collection.Nodes, healthMap)
	view.NodeCount = len(collection.Nodes)
	regions := make(map[string]struct{})
	for _, node := range collection.Nodes {
		if node.Health.Alive {
			view.AliveCount++
		}
		if node.Health.Alive || (node.Health.Unverified && profile.AllowUnverified) {
			view.IncludedCount++
			regions[node.Country.Code] = struct{}{}
		}
	}
	view.RegionCount = len(regions)
	view.Ready = view.IncludedCount > 0
	if missing > 0 {
		view.Warning = "部分订阅源已被删除"
	} else if view.NodeCount == 0 {
		view.Warning = "暂无节点，请先刷新订阅源"
	} else if view.IncludedCount == 0 {
		view.Warning = "没有存活节点，请运行健康检测"
	}
	return view
}

func (s *Service) lastServed(profileID string) *time.Time {
	s.mu.RLock()
	defer s.mu.RUnlock()
	at, ok := s.served[profileID]
	if !ok {
		return nil
	}
	return &at
}

func sourceHealthStats(id string, snapshots map[string]*model.Snapshot, healthMap map[string]model.Health) (alive, total int) {
	snapshot := snapshots[id]
	if snapshot == nil {
		return 0, 0
	}
	seen := make(map[string]struct{}, len(snapshot.Proxies))
	for _, proxy := range snapshot.Proxies {
		fingerprint := builder.Fingerprint(proxy)
		if _, ok := seen[fingerprint]; ok {
			continue
		}
		seen[fingerprint] = struct{}{}
		total++
		if h, ok := healthMap[fingerprint]; ok && h.Alive {
			alive++
		}
	}
	return alive, total
}

func buildOverview(state model.State, snapshots map[string]*model.Snapshot, sources []SourceView, profiles []ProfileView, now time.Time) Overview {
	overview := Overview{
		Sources:     len(sources),
		Profiles:    len(profiles),
		GeneratedAt: now,
	}
	for _, source := range sources {
		if source.Enabled {
			overview.SourcesEnabled++
		}
		if source.Status == "error" {
			overview.SourcesError++
		}
		if source.Status == "expired" {
			overview.SourcesExpired++
		}
		if source.LastSuccessAt != nil && (overview.LastRefreshAt == nil || source.LastSuccessAt.After(*overview.LastRefreshAt)) {
			at := *source.LastSuccessAt
			overview.LastRefreshAt = &at
		}
	}
	for _, profile := range profiles {
		if profile.Enabled {
			overview.ProfilesEnabled++
		}
	}
	seen := make(map[string]struct{})
	regions := make(map[string]struct{})
	for _, snapshot := range snapshots {
		for _, proxy := range snapshot.Proxies {
			fingerprint := builder.Fingerprint(proxy)
			if _, ok := seen[fingerprint]; ok {
				continue
			}
			seen[fingerprint] = struct{}{}
			overview.Nodes++
			name, _ := proxy["name"].(string)
			h, ok := state.Health[fingerprint]
			switch {
			case !ok || !h.Checked():
				overview.Pending++
			case h.Alive:
				overview.Alive++
				regions[region.Infer(name).Code] = struct{}{}
			case h.Unverified:
				overview.Unverified++
			default:
				overview.Dead++
			}
		}
	}
	overview.Regions = len(regions)
	return overview
}

func snapshotProxies(snapshot *model.Snapshot) []map[string]any {
	if snapshot == nil {
		return nil
	}
	return snapshot.Proxies
}

func snapshotProxyGroups(snapshot *model.Snapshot) []map[string]any {
	if snapshot == nil {
		return nil
	}
	return snapshot.ProxyGroups
}

// NodeInventory is the response for the node health table.
type NodeInventory struct {
	Nodes       []model.NodeSummary `json:"nodes"`
	Total       int                 `json:"total"`
	Alive       int                 `json:"alive"`
	Dead        int                 `json:"dead"`
	Unverified  int                 `json:"unverified"`
	Pending     int                 `json:"pending"`
	Matching    int                 `json:"matching"`
	Countries   []CountryCount      `json:"countries"`
	GeneratedAt time.Time           `json:"generated_at"`
}

// CountryCount is a region facet for the health table.
type CountryCount struct {
	Code         string `json:"code"`
	Name         string `json:"name"`
	Flag         string `json:"flag"`
	Total        int    `json:"total"`
	Alive        int    `json:"alive"`
	AvgLatencyMS int64  `json:"avg_latency_ms,omitempty"`
	latencySum   int64
	latencyCount int
}

// NodeFilter narrows the node inventory.
type NodeFilter struct {
	SourceID string `json:"source_id"`
	Country  string `json:"country"`
	Status   string `json:"status"`
	Query    string `json:"q"`
	Limit    int    `json:"limit"`
}

// Nodes returns a filtered, deduplicated inventory of every fetched node.
func (s *Service) Nodes(filter NodeFilter) NodeInventory {
	now := s.now()
	state, snapshots := s.snapshotState()
	inventory := NodeInventory{Nodes: []model.NodeSummary{}, Countries: []CountryCount{}, GeneratedAt: now}
	countryMap := make(map[string]*CountryCount)
	seen := make(map[string]struct{})
	all := make([]model.NodeSummary, 0)
	snapshotIDs := make([]string, 0, len(snapshots))
	for id := range snapshots {
		snapshotIDs = append(snapshotIDs, id)
	}
	sort.Strings(snapshotIDs)
	for _, id := range snapshotIDs {
		snapshot := snapshots[id]
		var source model.Source
		for _, candidate := range state.Sources {
			if candidate.ID == snapshot.SourceID {
				source = candidate
				break
			}
		}
		for _, proxy := range snapshot.Proxies {
			fingerprint := builder.Fingerprint(proxy)
			if _, ok := seen[fingerprint]; ok {
				continue
			}
			seen[fingerprint] = struct{}{}
			name, _ := proxy["name"].(string)
			country := region.Infer(name)
			typ, _ := proxy["type"].(string)
			server, _ := proxy["server"].(string)
			port, _ := proxy["port"].(int)
			h := state.Health[fingerprint]
			summary := model.NodeSummary{
				Name:        name,
				SourceID:    source.ID,
				SourceName:  source.Name,
				Fingerprint: fingerprint,
				Type:        typ,
				Server:      server,
				Port:        port,
				Country:     country,
				Alive:       h.Alive,
				Unverified:  h.Unverified,
				Method:      h.Method,
				LatencyMS:   h.LatencyMS,
				CheckedAt:   h.CheckedAt,
				Error:       h.Error,
			}
			applyNodeQuality(&summary, h)
			inventory.Total++
			switch {
			case !h.Checked():
				inventory.Pending++
			case h.Alive:
				inventory.Alive++
			case h.Unverified:
				inventory.Unverified++
			default:
				inventory.Dead++
			}
			cc, ok := countryMap[country.Code]
			if !ok {
				cc = &CountryCount{Code: country.Code, Name: country.Name, Flag: country.Flag}
				countryMap[country.Code] = cc
			}
			cc.Total++
			if h.Alive {
				cc.Alive++
				if h.LatencyMS > 0 {
					cc.latencySum += h.LatencyMS
					cc.latencyCount++
				}
			}
			all = append(all, summary)
		}
	}

	query := strings.ToLower(strings.TrimSpace(filter.Query))
	countryFilter := strings.ToUpper(strings.TrimSpace(filter.Country))
	statusFilter := strings.ToLower(strings.TrimSpace(filter.Status))
	for _, node := range all {
		if filter.SourceID != "" && node.SourceID != filter.SourceID {
			continue
		}
		if countryFilter != "" && !strings.EqualFold(node.Country.Code, countryFilter) {
			continue
		}
		if statusFilter != "" && nodeStatus(node) != statusFilter {
			continue
		}
		if query != "" {
			haystack := strings.ToLower(node.Name + " " + node.Server + " " + node.SourceName + " " + node.Type)
			if !strings.Contains(haystack, query) {
				continue
			}
		}
		inventory.Nodes = append(inventory.Nodes, node)
	}
	inventory.Matching = len(inventory.Nodes)
	sort.SliceStable(inventory.Nodes, func(i, j int) bool {
		left, right := inventory.Nodes[i], inventory.Nodes[j]
		leftRank, rightRank := nodeStatusRank(left), nodeStatusRank(right)
		if leftRank != rightRank {
			return leftRank < rightRank
		}
		li, ri := left.LatencyMS, right.LatencyMS
		if li == 0 {
			li = 1 << 40
		}
		if ri == 0 {
			ri = 1 << 40
		}
		if li != ri {
			return li < ri
		}
		return left.Name < right.Name
	})
	limit := filter.Limit
	if limit <= 0 {
		limit = 500
	}
	if limit > 2000 {
		limit = 2000
	}
	if len(inventory.Nodes) > limit {
		inventory.Nodes = inventory.Nodes[:limit]
	}
	inventory.Countries = make([]CountryCount, 0, len(countryMap))
	for _, country := range countryMap {
		if country.latencyCount > 0 {
			country.AvgLatencyMS = country.latencySum / int64(country.latencyCount)
		}
		inventory.Countries = append(inventory.Countries, *country)
	}
	sort.SliceStable(inventory.Countries, func(i, j int) bool {
		if inventory.Countries[i].Alive != inventory.Countries[j].Alive {
			return inventory.Countries[i].Alive > inventory.Countries[j].Alive
		}
		return inventory.Countries[i].Name < inventory.Countries[j].Name
	})
	return inventory
}

func nodeStatus(node model.NodeSummary) string {
	switch {
	case node.CheckedAt == nil:
		return "pending"
	case node.Alive:
		return "alive"
	case node.Unverified:
		return "unverified"
	default:
		return "dead"
	}
}

func nodeStatusRank(node model.NodeSummary) int {
	switch nodeStatus(node) {
	case "alive":
		return 0
	case "unverified":
		return 1
	case "pending":
		return 2
	default:
		return 3
	}
}

func applyNodeQuality(summary *model.NodeSummary, health model.Health) {
	summary.SuccessRate = health.SuccessRate()
	summary.P50MS = health.P50LatencyMS()
	summary.P95MS = health.P95LatencyMS()
	summary.Checks = health.Checks
	if len(health.Samples) == 0 {
		return
	}
	spark := make([]int64, 0, len(health.Samples))
	for _, sample := range health.Samples {
		if sample.Alive {
			spark = append(spark, sample.LatencyMS)
		} else {
			spark = append(spark, -1)
		}
	}
	summary.Spark = spark
}
