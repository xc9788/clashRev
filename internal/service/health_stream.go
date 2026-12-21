package service

import (
	"context"
	"sort"
	"strconv"
	"strings"
	"time"

	"clashrev/internal/builder"
	"clashrev/internal/health"
	"clashrev/internal/model"
	"clashrev/internal/region"
)

// CheckNodeEvent is the per-node payload emitted by a streaming health check.
type CheckNodeEvent struct {
	Fingerprint string        `json:"fingerprint"`
	Name        string        `json:"name"`
	SourceID    string        `json:"source_id"`
	SourceName  string        `json:"source_name"`
	Type        string        `json:"type"`
	Country     model.Country `json:"country"`
	Status      string        `json:"status"`
	Method      string        `json:"method,omitempty"`
	LatencyMS   int64         `json:"latency_ms,omitempty"`
	CheckedAt   *time.Time    `json:"checked_at,omitempty"`
	Error       string        `json:"error,omitempty"`
}

// CheckStreamEvent is one NDJSON frame in the streaming health-check endpoint.
type CheckStreamEvent struct {
	Type       string          `json:"type"`
	Total      int             `json:"total"`
	Completed  int             `json:"completed"`
	Alive      int             `json:"alive"`
	Dead       int             `json:"dead"`
	Unverified int             `json:"unverified"`
	Pending    int             `json:"pending"`
	StartedAt  time.Time       `json:"started_at,omitempty"`
	FinishedAt *time.Time      `json:"finished_at,omitempty"`
	Cancelled  bool            `json:"cancelled,omitempty"`
	Error      string          `json:"error,omitempty"`
	Node       *CheckNodeEvent `json:"node,omitempty"`
}

type checkCandidate struct {
	health.Candidate
	summary model.NodeSummary
}

// CheckFilterStream probes every node matching filter and emits one frame per
// completed probe. It is the streaming counterpart of CheckAll and CheckSource
// and is intentionally filter-aware so the UI can re-check only the current
// country/source/status/search selection.
func (s *Service) CheckFilterStream(ctx context.Context, filter NodeFilter, emit func(CheckStreamEvent)) (int, error) {
	started := s.now()
	candidates := s.checkCandidates(filter)
	total := len(candidates)
	emit(CheckStreamEvent{
		Type:      "start",
		Total:     total,
		Pending:   total,
		StartedAt: started,
	})
	if total == 0 {
		finished := s.now()
		emit(CheckStreamEvent{
			Type:       "done",
			Total:      0,
			StartedAt:  started,
			FinishedAt: &finished,
		})
		return 0, nil
	}

	cctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	if !s.acquireHealth(cctx) {
		if cctx.Err() != nil {
			return 0, cctx.Err()
		}
		return 0, nil
	}
	defer s.releaseHealth()

	meta := make(map[string]checkCandidate, total)
	probeCandidates := make([]health.Candidate, 0, total)
	for _, candidate := range candidates {
		meta[candidate.Fingerprint] = candidate
		probeCandidates = append(probeCandidates, candidate.Candidate)
	}

	alive, dead, unverified, completed := 0, 0, 0, 0
	collected := make([]struct {
		fingerprint string
		health      model.Health
	}, 0, 16)
	flush := func() {
		if len(collected) == 0 {
			return
		}
		s.mu.Lock()
		for _, item := range collected {
			result := item.health
			previous := s.state.Health[item.fingerprint]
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
			s.state.Health[item.fingerprint] = result
			s.recordHealthLocked(item.fingerprint, result)
		}
		s.persistLocked()
		s.mu.Unlock()
		collected = collected[:0]
	}

	s.checker.CheckEach(cctx, probeCandidates, func(candidate health.Candidate, result model.Health) {
		if result.CheckedAt == nil {
			return
		}
		completed++
		switch {
		case result.Alive:
			alive++
		case result.Unverified:
			unverified++
		default:
			dead++
		}
		event := CheckStreamEvent{
			Type:       "progress",
			Total:      total,
			Completed:  completed,
			Alive:      alive,
			Dead:       dead,
			Unverified: unverified,
			Pending:    total - completed,
			StartedAt:  started,
		}
		if candidateMeta, ok := meta[candidate.Fingerprint]; ok {
			summary := candidateMeta.summary
			summary.Alive = result.Alive
			summary.Unverified = result.Unverified
			summary.Method = result.Method
			summary.LatencyMS = result.LatencyMS
			summary.CheckedAt = result.CheckedAt
			summary.Error = result.Error
			event.Node = &CheckNodeEvent{
				Fingerprint: summary.Fingerprint,
				Name:        summary.Name,
				SourceID:    summary.SourceID,
				SourceName:  summary.SourceName,
				Type:        summary.Type,
				Country:     summary.Country,
				Status:      nodeStatus(summary),
				Method:      result.Method,
				LatencyMS:   result.LatencyMS,
				CheckedAt:   result.CheckedAt,
				Error:       result.Error,
			}
		}
		collected = append(collected, struct {
			fingerprint string
			health      model.Health
		}{fingerprint: candidate.Fingerprint, health: result})
		if len(collected) >= 16 {
			flush()
		}
		emit(event)
	})
	flush()

	if completed > 0 {
		s.mu.Lock()
		s.eventLocked("info", checkStreamSummary(completed, alive, dead, unverified, filter), "", "")
		s.mu.Unlock()
	}
	finished := s.now()
	done := CheckStreamEvent{
		Type:       "done",
		Total:      total,
		Completed:  completed,
		Alive:      alive,
		Dead:       dead,
		Unverified: unverified,
		Pending:    total - completed,
		StartedAt:  started,
		FinishedAt: &finished,
		Cancelled:  cctx.Err() != nil && completed < total,
	}
	emit(done)
	return completed, nil
}

