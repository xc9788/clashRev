package builder

import (
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"clashrev/internal/model"
)

const simulationBigLatency int64 = 1 << 40

// Simulate resolves one domain/IP through the rules and proxy groups that would
// be generated for the profile. It is a deterministic, offline explanation of
// the configuration: it never resolves DNS, opens sockets or starts a proxy
// core. Rules that need client-side data (GeoIP, GeoSite, rule providers,
// process names) are reported as skipped instead of being guessed.
func Simulate(profile model.Profile, nodes []model.Node, query model.RuleQuery) (*model.RuleSimulation, error) {
	normalized, inputKind, err := normalizeRuleQuery(query)
	if err != nil {
		return nil, err
	}

	groupsSet, err := buildGroups(profile, nodes, nil)
	if err != nil {
		return nil, err
	}
	groups := make(map[string]outputGroup, len(groupsSet.output))
	for _, group := range groupsSet.output {
		groups[group.Name] = group
	}
	nodeMap := make(map[string]model.Node, len(nodes))
	for _, node := range nodes {
		nodeMap[node.Name] = node
	}

	rules := buildRules(profile, len(nodes) > 0, groupsSet.udpGroup)
	simulation := &model.RuleSimulation{
		Query:       normalized,
		InputKind:   inputKind,
		Path:        make([]model.SimulationStep, 0, 4),
		Rules:       make([]model.RuleEvaluation, 0, len(rules)),
		Warnings:    make([]string, 0, len(groupsSet.warnings)+2),
		GeneratedAt: time.Now().UTC(),
	}
	simulation.Warnings = append(simulation.Warnings, groupsSet.warnings...)

	for index, raw := range rules {
		evaluation := model.RuleEvaluation{Index: index + 1, Rule: raw}
		parsed, parsedOK := parseRuleLine(raw)
		if parsedOK {
			evaluation.Type = parsed.Type
			evaluation.Target = parsed.Target
		}
		if simulation.Matched != nil {
			evaluation.Status = "after_match"
			simulation.Rules = append(simulation.Rules, evaluation)
			continue
		}
		if !parsedOK {
			evaluation.Status = "skipped"
			evaluation.Reason = "规则格式无法解析"
			simulation.Skipped++
			simulation.Rules = append(simulation.Rules, evaluation)
			continue
		}
		matched, skipReason := matchRule(parsed, normalized, inputKind)
		if skipReason != "" {
			evaluation.Status = "skipped"
			evaluation.Reason = skipReason
			simulation.Skipped++
			simulation.Rules = append(simulation.Rules, evaluation)
			continue
		}
		if !matched {
			evaluation.Status = "passed"
			simulation.Rules = append(simulation.Rules, evaluation)
			continue
		}
		evaluation.Status = "matched"
		simulation.Matched = &model.RuleMatch{
			Index:   index + 1,
			Rule:    raw,
			Type:    parsed.Type,
			Payload: parsed.Payload,
			Target:  parsed.Target,
		}
		simulation.Rules = append(simulation.Rules, evaluation)
	}

	if simulation.Matched == nil {
		simulation.Result = model.SimulationResult{
			Kind:   "unknown",
			Name:   "未命中",
			Detail: "生成的规则中没有可判定的命中项",
		}
		simulation.Warnings = append(simulation.Warnings, "没有找到可判定的命中规则，请检查自定义规则或输入内容。")
		return simulation, nil
	}

	step := model.SimulationStep{
		Kind:   "rule",
		Name:   fmt.Sprintf("规则 #%d", simulation.Matched.Index),
		Type:   simulation.Matched.Type,
		Detail: simulation.Matched.Rule,
	}
	resolution := resolveTarget(simulation.Matched.Target, groups, nodeMap, map[string]bool{})
	simulation.Path = append(simulation.Path, step)
	simulation.Path = append(simulation.Path, resolution.steps...)
	simulation.Result = resolution.result
	simulation.Warnings = append(simulation.Warnings, resolution.warnings...)

	if simulation.Skipped > 0 {
		simulation.Warnings = append(simulation.Warnings, fmt.Sprintf(
			"有 %d 条规则依赖 DNS 解析、GeoIP、GeoSite、规则集或进程信息，规则实验室无法离线判定；真实客户端可能在这些规则处提前命中。",
			simulation.Skipped,
		))
	}
	if simulation.Result.Kind == "direct" && pathContains(simulation.Path, groupMain) && pathContains(simulation.Path, groupLocalNetwork) {
		simulation.Warnings = append(simulation.Warnings, "主选择组当前默认指向本地网络，因此这条规则默认直连；在客户端切换到自动选择或地区组后才会走代理。")
	}
	if simulation.Result.Kind == "unknown" {
		simulation.Warnings = append(simulation.Warnings, "规则目标无法解析为当前配置中的策略组或节点，请检查规则目标名称。")
	}
	return simulation, nil
}

