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

	// GroupType* is the Clash proxy-group type used for generated groups.
	GroupTypeSelect      = "select"
	GroupTypeURLTest     = "url-test"
	GroupTypeFallback    = "fallback"
	GroupTypeLoadBalance = "load-balance"

	SortLatency = "latency"
	SortName    = "name"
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
// the (potentially large) proxy arrays.
type Snapshot struct {
	SourceID  string           `json:"source_id"`
	FetchedAt time.Time        `json:"fetched_at"`
	Proxies   []map[string]any `json:"proxies"`
}

// Health is the cached result of a node liveness probe. Fingerprints are
// stable across source refreshes because they exclude the display name.
type Health struct {
	Alive      bool       `json:"alive"`
	Unverified bool       `json:"unverified,omitempty"`
	LatencyMS  int64      `json:"latency_ms,omitempty"`
	CheckedAt  *time.Time `json:"checked_at,omitempty"`
	Error      string     `json:"error,omitempty"`
}

// Checked reports whether this health record contains a probe result.
func (h Health) Checked() bool { return h.CheckedAt != nil }

// Event is a human-readable operation log entry shown in the UI.
type Event struct {
	At        time.Time `json:"at"`
	Level     string    `json:"level"`
	Message   string    `json:"message"`
	SourceID  string    `json:"source_id,omitempty"`
	ProfileID string    `json:"profile_id,omitempty"`
}

// State is the complete persisted application state except snapshots.
type State struct {
	Version   int               `json:"version"`
	Sources   []Source          `json:"sources"`
	Profiles  []Profile         `json:"profiles"`
	Health    map[string]Health `json:"health"`
	Events    []Event           `json:"events"`
	UpdatedAt time.Time         `json:"updated_at"`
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
	Name        string         `json:"name"`
	SourceID    string         `json:"source_id"`
	SourceName  string         `json:"source_name"`
	Fingerprint string         `json:"fingerprint"`
	Country     Country        `json:"country"`
	Health      Health         `json:"health"`
	Proxy       map[string]any `json:"-"`
}

// NodeSummary is the API-safe projection of a node.
type NodeSummary struct {
	Name       string     `json:"name"`
	SourceID   string     `json:"source_id"`
	SourceName string     `json:"source_name"`
	Type       string     `json:"type"`
	Server     string     `json:"server"`
	Port       int        `json:"port"`
	Country    Country    `json:"country"`
	Alive      bool       `json:"alive"`
	Unverified bool       `json:"unverified"`
	LatencyMS  int64      `json:"latency_ms,omitempty"`
	CheckedAt  *time.Time `json:"checked_at,omitempty"`
	Error      string     `json:"error,omitempty"`
}

// GroupSummary describes a generated proxy group for previews.
type GroupSummary struct {
	Name      string   `json:"name"`
	Type      string   `json:"type"`
	Dimension string   `json:"dimension,omitempty"`
	Country   Country  `json:"country,omitempty"`
	Nodes     []string `json:"nodes"`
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
