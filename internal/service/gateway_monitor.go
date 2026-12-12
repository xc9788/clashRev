package service

import (
	"context"
	"fmt"
	"net"
	"sort"
	"strings"
	"sync"
	"time"

	"clashrev/internal/core"
	"clashrev/internal/gateway"
	"clashrev/internal/netgate"
)

// transparentMonitor turns mihomo's live /connections list into the same
// log/traffic records the explicit 18787 gateway already produces. It only
// observes; it never sits in the forwarding path.
type transparentMonitor struct {
	mu    sync.Mutex
	seen  map[string]*transparentConn
	logs  []gateway.LogEntry
	next  int64
	up    int64
	down  int64
	total int64
	activ int64

	// routes remembers the kernel's outbound chain per destination host for
	// loopback connections (the explicit 18787 proxy). It lets the explicit
	// gateway label a finished connection with the node that actually carried
	// it, even though the gateway itself only knows the target.
	routes map[string]routeInfo

	lastUp     int64
	lastDown   int64
	lastSample time.Time
	samples    []gateway.TrafficSample
}

type transparentConn struct {
	start    time.Time
	sourceIP string
	target   string
	protocol string
	node     string
	chain    string
	up       int64
	down     int64
}

// routeInfo is the kernel's actual egress path for one destination host.
type routeInfo struct {
	protocol string
	node     string
	chain    string
	seen     time.Time
}

// routeTTL bounds how long a chain snapshot is reused after the kernel stops
// reporting the connection. Short explicit connections can finish between
// polls; a slightly stale chain is still far more useful than a blank cell.
const routeTTL = 30 * time.Second

func newTransparentMonitor() transparentMonitor {
	return transparentMonitor{
		seen:   map[string]*transparentConn{},
		routes: map[string]routeInfo{},
	}
}

func (s *Service) transparentLoop(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			s.pollTransparent(ctx, now)
		}
	}
}

func (s *Service) pollTransparent(ctx context.Context, now time.Time) {
	if s.core == nil {
		return
	}
	coreStatus := s.core.Status()
	if !coreStatus.Running {
		// A dead kernel must not leave TPROXY rules pointing at a closed port.
		if s.netgate != nil && coreStatus.State == "error" {
			s.stopGateway()
		}
		return
	}
	conns, err := s.core.Connections(ctx)
	if err != nil {
		return
	}
	// Keep the loopback chain index fresh even when transparent mode is off:
	// the explicit 18787 proxy also forwards through the kernel.
	s.transparent.observeRoutes(conns, now)
	if s.netgate == nil {
		return
	}
	status := s.netgate.Status()
	if !status.Enabled || !status.Running {
		return
	}
	s.observeTransparent(conns, status.IP, now)
}