type ruleParts struct {
	Type    string
	Payload string
	Target  string
	Options []string
}

// parseRuleLine splits a Clash rule while preserving commas inside logical
// rule parentheses. Logical rules themselves are marked unsupported by
// matchRule, but parsing them correctly keeps line numbers and targets useful.
func parseRuleLine(raw string) (ruleParts, bool) {
	fields := splitRuleFields(raw)
	if len(fields) < 2 {
		return ruleParts{}, false
	}
	typ := strings.ToUpper(strings.TrimSpace(fields[0]))
	if typ == "MATCH" {
		target := strings.TrimSpace(fields[1])
		if target == "" {
			return ruleParts{}, false
		}
		return ruleParts{Type: typ, Target: target}, true
	}
	if len(fields) < 3 {
		return ruleParts{}, false
	}
	parts := ruleParts{
		Type:    typ,
		Payload: strings.TrimSpace(fields[1]),
		Target:  strings.TrimSpace(fields[2]),
	}
	if parts.Target == "" {
		return ruleParts{}, false
	}
	for _, option := range fields[3:] {
		option = strings.TrimSpace(option)
		if option != "" {
			parts.Options = append(parts.Options, option)
		}
	}
	return parts, true
}

func splitRuleFields(raw string) []string {
	fields := make([]string, 0, 4)
	start := 0
	depth := 0
	for index, char := range raw {
		switch char {
		case '(':
			depth++
		case ')':
			if depth > 0 {
				depth--
			}
		case ',':
			if depth == 0 {
				fields = append(fields, strings.TrimSpace(raw[start:index]))
				start = index + 1
			}
		}
	}
	fields = append(fields, strings.TrimSpace(raw[start:]))
	return fields
}

func normalizeRuleQuery(query model.RuleQuery) (model.RuleQuery, string, error) {
	raw := strings.TrimSpace(query.Input)
	if raw == "" {
		return query, "", fmt.Errorf("请输入要模拟的域名、IP 或 URL")
	}
	host, urlPort, err := parseSimulationHost(raw)
	if err != nil {
		return query, "", err
	}
	if query.Port != 0 && (query.Port < 1 || query.Port > 65535) {
		return query, "", fmt.Errorf("端口必须在 1 到 65535 之间")
	}
	port := query.Port
	if port == 0 {
		port = 443
	}
	if urlPort > 0 {
		port = urlPort
	}
	if port < 1 || port > 65535 {
		return query, "", fmt.Errorf("端口必须在 1 到 65535 之间")
	}
	network := strings.ToLower(strings.TrimSpace(query.Network))
	if network == "" {
		network = "tcp"
	}
	if network != "tcp" && network != "udp" {
		return query, "", fmt.Errorf("网络类型必须是 tcp 或 udp")
	}
	host = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if host == "" {
		return query, "", fmt.Errorf("无法从输入中识别域名或 IP")
	}
	if strings.ContainsFunc(host, unicode.IsSpace) {
		return query, "", fmt.Errorf("域名或 IP 不能包含空格")
	}

	kind := "domain"
	if net.ParseIP(strings.Trim(host, "[]")) != nil {
		kind = "ip"
		host = strings.Trim(host, "[]")
	}
	return model.RuleQuery{
		Input:   raw,
		Host:    host,
		Port:    port,
		Network: network,
	}, kind, nil
}

