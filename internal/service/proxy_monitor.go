package service

import "clashrev/internal/gateway"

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