func (s *Service) observeTransparent(conns []core.Connection, gatewayIP string, now time.Time) {
	current := make(map[string]*transparentConn, len(conns))
	var closed []gateway.LogEntry

	s.transparent.mu.Lock()
	for _, conn := range conns {
		source := strings.TrimSpace(conn.Metadata.SourceIP)
		if source == "" || isLoopbackIP(source) || (gatewayIP != "" && source == gatewayIP) {
			continue
		}
		target := connectionTarget(conn)
		if target == "" {
			continue
		}
		up := conn.Upload
		down := conn.Download
		if up < 0 {
			up = 0
		}
		if down < 0 {
			down = 0
		}
		existing, ok := s.transparent.seen[conn.ID]
		if !ok {
			node, chain := chainSummary(conn.Chains)
			existing = &transparentConn{
				start:    conn.Start,
				sourceIP: source,
				target:   target,
				protocol: gateway.ClassifyProtocol(conn.Metadata.Network, conn.Metadata.DestinationPort),
				node:     node,
				chain:    chain,
				up:       up,
				down:     down,
			}
			if existing.start.IsZero() {
				existing.start = now
			}
			s.transparent.up += up
			s.transparent.down += down
			s.transparent.seen[conn.ID] = existing
		} else {
			if up > existing.up {
				s.transparent.up += up - existing.up
				existing.up = up
			}
			if down > existing.down {
				s.transparent.down += down - existing.down
				existing.down = down
			}
			existing.target = target
			if existing.node == "" {
				existing.node, existing.chain = chainSummary(conn.Chains)
			}
			if existing.protocol == "" {
				existing.protocol = gateway.ClassifyProtocol(conn.Metadata.Network, conn.Metadata.DestinationPort)
			}
		}
		current[conn.ID] = existing
	}
	for id, item := range s.transparent.seen {
		if _, ok := current[id]; ok {
			continue
		}
		ident := s.clientIdentity(item.sourceIP)
		entry := gateway.LogEntry{
			ID:          s.transparent.next,
			At:          item.start,
			Source:      "网关",
			User:        "网关",
			Client:      item.sourceIP,
			ClientMAC:   ident.MAC,
			ClientName:  ident.Name,
			ClientScope: deviceScope(ident),
			Target:      item.target,
			Protocol:    item.protocol,
			Node:        item.node,
			Chain:       item.chain,
			Status:      "ok",
			DurationMS:  now.Sub(item.start).Milliseconds(),
			Up:          item.up,
			Down:        item.down,
		}
		s.transparent.next++
		if entry.DurationMS < 0 {
			entry.DurationMS = 0
		}
		s.transparent.logs = append(s.transparent.logs, entry)
		if len(s.transparent.logs) > 1000 {
			s.transparent.logs = append([]gateway.LogEntry(nil), s.transparent.logs[len(s.transparent.logs)-1000:]...)
		}
		s.transparent.total++
		closed = append(closed, entry)
		delete(s.transparent.seen, id)
	}
	s.transparent.activ = int64(len(current))
	s.transparent.sampleLocked(now)
	s.transparent.mu.Unlock()

	// The traffic store only enqueues, but keep it outside the monitor lock so
	// a slow SQLite writer can never delay the next poll.
	for _, entry := range closed {
		s.recordTraffic(entry)
	}
}

// observeRoutes indexes the actual kernel chain for loopback connections. Those
// are the connections the explicit 18787 gateway opens towards mihomo, and they
// carry the real outbound node the gateway itself cannot see.
func (m *transparentMonitor) observeRoutes(conns []core.Connection, now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.routes == nil {
		m.routes = map[string]routeInfo{}
	}
	for _, conn := range conns {
		if !isLoopbackIP(conn.Metadata.SourceIP) {
			continue
		}
		key := routeHost(conn.Metadata.Host, conn.Metadata.DestinationIP)
		if key == "" {
			continue
		}
		node, chain := chainSummary(conn.Chains)
		m.routes[key] = routeInfo{
			protocol: gateway.ClassifyProtocol(conn.Metadata.Network, conn.Metadata.DestinationPort),
			node:     node,
			chain:    chain,
			seen:     now,
		}
	}
	for key, item := range m.routes {
		if now.Sub(item.seen) > routeTTL {
			delete(m.routes, key)
		}
	}
}

// lookupRoute returns the most recent kernel chain for a target such as
// "example.com:443". It is safe to call from any goroutine.
func (m *transparentMonitor) lookupRoute(target string) (routeInfo, bool) {
	key := routeHost(target, "")
	if key == "" {
		return routeInfo{}, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	item, ok := m.routes[key]
	return item, ok
}

// chainSummary turns mihomo's chains array into the display node (the last
// hop) plus a readable full path.
func chainSummary(chains []string) (node, chain string) {
	parts := make([]string, 0, len(chains))
	for _, item := range chains {
		item = strings.TrimSpace(item)
		if item != "" {
			parts = append(parts, item)
		}
	}
	if len(parts) == 0 {
		return "", ""
	}
	return parts[len(parts)-1], strings.Join(parts, " → ")
}

// routeHost normalises a target or a connection's host/destination into the
// key used by the chain index. Only the host is kept because the kernel routes
// by rule, not by destination port, and the gateway and monitor must agree on
// the key.
func routeHost(host, destinationIP string) string {
	host = strings.TrimSpace(host)
	if host == "" {
		host = strings.TrimSpace(destinationIP)
	}
	if host == "" {
		return ""
	}
	if idx := strings.Index(host, "://"); idx >= 0 {
		host = host[idx+3:]
	}
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	host = strings.TrimSuffix(host, ".")
	return strings.ToLower(host)
}

func (m *transparentMonitor) sampleLocked(now time.Time) {
	if m.lastSample.IsZero() {
		m.lastUp = m.up
		m.lastDown = m.down
		m.lastSample = now
		return
	}
	if now.Sub(m.lastSample) < 800*time.Millisecond {
		return
	}
	sample := gateway.TrafficSample{
		At:          now,
		Up:          m.up - m.lastUp,
		Down:        m.down - m.lastDown,
		Connections: m.activ,
	}
	m.lastUp = m.up
	m.lastDown = m.down
	m.lastSample = now
	m.samples = append(m.samples, sample)
	if len(m.samples) > 180 {
		m.samples = append([]gateway.TrafficSample(nil), m.samples[len(m.samples)-180:]...)
	}
}

type transparentSnapshot struct {
	Up      int64
	Down    int64
	Total   int64
	Active  int64
	Samples []gateway.TrafficSample
}

func (m *transparentMonitor) snapshot() transparentSnapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	return transparentSnapshot{
		Up:      m.up,
		Down:    m.down,
		Total:   m.total,
		Active:  m.activ,
		Samples: append([]gateway.TrafficSample(nil), m.samples...),
	}
}

