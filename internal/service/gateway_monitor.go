package service

import (
	"context"
	"fmt"
	"net"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"clashrev/internal/core"
	"clashrev/internal/gateway"
	"clashrev/internal/model"
	"clashrev/internal/netgate"
)

// transparentMonitor turns mihomo's live /connections list into the same
// log/traffic records the explicit 18787 gateway already produces. A row is
// inserted on first sight with status "active", refreshed on every poll, and
// marked "ok" once mihomo no longer reports it. It only observes; it never sits
// in the forwarding path.
type transparentMonitor struct {
	mu       sync.Mutex
	seen     map[string]*transparentConn
	logs     []*gateway.LogEntry
	logIndex map[int64]int
	nextSlot int
	next     int64
	up       int64
	down     int64
	total    int64
	activ    int64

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
	group    string
	chain    string
	up       int64
	down     int64
	entry    *gateway.LogEntry
}

// routeInfo is the kernel's actual egress path for one destination host.
type routeInfo struct {
	protocol string
	node     string
	group    string
	chain    string
	seen     time.Time
}

// routeTTL bounds how long a chain snapshot is reused after the kernel stops
// reporting the connection. Short explicit connections can finish between
// polls; a slightly stale chain is still far more useful than a blank cell.
const routeTTL = 30 * time.Second

func newTransparentMonitor() transparentMonitor {
	return transparentMonitor{
		seen:     map[string]*transparentConn{},
		logIndex: map[int64]int{},
		routes:   map[string]routeInfo{},
	}
}

func (s *Service) quicLoop(ctx context.Context) {
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			status := s.netgate.Status()
			if status.Running && !status.BlockQUIC {
				if err := s.core.RefreshQUIC(ctx); err != nil && ctx.Err() == nil {
					s.log.Debug("网关 HTTP/3 探测未完成", "error", err)
				}
			}
			timer.Reset(30 * time.Second)
		}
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
	// Write the resolved path back into the explicit-proxy log ring before the
	// route cache expires, so a page reload still has the node to display.
	s.annotateGatewayRoutes()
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

	monitor := &s.transparent
	monitor.mu.Lock()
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
		existing, ok := monitor.seen[conn.ID]
		if !ok {
			start := conn.Start
			if start.IsZero() {
				start = now
			}
			node, group, chain := chainSummary(conn.Chains)
			protocol := gateway.ClassifyProtocol(conn.Metadata.Network, conn.Metadata.DestinationPort)
			ident := s.clientIdentity(source)
			entry := &gateway.LogEntry{
				ID:          monitor.next + 1,
				At:          start,
				Source:      "网关",
				User:        "网关",
				Client:      source,
				ClientMAC:   ident.MAC,
				ClientName:  ident.Name,
				ClientScope: deviceScope(ident),
				Target:      target,
				Protocol:    protocol,
				Node:        node,
				Group:       group,
				Chain:       chain,
				Status:      "active",
				DurationMS:  liveDuration(start, now),
				Up:          up,
				Down:        down,
			}
			monitor.next++
			existing = &transparentConn{
				start:    start,
				sourceIP: source,
				target:   target,
				protocol: protocol,
				node:     node,
				group:    group,
				chain:    chain,
				up:       up,
				down:     down,
				entry:    entry,
			}
			monitor.storeLogLocked(entry)
			monitor.up += up
			monitor.down += down
			monitor.total++
			monitor.seen[conn.ID] = existing
		} else {
			if up > existing.up {
				monitor.up += up - existing.up
				existing.up = up
			}
			if down > existing.down {
				monitor.down += down - existing.down
				existing.down = down
			}
			existing.target = target
			if node, group, chain := chainSummary(conn.Chains); node != "" {
				if existing.node == "" || len(chain) > len(existing.chain) {
					existing.node = node
					existing.group = group
					existing.chain = chain
				}
			}
			if existing.protocol == "" {
				existing.protocol = gateway.ClassifyProtocol(conn.Metadata.Network, conn.Metadata.DestinationPort)
			}
			monitor.refreshLogLocked(existing, now)
		}
		current[conn.ID] = existing
	}
	for id, item := range monitor.seen {
		if _, ok := current[id]; ok {
			continue
		}
		entry := item.entry
		if entry == nil {
			// Defensive: rows created by older code paths still get a final
			// record instead of being dropped.
			ident := s.clientIdentity(item.sourceIP)
			monitor.next++
			entry = &gateway.LogEntry{
				ID:          monitor.next,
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
				Group:       item.group,
				Chain:       item.chain,
			}
			item.entry = entry
		}
		entry.Target = item.target
		entry.Protocol = item.protocol
		entry.Node = item.node
		entry.Group = item.group
		entry.Chain = item.chain
		entry.Up = item.up
		entry.Down = item.down
		entry.Status = "ok"
		entry.DurationMS = liveDuration(item.start, now)
		monitor.updateLogLocked(entry)
		closed = append(closed, *entry)
		delete(monitor.seen, id)
	}
	monitor.activ = int64(len(current))
	monitor.sampleLocked(now)
	monitor.mu.Unlock()

	// The traffic store only enqueues, but keep it outside the monitor lock so
	// a slow SQLite writer can never delay the next poll. Active rows are only
	// persisted here, when the connection is known to be finished.
	for _, entry := range closed {
		s.recordTraffic(entry)
	}
}

