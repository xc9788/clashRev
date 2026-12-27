package core

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3"

	"clashrev/internal/model"
)

const (
	quicHost           = "www.cloudflare.com"
	quicProbeTimeout   = 3 * time.Second
	quicRefresh        = 3 * time.Minute
	quicCandidateLimit = 3
)

// QUICStatus describes the most recent completed HTTP/3 check.
type QUICStatus struct {
	CheckedAt time.Time `json:"checked_at"`
	Primary   string    `json:"primary,omitempty"`
	Node      string    `json:"node,omitempty"`
	DelayMS   int64     `json:"delay_ms,omitempty"`
	Attempts  int       `json:"attempts"`
}

func internalQUICGroup(name string) bool {
	return name == model.QUICProbeGroup || name == model.QUICRouteGroup
}

// Only the managed gateway gets these selectors. A probe uses a separate
// loopback UDP tunnel so testing a candidate never moves client connections.
func (m *Manager) configureQUIC(cfg map[string]any) {
	rules, _ := cfg["rules"].([]any)
	n := len(rules)
	if n < 3 || rules[n-1] != "MATCH,"+model.MainGroupName {
		return
	}
	// Restrict the rewrite to the two generated rules immediately before MATCH.
	for i, port := range []string{"443", "8443"} {
		if rules[n-3+i] != "AND,((NETWORK,udp),(DST-PORT,"+port+")),"+model.UDPGroupName {
			return
		}
	}
	groups, _ := cfg["proxy-groups"].([]any)
	var members []any
	for _, raw := range groups {
		group, _ := raw.(map[string]any)
		if group["name"] == model.UDPGroupName && group["type"] != "select" {
			members, _ = group["proxies"].([]any)
		}
	}
	if len(members) == 0 {
		return
	}
	if m.quicAddr == "" {
		conn, err := net.ListenPacket("udp4", "127.0.0.1:0")
		if err != nil {
			m.log.Warn("无法分配 HTTP/3 探测端口", "error", err)
			return
		}
		m.quicAddr = conn.LocalAddr().String()
		_ = conn.Close()
	}
	cfg["proxy-groups"] = append(groups,
		map[string]any{"name": model.QUICProbeGroup, "type": "select", "hidden": true, "proxies": members},
		map[string]any{"name": model.QUICRouteGroup, "type": "select", "hidden": true,
			"proxies": append([]any{model.UDPGroupName}, members...)},
	)
	tunnels, _ := cfg["tunnels"].([]any)
	cfg["tunnels"] = append(tunnels, map[string]any{
		"network": []string{"udp"}, "address": m.quicAddr,
		"target": quicHost + ":443", "proxy": model.QUICProbeGroup,
	})
	for i := n - 3; i < n-1; i++ {
		rules[i] = strings.TrimSuffix(rules[i].(string), model.UDPGroupName) + model.QUICRouteGroup
	}
}

// Probe a fresh connection. Only the UDP destination changes, keeping TLS
// verification, SNI and the HTTP authority bound to the public origin.
func probeHTTP3(ctx context.Context, addr string) (time.Duration, error) {
	ctx, cancel := context.WithTimeout(ctx, quicProbeTimeout)
	defer cancel()
	tr := &http3.Transport{
		QUICConfig: &quic.Config{DisablePathMTUDiscovery: true},
		Dial: func(ctx context.Context, _ string, tlsCfg *tls.Config, cfg *quic.Config) (*quic.Conn, error) {
			return quic.DialAddr(ctx, addr, tlsCfg, cfg)
		},
	}
	defer tr.Close()
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, "https://"+quicHost+"/", nil)
	if err != nil {
		return 0, err
	}
	start := time.Now()
	resp, err := tr.RoundTrip(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.ProtoMajor != 3 || resp.StatusCode < 200 || resp.StatusCode >= 400 {
		return 0, fmt.Errorf("%s %s", resp.Proto, resp.Status)
	}
	return time.Since(start), nil
}

