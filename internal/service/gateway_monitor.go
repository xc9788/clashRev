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

	lastUp     int64
	lastDown   int64
	lastSample time.Time
	samples    []gateway.TrafficSample
}

type transparentConn struct {
	start    time.Time
	sourceIP string
	target   string
	up       int64
	down     int64
}

func newTransparentMonitor() transparentMonitor {
	return transparentMonitor{seen: map[string]*transparentConn{}}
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
	if s.core == nil || s.netgate == nil {
		return
	}
	status := s.netgate.Status()
	if !status.Enabled || !status.Running {
		return
	}
	coreStatus := s.core.Status()
	if !coreStatus.Running {
		// A dead kernel must not leave TPROXY rules pointing at a closed port.
		if coreStatus.State == "error" {
			s.stopGateway()
		}
		return
	}
	conns, err := s.core.Connections(ctx)
	if err != nil {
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
			existing = &transparentConn{
				start:    conn.Start,
				sourceIP: source,
				target:   target,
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
	})
}

func (s *Service) stopGateway() {
	if s.netgate != nil {
		s.netgate.Stop()
	}
}