// refreshLogLocked updates the live row of an observed connection. The caller
// holds transparentMonitor.mu.
func (m *transparentMonitor) refreshLogLocked(item *transparentConn, now time.Time) {
	if item == nil || item.entry == nil {
		return
	}
	entry := item.entry
	entry.Target = item.target
	entry.Protocol = item.protocol
	entry.Node = item.node
	entry.Group = item.group
	entry.Chain = item.chain
	entry.Up = item.up
	entry.Down = item.down
	entry.DurationMS = liveDuration(item.start, now)
	m.updateLogLocked(entry)
}

func liveDuration(start, now time.Time) int64 {
	value := now.Sub(start).Milliseconds()
	if value < 0 {
		return 0
	}
	return value
}

// storeLogLocked appends one live row to the transparent monitor's bounded
// ring. The caller holds transparentMonitor.mu.
func (m *transparentMonitor) storeLogLocked(entry *gateway.LogEntry) {
	if m.logIndex == nil {
		m.logIndex = map[int64]int{}
	}
	if len(m.logs) < 1000 {
		m.logIndex[entry.ID] = len(m.logs)
		m.logs = append(m.logs, entry)
		return
	}
	old := m.logs[m.nextSlot]
	if old != nil {
		delete(m.logIndex, old.ID)
	}
	m.logs[m.nextSlot] = entry
	m.logIndex[entry.ID] = m.nextSlot
	m.nextSlot = (m.nextSlot + 1) % 1000
}

// updateLogLocked replaces a row in place when it is still present, otherwise
// re-inserts it (an active row can be evicted while the connection continues).
func (m *transparentMonitor) updateLogLocked(entry *gateway.LogEntry) {
	if entry == nil {
		return
	}
	if index, ok := m.logIndex[entry.ID]; ok && index >= 0 && index < len(m.logs) {
		if current := m.logs[index]; current != nil && current.ID == entry.ID {
			m.logs[index] = entry
			return
		}
	}
	m.storeLogLocked(entry)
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
		if !isLoopbackIP(conn.Metadata.SourceIP) || slices.Contains(conn.Chains, model.QUICProbeGroup) {
			continue
		}
		key := routeHost(conn.Metadata.Host, conn.Metadata.DestinationIP)
		if key == "" {
			continue
		}
		node, group, chain := chainSummary(conn.Chains)
		m.routes[key] = routeInfo{
			protocol: gateway.ClassifyProtocol(conn.Metadata.Network, conn.Metadata.DestinationPort),
			node:     node,
			group:    group,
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

// annotateGatewayRoutes copies the freshly observed kernel chain into the
// explicit-proxy log ring. The route cache expires after a few seconds, so
// persisting the answer here is what keeps the node visible after the console
// is reloaded. It is called once per kernel poll and only touches rows that do
// not have a node yet.
func (s *Service) annotateGatewayRoutes() {
	s.gatewayMu.RLock()
	server := s.gateway
	s.gatewayMu.RUnlock()
	if server == nil {
		return
	}
	for _, entry := range server.Logs(gateway.LogFilter{Limit: 1000}) {
		if entry.Node != "" {
			continue
		}
		route, ok := s.transparent.lookupRoute(entry.Target)
		if !ok {
			continue
		}
		server.AnnotateLog(entry.ID, route.node, route.group, route.chain, route.protocol)
	}
}

// chainSummary turns mihomo's chains array into the actual outbound node, the
// outermost policy group that selected it, and a readable path. mihomo builds
// the array from the inside out: the first element is the real outbound
// adapter and every wrapping selector/URLTest group appends itself, so the
// last element is the group the rule matched. Returning the last element as
// the node would label every grouped connection with the group name.
func chainSummary(chains []string) (node, group, chain string) {
	parts := make([]string, 0, len(chains))
	for _, item := range chains {
		item = strings.TrimSpace(item)
		if item != "" {
			parts = append(parts, item)
		}
	}
	if len(parts) == 0 {
		return "", "", ""
	}
	node = parts[0]
	if len(parts) > 1 {
		group = parts[len(parts)-1]
	}
	hops := make([]string, len(parts))
	for i, part := range parts {
		hops[len(parts)-1-i] = part
	}
	return node, group, strings.Join(hops, " → ")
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
	out := make([]gateway.LogEntry, 0, len(m.logs))
	for _, entry := range m.logs {
		if entry != nil {
			out = append(out, *entry)
		}
	}
	return out
}

func (m *transparentMonitor) clearLogs() {
	m.mu.Lock()
	m.logs = nil
	m.nextSlot = 0
	m.logIndex = map[int64]int{}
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
