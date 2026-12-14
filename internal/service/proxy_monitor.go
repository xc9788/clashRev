package service

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"clashrev/internal/core"
	"clashrev/internal/gateway"
)

// ProxyStats returns live explicit-proxy and transparent-gateway traffic plus
// the merged chart samples.
func (s *Service) ProxyStats() gateway.TrafficStats {
	s.gatewayMu.RLock()
	server := s.gateway
	s.gatewayMu.RUnlock()
	stats := gateway.TrafficStats{Samples: []gateway.TrafficSample{}}
	if server != nil {
		stats = server.Stats()
	}
	snapshot := s.transparent.snapshot()
	stats.Up += snapshot.Up
	stats.Down += snapshot.Down
	stats.Connections += snapshot.Active
	stats.TotalConnections += snapshot.Total
	stats.Samples = mergeTrafficSamples(stats.Samples, snapshot.Samples)
	return stats
}

// ProxyLogs returns one page of recent forwarded connection summaries from
// both the explicit proxy and the transparent gateway, plus the total number
// of entries that match the filter.
func (s *Service) ProxyLogs(filter gateway.LogFilter) ([]gateway.LogEntry, int) {
	s.gatewayMu.RLock()
	server := s.gateway
	s.gatewayMu.RUnlock()
	logs := make([]gateway.LogEntry, 0, 64)
	if server != nil {
		logs = append(logs, server.Logs(gateway.LogFilter{Limit: 1000})...)
	}
	logs = append(logs, s.transparent.logsCopy()...)
	for i := range logs {
		s.enrichLogIdentity(&logs[i])
		if s.enrichLogRoute(&logs[i]) && server != nil && logs[i].Source == "代理" {
			// Persist the answer in the gateway ring. Otherwise the node only
			// lives in the short-lived route cache and a page reload shows a
			// blank cell until another request happens to touch the same host.
			server.AnnotateLog(logs[i].ID, logs[i].Node, logs[i].Group, logs[i].Chain, logs[i].Protocol)
		}
		if logs[i].Status == "active" && !logs[i].At.IsZero() {
			logs[i].DurationMS = liveDuration(logs[i].At, time.Now())
		}
	}
	return filterProxyLogs(logs, filter)
}

// enrichLogRoute fills the actual kernel chain for entries created by the
// explicit proxy. Transparent entries already carry it. It reports whether the
// entry gained a route so the caller can persist it back into the log ring.
func (s *Service) enrichLogRoute(entry *gateway.LogEntry) bool {
	if entry == nil || entry.Node != "" {
		return false
	}
	route, ok := s.transparent.lookupRoute(entry.Target)
	if !ok {
		return false
	}
	entry.Node = route.node
	entry.Group = route.group
	entry.Chain = route.chain
	if entry.Protocol == "" {
		entry.Protocol = route.protocol
	}
	return true
}

func filterProxyLogs(logs []gateway.LogEntry, filter gateway.LogFilter) ([]gateway.LogEntry, int) {
	limit := filter.Limit
	if limit <= 0 {
		limit = 200
	}
	if limit > 1000 {
		limit = 1000
	}
	offset := filter.Offset
	if offset < 0 {
		offset = 0
	}
	query := strings.ToLower(strings.TrimSpace(filter.Query))
	source := strings.TrimSpace(filter.Source)
	user := strings.TrimSpace(filter.User)
	status := strings.TrimSpace(filter.Status)
	sort.SliceStable(logs, func(i, j int) bool {
		if logs[i].At.Equal(logs[j].At) {
			return logs[i].ID > logs[j].ID
		}
		return logs[i].At.After(logs[j].At)
	})
	matched := make([]gateway.LogEntry, 0, len(logs))
	for _, entry := range logs {
		if source != "" && entry.Source != source {
			continue
		}
		if user != "" && entry.User != user {
			continue
		}
		if status != "" && entry.Status != status {
			continue
		}
		if query != "" {
			haystack := strings.ToLower(entry.Source + " " + entry.User + " " + entry.Client + " " + entry.ClientMAC + " " + entry.ClientName + " " + entry.Target + " " + entry.Protocol + " " + entry.Node + " " + entry.Group + " " + entry.Chain + " " + entry.Status + " " + entry.Error)
			if !strings.Contains(haystack, query) {
				continue
			}
		}
		matched = append(matched, entry)
	}
	total := len(matched)
	if offset >= total {
		return []gateway.LogEntry{}, total
	}
	end := offset + limit
	if end > total {
		end = total
	}
	return matched[offset:end], total
}

// dropProxyConnections closes active gateway connections after auth/quota
// policy changes.
func (s *Service) dropProxyConnections() {
	s.gatewayMu.RLock()
	server := s.gateway
	s.gatewayMu.RUnlock()
	if server != nil {
		server.DropAll()
	}
}

// ClearProxyLogs drops the in-memory forwarding log ring.
func (s *Service) ClearProxyLogs() {
	s.gatewayMu.RLock()
	server := s.gateway
	s.gatewayMu.RUnlock()
	if server != nil {
		server.ClearLogs()
	}
	s.transparent.clearLogs()
}

// ProxyGroups returns the kernel selector groups and their current members.
func (s *Service) ProxyGroups(ctx context.Context) ([]core.ProxyGroup, error) {
	if s.core == nil {
		return nil, fmt.Errorf("mihomo 内核未启用")
	}
	return s.core.Groups(ctx)
}

// SelectProxyNode switches a selector group at runtime.
func (s *Service) SelectProxyNode(ctx context.Context, group, node string) error {
	if s.core == nil {
		return fmt.Errorf("mihomo 内核未启用")
	}
	return s.core.SelectNode(ctx, group, node)
}

// TestProxyGroup delay-tests every member of a group using the configured
// health-check URL.
func (s *Service) TestProxyGroup(ctx context.Context, group string) (map[string]int64, error) {
	if s.core == nil {
		return nil, fmt.Errorf("mihomo 内核未启用")
	}
	return s.core.TestGroup(ctx, group, s.cfg.CoreTestURL, s.cfg.CoreTestTimeout)
}
