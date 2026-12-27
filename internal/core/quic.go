package core

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"time"

	"clashrev/internal/model"
)

const (
	quicProbeTimeout   = 3 * time.Second
	quicRefresh        = 3 * time.Minute
	quicCandidateLimit = 3
)

// QUICStatus describes the most recent completed HTTP/3 check.
type QUICStatus struct {
	CheckedAt time.Time        `json:"checked_at"`
	Primary   string           `json:"primary,omitempty"`
	Node      string           `json:"node,omitempty"`
	DelayMS   int64            `json:"delay_ms,omitempty"`
	Attempts  int              `json:"attempts"`
	Shared    bool             `json:"shared"`
	Sites     []QUICSiteStatus `json:"sites,omitempty"`
	selection mainSelection
}

func internalQUICGroup(name string) bool {
	return name == model.QUICProbeGroup || name == model.QUICRouteGroup
}

// Only the managed gateway gets these selectors. Probes use dedicated
// loopback tunnels so testing candidates never moves client connections.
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
	plan := &quicPlan{}
	if m.quicPlan != nil {
		plan.addresses = m.quicPlan.addresses
	}
	tunnels, _ := cfg["tunnels"].([]any)
	for i, site := range quicSites {
		if plan.addresses[i] == "" {
			addr, err := freeTunnelAddress(plan.addresses[:i])
			if err != nil {
				m.log.Warn("无法分配站点探测端口", "error", err)
				return
			}
			plan.addresses[i] = addr
		}
		tunnels = append(tunnels, map[string]any{
			"network": []string{"tcp", "udp"}, "address": plan.addresses[i],
			"target": site.host + ":443", "proxy": model.QUICProbeGroup,
		})
	}
	cfg["tunnels"] = tunnels
	cfg["proxy-groups"] = append(groups,
		map[string]any{"name": model.QUICProbeGroup, "type": "select", "hidden": true, "proxies": members},
		map[string]any{"name": model.QUICRouteGroup, "type": "select", "hidden": true,
			"proxies": append([]any{model.UDPGroupName}, members...)},
	)
	// The first rule in each pair expresses the normal policy. Disabling
	// just that rule lets the next one apply, without reloading the profile.
	next := slices.Clone(rules[:n-3])
	plan.tcpRule = len(next)
	const tcp = "AND,((NETWORK,tcp),(IN-TYPE,TUN/TPROXY)),"
	next = append(next, tcp+model.MainGroupName, tcp+model.QUICRouteGroup)
	for i, site := range quicSites {
		condition := "(DOMAIN-SUFFIX," + strings.Join(site.domains, "),(DOMAIN-SUFFIX,") + ")"
		if len(site.domains) > 1 {
			condition = "(OR,(" + condition + "))"
		}
		match := "AND,((NETWORK,udp),(DST-PORT,443),(IN-TYPE,TUN/TPROXY)," + condition + "),"
		plan.siteRules[i] = len(next)
		next = append(next, match+model.QUICRouteGroup, match+"REJECT")
	}
	for _, rule := range rules[n-3 : n-1] {
		next = append(next, strings.TrimSuffix(rule.(string), model.UDPGroupName)+model.QUICRouteGroup)
	}
	cfg["rules"] = append(next, rules[n-1])
	m.quicPlan = plan
}

// Only a final automatic group with concrete members can provide alternative
// exits. Never jump to a different region, a different source or a manual pin.
type mainSelection struct {
	group string
	node  string
}

func mainExit(index map[string]proxyEntry) mainSelection {
	name := model.MainGroupName
	var group string
	for depth := 0; depth < len(index); depth++ {
		item, ok := index[name]
		if !ok || item.Type == "LoadBalance" || item.Type == "Relay" {
			return mainSelection{}
		}
		if len(item.All) == 0 {
			if name == "DIRECT" || strings.HasPrefix(name, "REJECT") || name == "PASS" {
				group = ""
			}
			return mainSelection{group: group, node: name}
		}
		group = ""
		if (item.Type == "Fallback" || item.Type == "URLTest") && item.Fixed == "" {
			group = name
		}
		name = item.Now
	}
	return mainSelection{}
}

func quicCandidates(index map[string]proxyEntry, main mainSelection, offset int) []string {
	udp := index[model.UDPGroupName]
	candidates := make([]string, 0, quicCandidateLimit)
	allowed := make(map[string]bool, len(udp.All))
	for _, name := range udp.All {
		allowed[name] = true
	}
	add := func(name string) {
		if allowed[name] && !slices.Contains(candidates, name) && len(candidates) < quicCandidateLimit {
			candidates = append(candidates, name)
		}
	}
	add(main.node)
	if main.group != "" {
		var alternatives []string
		for _, name := range index[main.group].All {
			if alive := index[name].Alive; name != main.node && allowed[name] && (alive == nil || *alive) {
				alternatives = append(alternatives, name)
			}
		}
		if len(alternatives) > 0 {
			// Retest a working shared exit before rotating through the rest.
			if active := index[model.QUICRouteGroup].Now; slices.Contains(alternatives, active) {
				add(active)
			}
			for i := 0; i < len(alternatives) && len(candidates) < quicCandidateLimit-1; i++ {
				add(alternatives[(offset+i)%len(alternatives)])
			}
		}
	}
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
	status.Sites = slices.Clone(status.Sites)
	return &status
}