func parseSimulationHost(raw string) (string, int, error) {
	if strings.Contains(raw, "://") {
		parsed, err := url.Parse(raw)
		if err != nil || parsed.Hostname() == "" {
			return "", 0, fmt.Errorf("无法解析这个 URL，请检查地址是否完整")
		}
		port := 0
		if rawPort := parsed.Port(); rawPort != "" {
			value, err := strconv.Atoi(rawPort)
			if err != nil {
				return "", 0, fmt.Errorf("URL 中的端口无效")
			}
			port = value
		}
		return parsed.Hostname(), port, nil
	}

	candidate := raw
	if index := strings.IndexAny(candidate, "/?#"); index >= 0 {
		candidate = candidate[:index]
	}
	candidate = strings.TrimSpace(candidate)
	if candidate == "" {
		return "", 0, fmt.Errorf("无法从输入中识别域名或 IP")
	}
	if ip := net.ParseIP(strings.Trim(candidate, "[]")); ip != nil {
		return ip.String(), 0, nil
	}
	if host, rawPort, err := net.SplitHostPort(candidate); err == nil {
		port, err := strconv.Atoi(rawPort)
		if err != nil || port < 1 || port > 65535 {
			return "", 0, fmt.Errorf("端口无效")
		}
		return host, port, nil
	}
	if strings.Count(candidate, ":") == 1 {
		parts := strings.SplitN(candidate, ":", 2)
		if port, err := strconv.Atoi(parts[1]); err == nil {
			if port < 1 || port > 65535 {
				return "", 0, fmt.Errorf("端口无效")
			}
			return parts[0], port, nil
		}
		return "", 0, fmt.Errorf("端口无效")
	}
	if strings.Contains(candidate, ":") {
		return "", 0, fmt.Errorf("端口或 IPv6 地址无效")
	}
	return candidate, 0, nil
}

func matchRule(rule ruleParts, query model.RuleQuery, inputKind string) (bool, string) {
	switch rule.Type {
	case "MATCH":
		return true, ""
	case "DOMAIN", "DOMAIN-SUFFIX", "DOMAIN-KEYWORD", "DOMAIN-REGEX", "DOMAIN-WILDCARD":
		if inputKind != "domain" {
			return false, ""
		}
		return matchDomainRule(rule, query.Host)
	case "IP-CIDR", "IP-CIDR6":
		if inputKind != "ip" {
			if hasRuleOption(rule.Options, "no-resolve") {
				return false, ""
			}
			return false, "输入是域名，需要客户端先解析 IP 才能判断这条规则"
		}
		_, network, err := net.ParseCIDR(strings.TrimSpace(rule.Payload))
		if err != nil {
			return false, "CIDR 无法解析"
		}
		ip := net.ParseIP(query.Host)
		if ip == nil {
			return false, "输入不是有效 IP"
		}
		return network.Contains(ip), ""
	case "DST-PORT":
		if strings.TrimSpace(rule.Payload) == "" {
			return false, "端口规则为空"
		}
		return matchPortSpec(rule.Payload, query.Port), ""
	case "NETWORK":
		value := strings.ToLower(strings.TrimSpace(rule.Payload))
		if value != "tcp" && value != "udp" {
			return false, "网络类型无法识别"
		}
		return value == query.Network, ""
	case "GEOIP":
		return false, "依赖 GeoIP 数据库，无法离线判定"
	case "GEOSITE":
		return false, "依赖 GeoSite 数据库，无法离线判定"
	case "RULE-SET", "DOMAIN-SET":
		return false, "依赖外部规则集，无法离线判定"
	case "PROCESS-NAME", "PROCESS-PATH":
		return false, "依赖客户端进程信息，无法离线判定"
	case "SRC-IP-CIDR", "SRC-IP-CIDR6", "SRC-PORT":
		return false, "依赖连接源地址或端口，无法离线判定"
	case "IP-ASN":
		return false, "依赖 ASN 数据库，无法离线判定"
	case "AND", "OR", "NOT", "SUB-RULE":
		return false, "逻辑组合规则暂不支持离线模拟"
	default:
		return false, "规则实验室暂不支持此规则类型"
	}
}

