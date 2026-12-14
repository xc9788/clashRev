package service

import (
	"context"

	"clashrev/internal/gateway"
	"clashrev/internal/traffic"
)

// recordTraffic forwards a finished gateway connection to the persistent
// traffic recorder. The store only enqueues, so the proxy data path is never
// blocked by SQLite.
func (s *Service) recordTraffic(entry gateway.LogEntry) {
	if s.traffic == nil {
		return
	}
	client := clientHost(entry.Client)
	ident := s.clientIdentity(client)
	if entry.ClientMAC == "" {
		entry.ClientMAC = ident.MAC
	}
	if entry.ClientName == "" {
		entry.ClientName = ident.Name
	}
	if entry.ClientScope == "" {
		entry.ClientScope = deviceScope(ident)
	}
	if entry.Node == "" {
		if route, ok := s.transparent.lookupRoute(entry.Target); ok {
			entry.Node = route.node
			entry.Group = route.group
			entry.Chain = route.chain
			if entry.Protocol == "" {
				entry.Protocol = route.protocol
			}
		}
	}
	// Keep the in-memory log row in sync with the persisted detail. The
	// explicit proxy emits OnLog exactly when the connection closes, which is
	// the last moment the route cache is guaranteed to be available.
	if entry.Node != "" && entry.Source == "代理" {
		s.gatewayMu.RLock()
		server := s.gateway
		s.gatewayMu.RUnlock()
		if server != nil {
			server.AnnotateLog(entry.ID, entry.Node, entry.Group, entry.Chain, entry.Protocol)
		}
	}
	s.traffic.Record(traffic.Entry{
		TS:          entry.At,
		User:        entry.User,
		ClientIP:    client,
		ClientMAC:   entry.ClientMAC,
		ClientName:  entry.ClientName,
		ClientScope: entry.ClientScope,
		Host:        entry.Target,
		Protocol:    entry.Protocol,
		Node:        entry.Node,
		Group:       entry.Group,
		Chain:       entry.Chain,
		Status:      entry.Status,
		Up:          entry.Up,
		Down:        entry.Down,
		DurationMS:  entry.DurationMS,
	})
}

// Traffic exposes the recorder for the HTTP layer. It may be nil when the
// database could not be opened; callers should check.
func (s *Service) Traffic() *traffic.Store { return s.traffic }

// TrafficLogs returns one page of recent per-connection rows (24 hour
// retention) plus the total number of matching rows.
func (s *Service) TrafficLogs(filter traffic.Filter) ([]traffic.Entry, int, error) {
	if s.traffic == nil {
		return nil, 0, invalid("流量记录未启用")
	}
	return s.traffic.LogsPage(filter)
}

// TrafficSummary returns the seven-day hourly aggregate report.
func (s *Service) TrafficSummary(filter traffic.SummaryFilter) (any, error) {
	if s.traffic == nil {
		return nil, invalid("流量记录未启用")
	}
	return s.traffic.Summary(filter)
}

// TrafficSites returns the effective site rules.
func (s *Service) TrafficSites() (traffic.SitesConfig, error) {
	if s.traffic == nil {
		return traffic.SitesConfig{}, invalid("流量记录未启用")
	}
	return s.traffic.Sites(), nil
}

// SaveTrafficSites persists site-rule overrides and reloads the classifier.
func (s *Service) SaveTrafficSites(input traffic.SitesConfig) error {
	if s.traffic == nil {
		return invalid("流量记录未启用")
	}
	return s.traffic.SaveSites(input)
}

// RefreshTrafficSites fetches the configured remote rule file now.
func (s *Service) RefreshTrafficSites(ctx context.Context) error {
	if s.traffic == nil {
		return invalid("流量记录未启用")
	}
	return s.traffic.RefreshSites(ctx)
}

// ClearTraffic removes all persisted traffic rows.
func (s *Service) ClearTraffic() error {
	if s.traffic == nil {
		return invalid("流量记录未启用")
	}
	return s.traffic.Clear()
}
