// Package model contains the persisted domain model shared by the service,
// HTTP API and configuration builder.
package model

import (
	"slices"
	"strings"
	"time"
)

const (
	// StateVersion is the on-disk schema version. Bump it whenever a breaking
	// migration is required.
	StateVersion = 1

	ProxyModeRule   = "rule"
	ProxyModeGlobal = "global"
	ProxyModeDirect = "direct"
	ProxyPortMin    = 18787
	ProxyPortMax    = 18797

	// ProxyTargetDirect is the built-in direct outbound. A local proxy rule
	// without an explicit target defaults to it.
	ProxyTargetDirect = "DIRECT"

	RefreshInterval = "interval"
	RefreshDaily    = "daily"
	RefreshOnDemand = "on_demand"
	RefreshManual   = "manual"

	// SourceKindURL is a source that is refreshed by downloading its URL.
	// SourceKindFile is a source imported from an uploaded subscription file;
	// it has no upstream address and is updated by re-uploading the file.
	SourceKindURL  = "url"
	SourceKindFile = "file"

	// Legacy GroupMode values are still accepted from older API clients and
	// state files. New profiles persist GroupBy/GroupType instead.
	GroupRegion     = "region"
	GroupRegionAuto = "region_auto"
	GroupGlobal     = "global"
	// GroupCustom is a derived legacy label for groupings that the old
	// region/region_auto/global enum cannot express.
	GroupCustom = "custom"

	// GroupBy* are the supported grouping dimensions. A profile may combine
	// several dimensions; each dimension contributes its own set of groups.
	GroupByRegion   = "region"
	GroupBySource   = "source"
	GroupByProtocol = "protocol"
	// GroupByUDP is not a user-selectable dimension: the builder always emits
	// the UDP-capable group so QUIC/HTTP3 can bypass TCP-only nodes.
	GroupByUDP = "udp"

	// Shared by the subscription builder and the managed gateway's QUIC rules.
	MainGroupName  = "🚀 节点选择"
	UDPGroupName   = "📡 UDP 节点"
	QUICProbeGroup = "__clashrev_quic_probe"
	QUICRouteGroup = "⚡ QUIC 优选"

	// GroupType* is the Clash proxy-group type used for generated groups.
	GroupTypeSelect      = "select"
	GroupTypeURLTest     = "url-test"
	GroupTypeFallback    = "fallback"
	GroupTypeLoadBalance = "load-balance"
	// GroupTypeSmart is a builder-level group type. It renders as a Clash
	// fallback group but orders members by the health quality score so the
	// first (default) member is the most stable one.
	GroupTypeSmart = "smart"

	SortLatency = "latency"
	SortName    = "name"
	// SortSmart orders nodes by recent stability/latency quality instead of a
	// single latency sample.
	SortSmart = "smart"

	// HealthSampleLimit is the number of recent probe samples kept per node.
	HealthSampleLimit = 24
)