func matchDomainRule(rule ruleParts, host string) (bool, string) {
	payload := strings.ToLower(strings.TrimSpace(rule.Payload))
	switch rule.Type {
	case "DOMAIN":
		return host == strings.TrimSuffix(payload, "."), ""
	case "DOMAIN-SUFFIX":
		suffix := strings.Trim(payload, ".")
		if suffix == "" {
			return false, "域名后缀为空"
		}
		return host == suffix || strings.HasSuffix(host, "."+suffix), ""
	case "DOMAIN-KEYWORD":
		if payload == "" {
			return false, "域名关键字为空"
		}
		return strings.Contains(host, payload), ""
	case "DOMAIN-REGEX":
		expression, err := regexp.Compile(payload)
		if err != nil {
			return false, "域名正则无效"
		}
		return expression.MatchString(host), ""
	case "DOMAIN-WILDCARD":
		expression, err := wildcardRegexp(payload)
		if err != nil {
			return false, "域名通配符无效"
		}
		return expression.MatchString(host), ""
	}
	return false, ""
}

func wildcardRegexp(pattern string) (*regexp.Regexp, error) {
	if pattern == "" {
		return nil, fmt.Errorf("empty pattern")
	}
	var builder strings.Builder
	builder.WriteString("(?i)^")
	for _, char := range pattern {
		switch char {
		case '*':
			builder.WriteString(".*")
		case '?':
			builder.WriteString(".")
		default:
			builder.WriteString(regexp.QuoteMeta(string(char)))
		}
	}
	builder.WriteString("$")
	return regexp.Compile(builder.String())
}

func hasRuleOption(options []string, expected string) bool {
	for _, option := range options {
		if strings.EqualFold(strings.TrimSpace(option), expected) {
			return true
		}
	}
	return false
}

func matchPortSpec(spec string, port int) bool {
	parts := strings.FieldsFunc(spec, func(char rune) bool {
		return char == '/' || char == '|'
	})
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if strings.Contains(part, "-") {
			bounds := strings.SplitN(part, "-", 2)
			start, startErr := strconv.Atoi(strings.TrimSpace(bounds[0]))
			end, endErr := strconv.Atoi(strings.TrimSpace(bounds[1]))
			if startErr == nil && endErr == nil && port >= start && port <= end {
				return true
			}
			continue
		}
		if value, err := strconv.Atoi(part); err == nil && value == port {
			return true
		}
	}
	return false
}

type targetResolution struct {
	steps    []model.SimulationStep
	result   model.SimulationResult
	warnings []string
	alive    bool
	score    int64
}

