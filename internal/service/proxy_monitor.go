package service

import (
	"context"
	"fmt"
	"sort"
	"strings"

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

// ProxyLogs returns recent forwarded connection summaries from both the
// explicit proxy and the transparent gateway.
func (s *Service) ProxyLogs(filter gateway.LogFilter) []gateway.LogEntry {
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
	}
	return filterProxyLogs(logs, filter)
}

func filterProxyLogs(logs []gateway.LogEntry, filter gateway.LogFilter) []gateway.LogEntry {
	limit := filter.Limit
	if limit <= 0 {
		limit = 200
	}
	if limit > 1000 {
		limit = 1000
	}
	query := strings.ToLower(strings.TrimSpace(filter.Query))
	user := strings.TrimSpace(filter.User)
	status := strings.TrimSpace(filter.Status)
	sort.SliceStable(logs, func(i, j int) bool {
		if logs[i].At.Equal(logs[j].At) {
			return logs[i].ID > logs[j].ID
		}
		return logs[i].At.After(logs[j].At)
	})
	out := make([]gateway.LogEntry, 0, limit)
	for _, entry := range logs {
		if user != "" && entry.User != user {
			continue
		}
		if status != "" && entry.Status != status {
			continue
		}
		if query != "" {
			haystack := strings.ToLower(entry.Source + " " + entry.User + " " + entry.Client + " " + entry.ClientMAC + " " + entry.ClientName + " " + entry.Target + " " + entry.Status + " " + entry.Error)
			if !strings.Contains(haystack, query) {
				continue
			}
		}
		out = append(out, entry)
		if len(out) >= limit {
			break
		}
	}
	return out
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