// Source is one upstream subscription. The URL may contain a private token and
// is therefore persisted with file mode 0600 and never written to the logs.
type Source struct {
	ID              string            `json:"id"`
	Name            string            `json:"name"`
	URL             string            `json:"url"`
	Kind            string            `json:"kind,omitempty"`
	FileName        string            `json:"file_name,omitempty"`
	Enabled         bool              `json:"enabled"`
	RefreshPolicy   string            `json:"refresh_policy"`
	IntervalMinutes int               `json:"interval_minutes"`
	DailyAt         string            `json:"daily_at"`
	Headers         map[string]string `json:"headers,omitempty"`
	// Proxy is an optional HTTP(S)/SOCKS5 proxy used only when ClashRev fetches
	// this source. It never appears in the generated client profile.
	Proxy string `json:"proxy,omitempty"`

	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`

	LastFetchAt   *time.Time `json:"last_fetch_at,omitempty"`
	LastSuccessAt *time.Time `json:"last_success_at,omitempty"`
	NextRefreshAt *time.Time `json:"next_refresh_at,omitempty"`
	LastError     string     `json:"last_error,omitempty"`
	Failures      int        `json:"failures,omitempty"`

	ETag         string                `json:"etag,omitempty"`
	LastModified string                `json:"last_modified,omitempty"`
	ExpiresAt    *time.Time            `json:"expires_at,omitempty"`
	UserInfo     *SubscriptionUserInfo `json:"user_info,omitempty"`
	ProxyCount   int                   `json:"proxy_count"`
	UpdateHours  int                   `json:"update_hours,omitempty"`

	// ExpiryNotified prevents repeating the "subscription expired" event.
	ExpiryNotified bool `json:"expiry_notified,omitempty"`
}

// SubscriptionUserInfo mirrors the de-facto standard subscription-userinfo
// response header used by Clash-compatible providers.
type SubscriptionUserInfo struct {
	Upload   int64 `json:"upload"`
	Download int64 `json:"download"`
	Total    int64 `json:"total"`
	Expire   int64 `json:"expire"`
}

// Expired reports whether the provider-declared expiry has passed.
func (s Source) Expired(now time.Time) bool {
	return s.ExpiresAt != nil && !s.ExpiresAt.After(now)
}

// IsFile reports whether the source was imported from an uploaded file. Such
// sources have no upstream URL and are never refreshed automatically.
func (s Source) IsFile() bool { return s.Kind == SourceKindFile }

// CustomGroup is a user-defined overlay group selected by the first regex that
// matches a node's display name.
type CustomGroup struct {
	Name    string `json:"name"`
	Pattern string `json:"pattern"`
}

// ManualGroup is a user-curated proxy group created from the preview UI. Its
// membership is described by reusable match rules instead of a frozen node
// list, so a source refresh automatically re-evaluates the group and new nodes
// that satisfy the rules join without editing the profile again.
type ManualGroup struct {
	Name string `json:"name"`
	Type string `json:"type,omitempty"`
	All  bool   `json:"all,omitempty"`
	// Keywords match when any keyword is a case-insensitive substring of the
	// node name. Empty dimensions are ignored; configured dimensions are ANDed.
	Keywords []string `json:"keywords,omitempty"`
	Exclude  []string `json:"exclude,omitempty"`
	// Pattern is an optional Go regular expression matched against the node
	// name and ANDed with the other configured dimensions.
	Pattern string `json:"pattern,omitempty"`
	// Regions holds upper-case country codes, Protocols holds lower-case proxy
	// types, and SourceIDs holds subscription source IDs.
	Regions   []string `json:"regions,omitempty"`
	Protocols []string `json:"protocols,omitempty"`
	SourceIDs []string `json:"source_ids,omitempty"`
	// IncludeNodes pins exact display names even when they do not satisfy the
	// rules. ExcludeNodes removes exact names after rule matching, which lets
	// the preview checkboxes fine-tune a live rule without freezing it.
	IncludeNodes []string `json:"include_nodes,omitempty"`
	ExcludeNodes []string `json:"exclude_nodes,omitempty"`
}

// Profile is a generated, stable subscription endpoint.
type Profile struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Token     string   `json:"token"`
	Enabled   bool     `json:"enabled"`
	SourceIDs []string `json:"source_ids"`

	Include string `json:"include,omitempty"`
	Exclude string `json:"exclude,omitempty"`

	// GroupMode is retained for backwards compatibility with state files and
	// API clients written before structured grouping. New code should use
	// GroupBy + GroupType; NormalizeGrouping keeps both projections in sync.
	GroupMode    string        `json:"group_mode"`
	GroupBy      []string      `json:"group_by"`
	GroupType    string        `json:"group_type"`
	CustomGroups []CustomGroup `json:"custom_groups,omitempty"`
	ManualGroups []ManualGroup `json:"manual_groups,omitempty"`

	OnlyAlive       bool   `json:"only_alive"`
	AllowUnverified bool   `json:"allow_unverified"`
	Sort            string `json:"sort"`

	ClientUpdateHours int      `json:"client_update_hours"`
	Rules             []string `json:"rules,omitempty"`

	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// NormalizeGrouping upgrades the legacy GroupMode projection into the
// structured GroupBy/GroupType fields and canonicalizes both. It reports
// whether anything changed so callers can persist a migrated state file.
//
// A nil GroupBy means "not set yet" and is derived from GroupMode. An empty
// non-nil slice means the user explicitly chose a single pool (legacy global).
func (p *Profile) NormalizeGrouping() bool {
	beforeBy := append([]string(nil), p.GroupBy...)
	beforeWasNil := p.GroupBy == nil
	beforeType := p.GroupType
	beforeMode := p.GroupMode

	if p.GroupBy == nil {
		switch p.GroupMode {
		case "", GroupRegion:
			p.GroupBy = []string{GroupByRegion}
		case GroupRegionAuto:
			p.GroupBy = []string{GroupByRegion}
			if strings.TrimSpace(p.GroupType) == "" {
				p.GroupType = GroupTypeURLTest
			}
		case GroupGlobal:
			p.GroupBy = []string{}
		default:
			// Unknown legacy values are left empty; ValidateProfile reports
			// them before normalization when an API request still uses
			// GroupMode directly.
			p.GroupBy = []string{}
		}
	}

	cleaned := make([]string, 0, len(p.GroupBy))
	seen := make(map[string]struct{}, len(p.GroupBy))
	for _, dimension := range p.GroupBy {
		dimension = strings.ToLower(strings.TrimSpace(dimension))
		if dimension == "" {
			continue
		}
		if _, ok := seen[dimension]; ok {
			continue
		}
		seen[dimension] = struct{}{}
		cleaned = append(cleaned, dimension)
	}
	p.GroupBy = cleaned

	p.GroupType = strings.ToLower(strings.TrimSpace(p.GroupType))
	if p.GroupType == "" {
		p.GroupType = GroupTypeSelect
	}

	switch {
	case len(p.GroupBy) == 0:
		p.GroupMode = GroupGlobal
	case len(p.GroupBy) == 1 && p.GroupBy[0] == GroupByRegion && p.GroupType == GroupTypeSelect:
		p.GroupMode = GroupRegion
	case len(p.GroupBy) == 1 && p.GroupBy[0] == GroupByRegion && p.GroupType == GroupTypeURLTest:
		p.GroupMode = GroupRegionAuto
	default:
		p.GroupMode = GroupCustom
	}

	return beforeWasNil != (p.GroupBy == nil) ||
		beforeType != p.GroupType ||
		beforeMode != p.GroupMode ||
		!slices.Equal(beforeBy, p.GroupBy)
}

// Snapshot is the last successfully fetched payload of a source. It is stored
// separately from state.json so that changing a subscription never rewrites
// the (potentially large) proxy and group arrays.
type Snapshot struct {
	SourceID    string           `json:"source_id"`
	FetchedAt   time.Time        `json:"fetched_at"`
	Proxies     []map[string]any `json:"proxies"`
	ProxyGroups []map[string]any `json:"proxy_groups,omitempty"`
}

// HealthSample is one compact probe result kept for quality trends.
type HealthSample struct {
	At        time.Time `json:"at"`
	Alive     bool      `json:"alive"`
	LatencyMS int64     `json:"latency_ms,omitempty"`
	// Attempts is the number of real probe requests made in this sampling
	// round. Older state files omit it; a zero value means one legacy
	// attempt whose failure is inferred from Alive.
	Attempts int `json:"attempts,omitempty"`
	// Failures counts failed attempts in this round (timeouts, resets and
	// TLS handshake failures). Intermittent failures can therefore be
	// recorded even when at least one attempt succeeded and Alive is true.
	Failures int `json:"failures,omitempty"`
	// TLSProbe marks rounds whose test URL used HTTPS and therefore made a
	// real TLS handshake. It scopes the TLS failure-rate denominator.
	TLSProbe bool `json:"tls_probe,omitempty"`
	// TLSFailures is the subset of Failures observed on an HTTPS probe.
	// mihomo's /delay endpoint exposes only success/failure, so every failed
	// HTTPS attempt is treated as a TLS-path/connection-reset failure.
	TLSFailures int `json:"tls_failures,omitempty"`
}

// Health is the cached result of a node liveness probe plus a small recent
// history used for stability ranking. Fingerprints are stable across source
// refreshes because they exclude the display name.
type Health struct {
	Alive      bool  `json:"alive"`
	Unverified bool  `json:"unverified,omitempty"`
	LatencyMS  int64 `json:"latency_ms,omitempty"`
	// Method records how the node was checked: "tcp" for the lightweight
	// reachability probe or "mihomo" for a real request through the embedded
	// core. Empty means the result predates method tracking.
	Method    string     `json:"method,omitempty"`
	CheckedAt *time.Time `json:"checked_at,omitempty"`
	Error     string     `json:"error,omitempty"`

	Samples        []HealthSample `json:"samples,omitempty"`
	Checks         int            `json:"checks,omitempty"`
	Successes      int            `json:"successes,omitempty"`
	TotalLatencyMS int64          `json:"total_latency_ms,omitempty"`
	LastSuccessAt  *time.Time     `json:"last_success_at,omitempty"`

	// Attempts/Failures/TLSProbe/TLSFailures describe the latest sampling
	// round. Record copies them into Samples; zero Attempts preserves
	// compatibility with state written before multi-attempt probing.
	Attempts    int  `json:"attempts,omitempty"`
	Failures    int  `json:"failures,omitempty"`
	TLSProbe    bool `json:"tls_probe,omitempty"`
	TLSFailures int  `json:"tls_failures,omitempty"`

	// Cumulative attempt counters let the score use a long-lived failure
	// signal even after the recent sample window rolls over. They are
	// additive JSON fields, so old state files simply load as zero.
	ProbeAttempts        int `json:"probe_attempts,omitempty"`
	ProbeFailures        int `json:"probe_failures,omitempty"`
	TLSProbeAttempts     int `json:"tls_probe_attempts,omitempty"`
	TLSHandshakeFailures int `json:"tls_handshake_failures,omitempty"`
}

// Checked reports whether this health record contains a probe result.
func (h Health) Checked() bool { return h.CheckedAt != nil }

// Record appends the current result to the history ring and updates counters.
// UDP-only results are unverified rather than failed, so they are not counted.
func (h *Health) Record() {
	if h.CheckedAt == nil || h.Unverified {
		return
	}
	attempts := h.Attempts
	if attempts <= 0 {
		// Legacy single-attempt health records: Alive decides success.
		attempts = 1
	}
	failures := h.Failures
	if h.Attempts <= 0 {
		if h.Alive {
			failures = 0
		} else {
			failures = 1
		}
	}
	failures = clampCount(failures, attempts)
	tlsFailures := 0
	if h.TLSProbe {
		tlsFailures = clampCount(h.TLSFailures, failures)
	}
	h.Checks++
	if h.Alive {
		h.Successes++
		h.TotalLatencyMS += h.LatencyMS
		at := *h.CheckedAt
		h.LastSuccessAt = &at
	}
	h.ProbeAttempts += attempts
	h.ProbeFailures += failures
	if h.TLSProbe {
		h.TLSProbeAttempts += attempts
		h.TLSHandshakeFailures += tlsFailures
	}
	h.Samples = append(h.Samples[:len(h.Samples):len(h.Samples)], HealthSample{
		At:          *h.CheckedAt,
		Alive:       h.Alive,
		LatencyMS:   h.LatencyMS,
		Attempts:    attempts,
		Failures:    failures,
		TLSProbe:    h.TLSProbe,
		TLSFailures: tlsFailures,
	})
	if len(h.Samples) > HealthSampleLimit {
		h.Samples = append([]HealthSample(nil), h.Samples[len(h.Samples)-HealthSampleLimit:]...)
	}
}

func clampCount(value, limit int) int {
	if value < 0 {
		return 0
	}
	if value > limit {
		return limit
	}
	return value
}

func (s HealthSample) attemptCount() int {
	if s.Attempts > 0 {
		return s.Attempts
	}
	return 1
}

func (s HealthSample) failureCount() int {
	if s.Attempts > 0 {
		return clampCount(s.Failures, s.Attempts)
	}
	if s.Alive {
		return 0
	}
	return 1
}

func (s HealthSample) tlsFailureCount() int {
	if s.TLSFailures <= 0 {
		return 0
	}
	return clampCount(s.TLSFailures, s.failureCount())
}

func (s HealthSample) probedTLS() bool {
	return s.TLSProbe || s.TLSFailures > 0
}

// SuccessRate is the lifetime TCP probe success rate.
func (h Health) SuccessRate() float64 {
	if h.Checks > 0 {
		return float64(h.Successes) / float64(h.Checks)
	}
	if h.Checked() && h.Alive {
		return 1
	}
	return 0
}

// RecentSuccessRate is the success rate of the most recent samples.
func (h Health) RecentSuccessRate() float64 {
	if len(h.Samples) == 0 {
		return h.SuccessRate()
	}
	start := len(h.Samples) - 12
	if start < 0 {
		start = 0
	}
	alive := 0
	for _, sample := range h.Samples[start:] {
		if sample.Alive {
			alive++
		}
	}
	return float64(alive) / float64(len(h.Samples)-start)
}

// RecentFailureRate is the failed-attempt ratio over the most recent samples.
// Unlike RecentSuccessRate (which only sees fully dead rounds), this catches a
// node that repeatedly loses a few handshakes while still answering others.
func (h Health) RecentFailureRate() float64 {
	if len(h.Samples) > 0 {
		start := len(h.Samples) - 12
		if start < 0 {
			start = 0
		}
		attempts, failures := 0, 0
		for _, sample := range h.Samples[start:] {
			attempts += sample.attemptCount()
			failures += sample.failureCount()
		}
		if attempts > 0 {
			return float64(failures) / float64(attempts)
		}
	}
	if h.ProbeAttempts > 0 {
		return float64(clampCount(h.ProbeFailures, h.ProbeAttempts)) / float64(h.ProbeAttempts)
	}
	if h.Checks > 0 {
		return 1 - float64(h.Successes)/float64(h.Checks)
	}
	if h.Checked() && !h.Alive {
		return 1
	}
	return 0
}

// RecentTLSFailureRate is the failed TLS-path attempt ratio over the recent
// HTTPS probe samples. HTTP-only probes do not contribute to the denominator,
// so switching a test URL does not water down the TLS signal.
func (h Health) RecentTLSFailureRate() float64 {
	if len(h.Samples) > 0 {
		start := len(h.Samples) - 12
		if start < 0 {
			start = 0
		}
		attempts, failures := 0, 0
		for _, sample := range h.Samples[start:] {
			if !sample.probedTLS() {
				continue
			}
			attempts += sample.attemptCount()
			failures += sample.tlsFailureCount()
		}
		if attempts > 0 {
			return float64(failures) / float64(attempts)
		}
	}
	if h.TLSProbeAttempts > 0 {
		return float64(clampCount(h.TLSHandshakeFailures, h.TLSProbeAttempts)) / float64(h.TLSProbeAttempts)
	}
	return 0
}

// LifetimeFailureRate is the failed-attempt ratio since the record was
// created, falling back to legacy round counters for old state files.
func (h Health) LifetimeFailureRate() float64 {
	if h.ProbeAttempts > 0 {
		return float64(clampCount(h.ProbeFailures, h.ProbeAttempts)) / float64(h.ProbeAttempts)
	}
	if h.Checks > 0 {
		return 1 - float64(h.Successes)/float64(h.Checks)
	}
	if h.Checked() && !h.Alive {
		return 1
	}
	return 0
}

// LifetimeTLSFailureRate is the failed TLS-path attempt ratio since the
// record was created. Legacy states without TLS counters return zero.
func (h Health) LifetimeTLSFailureRate() float64 {
	if h.TLSProbeAttempts <= 0 {
		return 0
	}
	return float64(clampCount(h.TLSHandshakeFailures, h.TLSProbeAttempts)) / float64(h.TLSProbeAttempts)
}

// LatencyPercentile returns a latency percentile in milliseconds.
func (h Health) LatencyPercentile(percentile float64) int64 {
	values := make([]int64, 0, len(h.Samples)+1)
	for _, sample := range h.Samples {
		if sample.Alive && sample.LatencyMS > 0 {
			values = append(values, sample.LatencyMS)
		}
	}
	if len(values) == 0 && h.Alive && h.LatencyMS > 0 {
		values = append(values, h.LatencyMS)
	}
	if len(values) == 0 {
		return 0
	}
	slices.Sort(values)
	if percentile < 0 {
		percentile = 0
	}
	if percentile > 1 {
		percentile = 1
	}
	index := int(percentile * float64(len(values)))
	if index >= len(values) {
		index = len(values) - 1
	}
	return values[index]
}

// P50LatencyMS is the median observed latency.
func (h Health) P50LatencyMS() int64 { return h.LatencyPercentile(0.5) }

// P95LatencyMS is the tail latency.
func (h Health) P95LatencyMS() int64 { return h.LatencyPercentile(0.95) }

// ConsecutiveFailures counts the latest uninterrupted failure samples.
func (h Health) ConsecutiveFailures() int {
	failures := 0
	for index := len(h.Samples) - 1; index >= 0; index-- {
		if h.Samples[index].Alive {
			break
		}
		failures++
	}
	return failures
}

// SmartScore estimates node quality. Lower is better: a stable node with a low
// median latency and low jitter ranks before a fast but flapping node. Weights
// are deliberately large enough that a 1% intermittent TLS reset on a 40ms
// node outweighs a stable 80ms node:
//
//	1% * (12000 recent failure + 8000 recent TLS failure
//	      + 3000 lifetime failure + 2000 lifetime TLS failure) = 250 points.
//
// The recent window dominates so a node that recovers rises again; the
// lifetime terms keep a chronically flaky node penalized across windows.
const (
	smartRecentFailureWeight      = 12000
	smartRecentTLSFailureWeight   = 8000
	smartLifetimeFailureWeight    = 3000
	smartLifetimeTLSFailureWeight = 2000
	smartRecentSuccessWeight      = 4000
	smartLifetimeSuccessWeight    = 1500
	smartConsecutiveFailureWeight = 1500
	smartDeadPenalty              = 8000
)

func (h Health) SmartScore() int64 {
	if h.Unverified {
		return 1 << 40
	}
	if !h.Checked() {
		return (1 << 40) - 1
	}
	base := h.P50LatencyMS()
	if base <= 0 {
		base = h.LatencyMS
	}
	if base <= 0 {
		base = 5000
	}
	score := base
	score += int64(h.RecentFailureRate() * smartRecentFailureWeight)
	score += int64(h.RecentTLSFailureRate() * smartRecentTLSFailureWeight)
	score += int64(h.LifetimeFailureRate() * smartLifetimeFailureWeight)
	score += int64(h.LifetimeTLSFailureRate() * smartLifetimeTLSFailureWeight)
	score += int64((1 - h.RecentSuccessRate()) * smartRecentSuccessWeight)
	score += int64((1 - h.SuccessRate()) * smartLifetimeSuccessWeight)
	if p95 := h.P95LatencyMS(); p95 > base {
		score += (p95 - base) / 2
	}
	if !h.Alive {
		score += smartDeadPenalty
	}
	score += int64(h.ConsecutiveFailures()) * smartConsecutiveFailureWeight
	return score
}

// Event is a human-readable operation log entry shown in the UI.
type Event struct {
	At        time.Time `json:"at"`
	Level     string    `json:"level"`
	Message   string    `json:"message"`
	SourceID  string    `json:"source_id,omitempty"`
	ProfileID string    `json:"profile_id,omitempty"`
}

// NodeRecord tracks a node across snapshots so the UI can show churn and a
// graveyard of nodes that disappeared from their provider.
type NodeRecord struct {
	Fingerprint   string     `json:"fingerprint"`
	Name          string     `json:"name"`
	SourceID      string     `json:"source_id"`
	SourceName    string     `json:"source_name"`
	Type          string     `json:"type"`
	Server        string     `json:"server"`
	Port          int        `json:"port"`
	Country       Country    `json:"country"`
	FirstSeen     time.Time  `json:"first_seen"`
	LastSeen      time.Time  `json:"last_seen"`
	LastAliveAt   *time.Time `json:"last_alive_at,omitempty"`
	LastLatencyMS int64      `json:"last_latency_ms,omitempty"`
	DisappearedAt *time.Time `json:"disappeared_at,omitempty"`
}

// AliveDays is the observed lifespan in days. Live nodes run to now;
// disappeared nodes end at their last successful probe (or disappearance).
func (r NodeRecord) AliveDays(now time.Time) int {
	end := now
	if r.DisappearedAt != nil {
		end = *r.DisappearedAt
		if r.LastAliveAt != nil {
			end = *r.LastAliveAt
		}
	}
	if end.Before(r.FirstSeen) {
		return 0
	}
	return int(end.Sub(r.FirstSeen).Hours() / 24)
}

// State is the complete persisted application state except snapshots.
type State struct {
	Version     int                   `json:"version"`
	Sources     []Source              `json:"sources"`
	Profiles    []Profile             `json:"profiles"`
	Health      map[string]Health     `json:"health"`
	NodeHistory map[string]NodeRecord `json:"node_history,omitempty"`
	ProxyUsers  []ProxyUser           `json:"proxy_users,omitempty"`
	Proxy       ProxySettings         `json:"proxy,omitempty"`
	Gateway     *GatewaySettings      `json:"gateway,omitempty"`
	Events      []Event               `json:"events"`
	UpdatedAt   time.Time             `json:"updated_at"`
}

// GatewaySettings are runtime-editable settings for the transparent gateway.
// A nil pointer on State means "not configured yet"; the service initializes it
// from CLASHREV_GATEWAY_* defaults on first load.
type GatewaySettings struct {
	Enabled    bool   `json:"enabled"`
	Mode       string `json:"mode,omitempty"` // tproxy | tun
	IP         string `json:"ip,omitempty"`
	Interface  string `json:"interface,omitempty"`
	TProxyPort int    `json:"tproxy_port,omitempty"`
	DNSPort    int    `json:"dns_port,omitempty"`
	Firewall   string `json:"firewall,omitempty"`
	TUNDevice  string `json:"tun_device,omitempty"`
	TUNStack   string `json:"tun_stack,omitempty"`
	// IPv6Block drops forwarded IPv6 when ClashRev cannot proxy it (IPv4-only
	// gateway), so AAAA-capable domestic sites fall back to IPv4 instead of
	// bypassing the gateway.
	IPv6Block bool `json:"ipv6_block,omitempty"`
	// BlockQUIC rejects forwarded QUIC (HTTP/3) so browsers fall back to TCP.
	// QUIC is normally compensated through the UDP-capable node group; this
	// switch is a manual last resort (default off).
	BlockQUIC *bool `json:"quic_block,omitempty"`
}

// BoolPtr returns a pointer to value, used for optional persisted booleans
// whose absence has a non-zero default.
func BoolPtr(value bool) *bool { return &value }

// BlockQUICEnabled resolves the persisted QUIC switch. States written before
// the option existed default to off so HTTP/3 keeps working.
func (g GatewaySettings) BlockQUICEnabled() bool {
	if g.BlockQUIC == nil {
		return false
	}
	return *g.BlockQUIC
}

// ProxySettings are runtime-editable settings for the public proxy gateway.
type ProxySettings struct {
	ProfileID string `json:"profile_id,omitempty"`
	Mode      string `json:"mode,omitempty"`
	Port      int    `json:"port,omitempty"`
	// Rules is a local-proxy-only routing table applied when Mode is "rule".
	// It is prepended to the generated profile rules, so an explicit
	// domain/IP mapping wins over the built-in direct/geo rules. The output
	// subscription served on /sub/<token> is not affected.
	Rules []ProxyRule `json:"rules,omitempty"`
}

// ProxyRule maps one destination to a node, a strategy group or DIRECT.
//
// Match accepts a domain (matched as a suffix, so subdomains are included), an
// IPv4/IPv6 address, or a CIDR, each with an optional :port. Target is the
// exact mihomo proxy-group or proxy name; an empty target means DIRECT.
type ProxyRule struct {
	Match  string `json:"match"`
	Target string `json:"target,omitempty"`
}

// ProxyUser is a LAN proxy account. Passwords are stored as salted SHA-256
// hashes; the plaintext password never reaches state.json.
type ProxyUser struct {
	Username     string     `json:"username"`
	Salt         string     `json:"salt,omitempty"`
	PasswordHash string     `json:"password_hash,omitempty"`
	Enabled      bool       `json:"enabled"`
	QuotaBytes   int64      `json:"quota_bytes,omitempty"`
	UsedBytes    int64      `json:"used_bytes,omitempty"`
	ExpiresAt    *time.Time `json:"expires_at,omitempty"`
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
}

// Country is a normalized region detected from a proxy display name.
type Country struct {
	Code string `json:"code"`
	Name string `json:"name"`
	Flag string `json:"flag"`
	Rank int    `json:"-"`
}

// Node is a proxy enriched with source and region metadata.
type Node struct {
	Name string `json:"name"`
	// OriginalName is the upstream display name used to relink preserved
	// proxy-groups after de-duplication or collision renaming.
	OriginalName string         `json:"-"`
	SourceID     string         `json:"source_id"`
	SourceName   string         `json:"source_name"`
	Fingerprint  string         `json:"fingerprint"`
	Country      Country        `json:"country"`
	Health       Health         `json:"health"`
	Proxy        map[string]any `json:"-"`
}

// NodeSummary is the API-safe projection of a node.
type NodeSummary struct {
	Name        string     `json:"name"`
	SourceID    string     `json:"source_id"`
	SourceName  string     `json:"source_name"`
	Fingerprint string     `json:"fingerprint,omitempty"`
	Type        string     `json:"type"`
	Server      string     `json:"server"`
	Port        int        `json:"port"`
	Country     Country    `json:"country"`
	Alive       bool       `json:"alive"`
	Unverified  bool       `json:"unverified"`
	Method      string     `json:"method,omitempty"`
	LatencyMS   int64      `json:"latency_ms,omitempty"`
	CheckedAt   *time.Time `json:"checked_at,omitempty"`
	Error       string     `json:"error,omitempty"`
	SuccessRate float64    `json:"success_rate,omitempty"`
	P50MS       int64      `json:"p50_ms,omitempty"`
	P95MS       int64      `json:"p95_ms,omitempty"`
	Checks      int        `json:"checks,omitempty"`
	Spark       []int64    `json:"spark,omitempty"`
}

// GroupSummary describes a generated proxy group for previews.
type GroupSummary struct {
	Name      string   `json:"name"`
	Type      string   `json:"type"`
	Dimension string   `json:"dimension,omitempty"`
	Country   Country  `json:"country,omitempty"`
	Nodes     []string `json:"nodes"`
	// ConfigName is the original name stored in the profile's custom_groups or
	// manual_groups. It can differ from Name when the generated group had to be
	// renamed to avoid a collision, and lets the preview edit/delete the
	// correct configured entry.
	ConfigName string `json:"config_name,omitempty"`
	// Empty marks a configured group that currently matches no output nodes.
	// Such a group is omitted from the subscription YAML but is still returned
	// by the preview so it can be inspected, edited or deleted.
	Empty bool `json:"empty,omitempty"`
}

// BuildResult is the output of the configuration builder.
type BuildResult struct {
	YAML      []byte
	Nodes     []Node
	NodeCount int
	Alive     int
	Regions   int
	Groups    []GroupSummary
	Warnings  []string
	Sources   []string
	UserInfo  *SubscriptionUserInfo
}

// RuleQuery is one rule-lab lookup. Input may be a domain, an IP or a URL.
// Host/Port/Network are the normalized values actually used for matching.
type RuleQuery struct {
	Input   string `json:"input"`
	Host    string `json:"host,omitempty"`
	Port    int    `json:"port"`
	Network string `json:"network"`
}

// RuleMatch identifies the first rule that matched the simulated request.
type RuleMatch struct {
	Index   int    `json:"index"`
	Rule    string `json:"rule"`
	Type    string `json:"type"`
	Payload string `json:"payload,omitempty"`
	Target  string `json:"target"`
}

// RuleEvaluation records how the simulator handled one generated rule.
// Status is matched, passed, skipped or after_match.
type RuleEvaluation struct {
	Index  int    `json:"index"`
	Rule   string `json:"rule"`
	Type   string `json:"type,omitempty"`
	Target string `json:"target,omitempty"`
	Status string `json:"status"`
	Reason string `json:"reason,omitempty"`
}

// SimulationStep is one hop in the resolved rule -> group -> node path.
// Kind is rule, group, node or outbound.
type SimulationStep struct {
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	Type      string `json:"type,omitempty"`
	Detail    string `json:"detail,omitempty"`
	Status    string `json:"status,omitempty"`
	LatencyMS int64  `json:"latency_ms,omitempty"`
}

// SimulationResult is the final outbound selected by the simulator.
// Kind is direct, reject, node, group or unknown.
type SimulationResult struct {
	Kind      string   `json:"kind"`
	Name      string   `json:"name"`
	Type      string   `json:"type,omitempty"`
	Detail    string   `json:"detail,omitempty"`
	Status    string   `json:"status,omitempty"`
	LatencyMS int64    `json:"latency_ms,omitempty"`
	Members   []string `json:"members,omitempty"`
}

// RuleSimulation is the API response of the rule lab.
type RuleSimulation struct {
	Query       RuleQuery        `json:"query"`
	InputKind   string           `json:"input_kind"`
	Matched     *RuleMatch       `json:"matched,omitempty"`
	Path        []SimulationStep `json:"path"`
	Result      SimulationResult `json:"result"`
	Rules       []RuleEvaluation `json:"rules"`
	Skipped     int              `json:"skipped"`
	Warnings    []string         `json:"warnings"`
	GeneratedAt time.Time        `json:"generated_at"`
}

// GeoFile describes one geodata asset used by the embedded mihomo core.
type GeoFile struct {
	Key             string     `json:"key"`
	Name            string     `json:"name"`
	Exists          bool       `json:"exists"`
	Size            int64      `json:"size,omitempty"`
	ModifiedAt      *time.Time `json:"modified_at,omitempty"`
	RemoteSize      int64      `json:"remote_size,omitempty"`
	UpdateAvailable bool       `json:"update_available,omitempty"`
}

// CoreStatus is the public, read-only state of the embedded mihomo core.
type CoreStatus struct {
	Enabled          bool       `json:"enabled"`
	Running          bool       `json:"running"`
	State            string     `json:"state"`
	ProfileID        string     `json:"profile_id,omitempty"`
	ProfileName      string     `json:"profile_name,omitempty"`
	MixedPort        int        `json:"mixed_port"`
	Mode             string     `json:"mode,omitempty"`
	BindAddress      string     `json:"bind_address"`
	AllowLAN         bool       `json:"allow_lan"`
	AuthRequired     bool       `json:"auth_required"`
	AuthUsers        int        `json:"auth_users"`
	LocalProxy       string     `json:"local_proxy,omitempty"`
	LANAddresses     []string   `json:"lan_addresses,omitempty"`
	InternalPort     int        `json:"internal_port,omitempty"`
	GatewayRunning   bool       `json:"gateway_running"`
	GatewayAddr      string     `json:"gateway_addr,omitempty"`
	GatewayError     string     `json:"gateway_error,omitempty"`
	GatewayConns     int64      `json:"gateway_connections,omitempty"`
	Upgrading        bool       `json:"upgrading"`
	UpgradeProgress  string     `json:"upgrade_progress,omitempty"`
	UpgradeError     string     `json:"upgrade_error,omitempty"`
	Version          string     `json:"version,omitempty"`
	LatestVersion    string     `json:"latest_version,omitempty"`
	UpdateAvailable  bool       `json:"update_available"`
	VersionError     string     `json:"version_error,omitempty"`
	ReleaseURL       string     `json:"release_url,omitempty"`
	VersionCheckedAt *time.Time `json:"version_checked_at,omitempty"`
	Geo              []GeoFile  `json:"geo,omitempty"`
	GeoAutoUpdate    bool       `json:"geo_auto_update"`
	GeoUpdating      bool       `json:"geo_updating"`
	GeoError         string     `json:"geo_error,omitempty"`
	GeoCheckedAt     *time.Time `json:"geo_checked_at,omitempty"`
	Error            string     `json:"error,omitempty"`
	AppliedAt        *time.Time `json:"applied_at,omitempty"`
}