func resolveTarget(name string, groups map[string]outputGroup, nodes map[string]model.Node, trail map[string]bool) targetResolution {
	switch strings.ToUpper(name) {
	case "DIRECT":
		return targetResolution{
			steps:  []model.SimulationStep{{Kind: "outbound", Name: "DIRECT", Detail: "直连，不经过代理"}},
			result: model.SimulationResult{Kind: "direct", Name: "DIRECT", Detail: "直连，不经过代理"},
			alive:  true,
			score:  0,
		}
	case "REJECT", "REJECT-DROP":
		return targetResolution{
			steps:  []model.SimulationStep{{Kind: "outbound", Name: strings.ToUpper(name), Detail: "拒绝连接"}},
			result: model.SimulationResult{Kind: "reject", Name: strings.ToUpper(name), Detail: "拒绝连接"},
		}
	case "PASS":
		return targetResolution{
			steps:  []model.SimulationStep{{Kind: "outbound", Name: "PASS", Detail: "交给后续规则或内核处理"}},
			result: model.SimulationResult{Kind: "unknown", Name: "PASS", Detail: "PASS 不是最终出口，实际由客户端继续处理"},
		}
	}

	if node, ok := nodes[name]; ok {
		status := simulationNodeStatus(node)
		detail := simulationNodeDetail(node)
		step := model.SimulationStep{
			Kind:      "node",
			Name:      node.Name,
			Type:      proxyType(node),
			Detail:    detail,
			Status:    status,
			LatencyMS: node.Health.LatencyMS,
		}
		result := model.SimulationResult{
			Kind:      "node",
			Name:      node.Name,
			Type:      proxyType(node),
			Detail:    detail,
			Status:    status,
			LatencyMS: node.Health.LatencyMS,
		}
		return targetResolution{steps: []model.SimulationStep{step}, result: result, alive: node.Health.Alive, score: simulationNodeScore(node)}
	}

	group, ok := groups[name]
	if !ok {
		return targetResolution{
			result:   model.SimulationResult{Kind: "unknown", Name: name, Detail: "规则目标不在当前配置中"},
			warnings: []string{fmt.Sprintf("规则目标「%s」不在当前生成的策略组或节点中。", name)},
		}
	}
	if trail[name] {
		return targetResolution{
			result:   model.SimulationResult{Kind: "unknown", Name: name, Detail: "策略组存在循环引用"},
			warnings: []string{fmt.Sprintf("策略组「%s」存在循环引用，无法继续解析。", name)},
		}
	}
	trail[name] = true
	defer delete(trail, name)

	groupStep := model.SimulationStep{
		Kind:   "group",
		Name:   name,
		Type:   group.Type,
		Detail: fmt.Sprintf("%d 个成员", len(group.Proxies)),
	}

	if len(group.Proxies) == 0 {
		return targetResolution{
			steps:    []model.SimulationStep{groupStep},
			result:   model.SimulationResult{Kind: "group", Name: name, Type: group.Type, Detail: "策略组为空"},
			warnings: []string{fmt.Sprintf("策略组「%s」没有成员。", name)},
		}
	}

	switch group.Type {
	case "load-balance":
		groupStep.Detail = fmt.Sprintf("按连接分散到 %d 个成员，没有单一出口", len(group.Proxies))
		alive := false
		bestScore := simulationBigLatency
		for _, member := range group.Proxies {
			score, memberAlive := qualityOf(member, groups, nodes, map[string]bool{})
			if memberAlive {
				alive = true
			}
			if score < bestScore {
				bestScore = score
			}
		}
		return targetResolution{
			steps: []model.SimulationStep{groupStep},
			result: model.SimulationResult{
				Kind:    "group",
				Name:    name,
				Type:    group.Type,
				Detail:  "负载均衡组：客户端按连接分散到多个成员，没有单一最终节点",
				Members: append([]string(nil), group.Proxies...),
			},
			alive: alive,
			score: bestScore,
		}
	case "url-test":
		bestMember := group.Proxies[0]
		bestScore := simulationBigLatency
		bestAlive := false
		found := false
		for _, member := range group.Proxies {
			score, alive := qualityOf(member, groups, nodes, map[string]bool{})
			if !found || (alive && !bestAlive) || (alive == bestAlive && score < bestScore) {
				bestMember = member
				bestScore = score
				bestAlive = alive
				found = true
			}
		}
		groupStep.Detail = fmt.Sprintf("自动测速，按当前延迟预估选择「%s」", bestMember)
		resolution := resolveTarget(bestMember, groups, nodes, trail)
		return resolution.prepend(groupStep)
	case "fallback":
		chosen := group.Proxies[0]
		for _, member := range group.Proxies {
			if _, alive := qualityOf(member, groups, nodes, map[string]bool{}); alive {
				chosen = member
				break
			}
		}
		groupStep.Detail = fmt.Sprintf("故障转移，选择第一个可用成员「%s」", chosen)
		resolution := resolveTarget(chosen, groups, nodes, trail)
		return resolution.prepend(groupStep)
	case "select", "":
		chosen := group.Proxies[0]
		groupStep.Detail = fmt.Sprintf("手动选择组，默认使用第一项「%s」；客户端切换后结果会变化", chosen)
		resolution := resolveTarget(chosen, groups, nodes, trail)
		return resolution.prepend(groupStep)
	default:
		chosen := group.Proxies[0]
		groupStep.Detail = fmt.Sprintf("未知组类型 %s，按第一项「%s」解析", group.Type, chosen)
		resolution := resolveTarget(chosen, groups, nodes, trail)
		return resolution.prepend(groupStep)
	}
}