// A load balancer has no single current exit. Follow only groups with a
// concrete selection, stopping on missing targets, builtins or cycles.
func quicPrimary(index map[string]proxyEntry) string {
	name := model.MainGroupName
	for depth := 0; depth < len(index); depth++ {
		item, ok := index[name]
		if !ok || item.Type == "LoadBalance" || item.Type == "Relay" {
			return ""
		}
		if len(item.All) == 0 {
			if slices.Contains(index[model.UDPGroupName].All, name) {
				return name
			}
			return ""
		}
		name = item.Now
	}
	return ""
}

func quicCandidates(index map[string]proxyEntry, primary string, offset int) []string {
	udp := index[model.UDPGroupName]
	candidates := make([]string, 0, quicCandidateLimit)
	add := func(name string) {
		if name != "" && !slices.Contains(candidates, name) && slices.Contains(udp.All, name) {
			candidates = append(candidates, name)
		}
	}
	add(primary)
	add(udp.Now)
	add(index[model.QUICRouteGroup].Now)
	for i := 0; i < len(udp.All) && len(candidates) < quicCandidateLimit; i++ {
		add(udp.All[(offset+i)%len(udp.All)])
	}
	return candidates
}

func (m *Manager) QUICStatus() *QUICStatus {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if !m.status.Running || m.quicStatus == nil {
		return nil
	}
	status := *m.quicStatus
	return &status
}

// RefreshQUIC runs on a single background worker. Do not hold applyMu over a
// network probe. A reload or a changed primary makes the result obsolete.
func (m *Manager) RefreshQUIC(ctx context.Context) error {
	return m.refreshQUIC(ctx, probeHTTP3)
}

func (m *Manager) refreshQUIC(ctx context.Context, probe func(context.Context, string) (time.Duration, error)) error {
	if !m.applyMu.TryLock() {
		return nil
	}
	addr, signature := m.quicAddr, m.appliedSig
	m.applyMu.Unlock()
	if addr == "" || !m.isRunning() {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, quicProbeTimeout*quicCandidateLimit+4*time.Second)
	defer cancel()
	index, err := m.proxyIndex(ctx)
	if err != nil {
		return err
	}
	route, ok := index[model.QUICRouteGroup]
	if !ok || route.Type != "Selector" || index[model.QUICProbeGroup].Type != "Selector" {
		return nil
	}
	primary := quicPrimary(index)
	last := m.QUICStatus()
	if last != nil && last.Node != "" && primary == last.Primary && last.Node == route.Now && time.Since(last.CheckedAt) < quicRefresh {
		return nil
	}
	result := &QUICStatus{Primary: primary}
	offset := int(time.Now().Unix()/30) % max(1, len(index[model.UDPGroupName].All))
	for _, name := range quicCandidates(index, primary, offset) {
		if err := m.selectNode(ctx, model.QUICProbeGroup, name); err != nil {
			return err
		}
		result.Attempts++
		delay, err := probe(ctx, addr)
		if err == nil {
			result.Node = name
			result.DelayMS = max(1, delay.Milliseconds())
			break
		}
		m.log.Debug("节点 HTTP/3 探测失败", "node", name, "error", err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	current, err := m.proxyIndex(ctx)
	if err != nil || quicPrimary(current) != primary {
		return err
	}
	if !m.applyMu.TryLock() {
		return nil
	}
	defer m.applyMu.Unlock()
	if signature != m.appliedSig || !m.isRunning() {
		return nil
	}
	// A single test origin can be unreachable from an otherwise working
	// network. Return control to the original group on a failed round.
	target := result.Node
	if target == "" {
		target = model.UDPGroupName
	}
	if current[model.QUICRouteGroup].Now != target {
		selectCtx, stop := context.WithTimeout(ctx, time.Second)
		defer stop()
		if err := m.selectNode(selectCtx, model.QUICRouteGroup, target); err != nil {
			return err
		}
	}
	result.CheckedAt = time.Now()
	m.mu.Lock()
	m.quicStatus = result
	m.mu.Unlock()
	return nil
}