// RefreshQUIC runs on a single background worker. Never hold applyMu while
// reaching public servers. A reload or a changed selection invalidates a run.
func (m *Manager) RefreshQUIC(ctx context.Context) error {
	return m.refreshQUIC(ctx, probeSite)
}

func (m *Manager) refreshQUIC(ctx context.Context, probe siteProbe) error {
	if !m.applyMu.TryLock() {
		return nil
	}
	plan, generation, blocked := m.quicPlan, m.quicGeneration, m.quicBlocked
	m.applyMu.Unlock()
	if plan == nil || blocked || !m.isRunning() {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, quicProbeTimeout*4*quicCandidateLimit+4*time.Second)
	defer cancel()
	index, err := m.proxyIndex(ctx)
	if err != nil {
		return err
	}
	route := index[model.QUICRouteGroup]
	if route.Type != "Selector" || index[model.QUICProbeGroup].Type != "Selector" {
		return nil
	}
	main := mainExit(index)
	last := m.QUICStatus()
	alive := index[route.Now].Alive
	if last != nil && last.Node != "" {
		valid := last.selection == main && last.Node == route.Now && (alive == nil || *alive)
		if valid && time.Since(last.CheckedAt) < quicRefresh {
			return nil
		}
		if !valid {
			m.applyMu.Lock()
			if generation != m.quicGeneration {
				m.applyMu.Unlock()
				return nil
			}
			err = m.resetQUIC(ctx)
			generation = m.quicGeneration
			m.applyMu.Unlock()
			if err != nil {
				return err
			}
			last = nil
		}
	}
	result := &QUICStatus{Primary: main.node, selection: main}
	offset := 0
	if last != nil && !last.Shared {
		offset = int(time.Now().Unix() / 30)
	}
	for _, name := range quicCandidates(index, main, offset) {
		if err := m.selectNode(ctx, model.QUICProbeGroup, name); err != nil {
			return err
		}
		result.Attempts++
		sample := probe(ctx, quicSites[0].host, plan.addresses[0])
		if sample.h3 == 0 {
			continue
		}
		if result.Node == "" {
			result.Node = name
			result.DelayMS = max(1, sample.h3.Milliseconds())
		}
		inGroup := main.group != "" && slices.Contains(index[main.group].All, name)
		if sample.tcp == 0 || (main.node != name && !inGroup) {
			continue
		}
		var previous []QUICSiteStatus
		if last != nil && last.Node == name {
			previous = last.Sites
		}
		sites := plan.measureSites(ctx, probe, sample, previous)
		if sites[0].TCPHits < 2 || sites[0].HTTP3Hits < 2 {
			continue
		}
		result.Node = name
		result.DelayMS = sites[0].HTTP3MS
		result.Sites = sites
		result.Shared = true
		break
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	current, err := m.proxyIndex(ctx)
	if err != nil || mainExit(current) != main {
		return err
	}
	if !m.applyMu.TryLock() {
		return nil
	}
	defer m.applyMu.Unlock()
	if generation != m.quicGeneration || !m.isRunning() {
		return nil
	}
	return m.applyQUIC(ctx, current[model.QUICRouteGroup].Now, result)
}

// The manager owns the generated rules and holds applyMu while updating them.
// Always release the TCP override before changing the shared selector.
func (m *Manager) patchQUIC(ctx context.Context, result *QUICStatus) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	plan := m.quicPlan
	disabled := map[int]bool{plan.tcpRule: result.Shared && result.Primary != result.Node}
	for i, rule := range plan.siteRules {
		disabled[rule] = i < len(result.Sites) && result.Sites[i].Fallback
	}
	body, err := json.Marshal(disabled)
	if err != nil {
		return err
	}
	_, err = m.controllerJSON(ctx, http.MethodPatch, "/rules/disable", body)
	return err
}

func (m *Manager) resetQUIC(ctx context.Context) error {
	m.quicGeneration++
	if m.quicPlan != nil && m.isRunning() && m.QUICStatus() != nil {
		if err := m.patchQUIC(ctx, &QUICStatus{}); err != nil {
			return err
		}
	}
	m.mu.Lock()
	m.quicStatus = nil
	m.mu.Unlock()
	return nil
}

func (m *Manager) SetQUICBlocked(ctx context.Context, blocked bool) error {
	m.applyMu.Lock()
	defer m.applyMu.Unlock()
	if err := m.resetQUIC(ctx); err != nil {
		return err
	}
	m.quicBlocked = blocked
	return nil
}

func (m *Manager) applyQUIC(ctx context.Context, current string, result *QUICStatus) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	target := result.Node
	if target == "" {
		target = model.UDPGroupName
	}
	if current != target {
		if err := m.resetQUIC(ctx); err != nil {
			return err
		}
		if err := m.selectNode(ctx, model.QUICRouteGroup, target); err != nil {
			return err
		}
	}
	if err := m.patchQUIC(ctx, result); err != nil {
		return err
	}
	result.CheckedAt = time.Now()
	m.mu.Lock()
	m.quicStatus = result
	m.mu.Unlock()
	return nil
}