func (resolution targetResolution) prepend(step model.SimulationStep) targetResolution {
	steps := make([]model.SimulationStep, 0, len(resolution.steps)+1)
	steps = append(steps, step)
	steps = append(steps, resolution.steps...)
	resolution.steps = steps
	return resolution
}

// qualityOf estimates a member's latency and liveness for url-test/fallback
// selection. It only reads cached health data; no probe is started here.
func qualityOf(name string, groups map[string]outputGroup, nodes map[string]model.Node, trail map[string]bool) (int64, bool) {
	switch strings.ToUpper(name) {
	case "DIRECT":
		return 0, true
	case "REJECT", "REJECT-DROP", "PASS":
		return simulationBigLatency, false
	}
	if node, ok := nodes[name]; ok {
		return simulationNodeScore(node), node.Health.Alive
	}
	group, ok := groups[name]
	if !ok || trail[name] || len(group.Proxies) == 0 {
		return simulationBigLatency, false
	}
	trail[name] = true
	defer delete(trail, name)

	switch group.Type {
	case "select", "":
		return qualityOf(group.Proxies[0], groups, nodes, trail)
	case "fallback":
		for _, member := range group.Proxies {
			score, alive := qualityOf(member, groups, nodes, trail)
			if alive {
				return score, true
			}
		}
		return qualityOf(group.Proxies[0], groups, nodes, trail)
	case "url-test", "load-balance":
		bestScore := simulationBigLatency
		bestAlive := false
		for _, member := range group.Proxies {
			score, alive := qualityOf(member, groups, nodes, trail)
			if alive && !bestAlive {
				bestScore = score
				bestAlive = true
				continue
			}
			if alive == bestAlive && score < bestScore {
				bestScore = score
			}
		}
		return bestScore, bestAlive
	default:
		return qualityOf(group.Proxies[0], groups, nodes, trail)
	}
}

func simulationNodeScore(node model.Node) int64 {
	if !node.Health.Alive {
		return simulationBigLatency
	}
	if node.Health.LatencyMS > 0 {
		return node.Health.LatencyMS
	}
	return 1
}

func simulationNodeStatus(node model.Node) string {
	switch {
	case node.Health.Alive:
		return "alive"
	case node.Health.Unverified:
		return "unverified"
	case node.Health.Checked():
		return "dead"
	default:
		return "pending"
	}
}

func simulationNodeDetail(node model.Node) string {
	parts := make([]string, 0, 3)
	if typ := proxyType(node); typ != "" {
		parts = append(parts, typ)
	}
	if node.Country.Name != "" {
		parts = append(parts, node.Country.Flag+" "+node.Country.Name)
	}
	switch {
	case node.Health.Alive && node.Health.LatencyMS > 0:
		parts = append(parts, fmt.Sprintf("%dms", node.Health.LatencyMS))
	case node.Health.Alive:
		parts = append(parts, "存活")
	case node.Health.Unverified:
		parts = append(parts, "UDP 未验证")
	case node.Health.Checked():
		parts = append(parts, "不可用")
	default:
		parts = append(parts, "待检测")
	}
	return strings.Join(parts, " · ")
}

func proxyType(node model.Node) string {
	typ, _ := node.Proxy["type"].(string)
	return typ
}

func pathContains(path []model.SimulationStep, name string) bool {
	for _, step := range path {
		if step.Name == name {
			return true
		}
	}
	return false
}
