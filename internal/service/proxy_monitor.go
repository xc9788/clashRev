package service

import (
	"context"
	"fmt"

	"clashrev/internal/core"
	"clashrev/internal/gateway"
)

// ProxyStats returns live gateway traffic and chart samples.
func (s *Service) ProxyStats() gateway.TrafficStats {
	s.gatewayMu.RLock()
	server := s.gateway
	s.gatewayMu.RUnlock()
	if server == nil {
		return gateway.TrafficStats{Samples: []gateway.TrafficSample{}}
	}
	return server.Stats()
}

// ProxyLogs returns recent forwarded connection summaries.
func (s *Service) ProxyLogs(filter gateway.LogFilter) []gateway.LogEntry {
	s.gatewayMu.RLock()
	server := s.gateway
	s.gatewayMu.RUnlock()
	if server == nil {
		return []gateway.LogEntry{}
	}
	return server.Logs(filter)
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