func (m *transparentMonitor) logsCopy() []gateway.LogEntry {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]gateway.LogEntry(nil), m.logs...)
}

func (m *transparentMonitor) clearLogs() {
	m.mu.Lock()
	m.logs = nil
	m.mu.Unlock()
}

func connectionTarget(conn core.Connection) string {
	host := strings.TrimSpace(conn.Metadata.Host)
	if host == "" {
		host = strings.TrimSpace(conn.Metadata.DestinationIP)
	}
	if host == "" {
		return ""
	}
	port := strings.TrimSpace(conn.Metadata.DestinationPort)
	if port == "" {
		return host
	}
	return net.JoinHostPort(host, port)
}

func isLoopbackIP(value string) bool {
	ip := net.ParseIP(strings.TrimSpace(value))
	return ip != nil && ip.IsLoopback()
}

func mergeTrafficSamples(left, right []gateway.TrafficSample) []gateway.TrafficSample {
	if len(left) == 0 && len(right) == 0 {
		return []gateway.TrafficSample{}
	}
	bySecond := make(map[int64]gateway.TrafficSample, len(left)+len(right))
	for _, sample := range append(append([]gateway.TrafficSample(nil), left...), right...) {
		key := sample.At.Unix()
		item := bySecond[key]
		item.At = sample.At
		item.Up += sample.Up
		item.Down += sample.Down
		item.Connections += sample.Connections
		bySecond[key] = item
	}
	out := make([]gateway.TrafficSample, 0, len(bySecond))
	for _, item := range bySecond {
		out = append(out, item)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].At.Before(out[j].At) })
	if len(out) > 180 {
		out = out[len(out)-180:]
	}
	return out
}

// GatewayStatus returns the transparent gateway state.
func (s *Service) GatewayStatus() netgate.Status {
	if s.netgate == nil {
		return netgate.Status{Enabled: false}
	}
	return s.netgate.Status()
}

// ApplyGateway retries installing the host forwarding rules. It is used by the
// console after the operator fixes a missing privilege/firewall dependency.
func (s *Service) ApplyGateway(ctx context.Context) error {
	if s.netgate == nil {
		return fmt.Errorf("网关模式未启用")
	}
	s.gatewayCfgMu.Lock()
	defer s.gatewayCfgMu.Unlock()
	if s.core == nil || !s.core.Status().Running {
		return fmt.Errorf("本地代理内核未运行，请先创建并启用输出订阅")
	}
	settings := s.GatewaySettings().GatewaySettings
	return s.netgate.Update(ctx, netgate.Options{
		Enabled:    settings.Enabled,
		Mode:       settings.Mode,
		IP:         settings.IP,
		Interface:  settings.Interface,
		TProxyPort: settings.TProxyPort,
		DNSPort:    settings.DNSPort,
		Firewall:   settings.Firewall,
		TUNDevice:  settings.TUNDevice,
		IPv6Block:  settings.IPv6Block,
		BlockQUIC:  settings.BlockQUICEnabled(),
	})
}

func (s *Service) stopGateway() {
	if s.netgate != nil {
		s.netgate.Stop()
	}
}