func checkStreamSummary(completed, alive, dead, unverified int, filter NodeFilter) string {
	scope := "全部节点"
	switch {
	case filter.Country != "":
		scope = "地区 " + strings.ToUpper(filter.Country)
	case filter.SourceID != "":
		scope = "指定订阅源"
	case strings.TrimSpace(filter.Query) != "":
		scope = "搜索筛选"
	case filter.Status != "":
		scope = "状态筛选"
	}
	return "流式健康检测完成：" + scope + " " + strconv.Itoa(completed) + " 个，可用 " + strconv.Itoa(alive) + "，不可用 " + strconv.Itoa(dead) + "，未验证 " + strconv.Itoa(unverified)
}

// checkCandidates mirrors the filter semantics of Nodes but keeps the wire
// fields needed by the prober.
func (s *Service) checkCandidates(filter NodeFilter) []checkCandidate {
	state, snapshots := s.snapshotState()
	snapshotIDs := make([]string, 0, len(snapshots))
	for id := range snapshots {
		snapshotIDs = append(snapshotIDs, id)
	}
	sort.Strings(snapshotIDs)
	query := strings.ToLower(strings.TrimSpace(filter.Query))
	countryFilter := strings.ToUpper(strings.TrimSpace(filter.Country))
	statusFilter := strings.ToLower(strings.TrimSpace(filter.Status))
	seen := make(map[string]struct{})
	out := make([]checkCandidate, 0)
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
			if filter.SourceID != "" && summary.SourceID != filter.SourceID {
				continue
			}
			if countryFilter != "" && !strings.EqualFold(summary.Country.Code, countryFilter) {
				continue
			}
			if statusFilter != "" && nodeStatus(summary) != statusFilter {
				continue
			}
			if query != "" {
				haystack := strings.ToLower(summary.Name + " " + summary.Server + " " + summary.SourceName + " " + summary.Type + " " + summary.Country.Name + " " + summary.Country.Code)
				if !strings.Contains(haystack, query) {
					continue
				}
			}
			out = append(out, checkCandidate{
				Candidate: health.Candidate{
					Fingerprint: fingerprint,
					Type:        typ,
					Server:      server,
					Port:        port,
					Proxy:       proxy,
				},
				summary: summary,
			})
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].summary.Name < out[j].summary.Name
	})
	return out
}
