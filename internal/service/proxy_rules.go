package service

import (
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"unicode"

	"gopkg.in/yaml.v3"

	"clashrev/internal/model"
)

// proxyRuleKind distinguishes how a match is rendered as a Clash rule.
type proxyRuleKind int

const (
	proxyRuleDomain proxyRuleKind = iota
	proxyRuleIPv4
	proxyRuleIPv6
	proxyRuleCIDR4
	proxyRuleCIDR6
)

// proxyRuleMatch is the parsed form of a user-supplied domain/IP[:port].
type proxyRuleMatch struct {
	host string
	port int
	kind proxyRuleKind
}

// normalizeProxyRuleList validates and canonicalizes user rules. Duplicate
// matches keep the first entry because mihomo stops at the first match anyway.
func normalizeProxyRuleList(rules []model.ProxyRule) ([]model.ProxyRule, error) {
	out := make([]model.ProxyRule, 0, len(rules))
	seen := make(map[string]struct{}, len(rules))
	for index, rule := range rules {
		match, err := parseProxyRuleMatch(rule.Match)
		if err != nil {
			return nil, fmt.Errorf("第 %d 条规则「%s」：%w", index+1, strings.TrimSpace(rule.Match), err)
		}
		target, err := normalizeProxyRuleTarget(rule.Target)
		if err != nil {
			return nil, fmt.Errorf("第 %d 条规则「%s」：%w", index+1, strings.TrimSpace(rule.Match), err)
		}
		canonical := match.canonical()
		if _, exists := seen[canonical]; exists {
			continue
		}
		seen[canonical] = struct{}{}
		out = append(out, model.ProxyRule{Match: canonical, Target: target})
	}
	return out, nil
}

// normalizeProxyRuleTarget trims the target and resolves the built-in aliases.
// An empty target means DIRECT, which keeps "rule without a proxy" harmless.
func normalizeProxyRuleTarget(raw string) (string, error) {
	target := strings.TrimSpace(raw)
	if target == "" {
		return model.ProxyTargetDirect, nil
	}
	if strings.ContainsAny(target, ",\r\n") {
		return "", errors.New("目标节点或分组名称不能包含逗号或换行")
	}
	switch strings.ToUpper(target) {
	case model.ProxyTargetDirect:
		return model.ProxyTargetDirect, nil
	case "REJECT":
		return "REJECT", nil
	case "REJECT-DROP":
		return "REJECT-DROP", nil
	case "PASS":
		return "PASS", nil
	}
	return target, nil
}

// parseProxyRuleMatch accepts:
//
//	example.com                 domain suffix, any port
//	example.com:443             domain suffix on one port
//	1.2.3.4 / 1.2.3.4:8080      single IPv4 address
//	2001:db8::1                 single IPv6 address
//	[2001:db8::1]:443           IPv6 address with a port
//	10.0.0.0/8                  IPv4 CIDR
//	2001:db8::/32               IPv6 CIDR
func parseProxyRuleMatch(raw string) (proxyRuleMatch, error) {
	value := strings.ToLower(strings.TrimSpace(raw))
	if value == "" {
		return proxyRuleMatch{}, errors.New("域名或 IP 不能为空")
	}
	if strings.ContainsAny(value, " \t\r\n,") {
		return proxyRuleMatch{}, errors.New("域名或 IP 不能包含空格或逗号")
	}
	if strings.Contains(value, "://") {
		return proxyRuleMatch{}, errors.New("只填写域名或 IP，不要带 http:// 等协议前缀")
	}
	if strings.ContainsAny(value, "?#") {
		return proxyRuleMatch{}, errors.New("只填写域名或 IP，不要带路径、查询参数或锚点")
	}
	host, port, err := splitProxyRuleHostPort(value)
	if err != nil {
		return proxyRuleMatch{}, err
	}
	return classifyProxyRuleHost(host, port)
}

func splitProxyRuleHostPort(value string) (string, int, error) {
	// Bracketed IPv6, optionally followed by :port. Brackets are also allowed
	// around an IPv6 CIDR so a port can be attached unambiguously.
	if strings.HasPrefix(value, "[") {
		end := strings.IndexByte(value, ']')
		if end < 0 {
			return "", 0, errors.New("IPv6 地址缺少右括号")
		}
		host := value[1:end]
		rest := value[end+1:]
		if rest == "" {
			return host, 0, nil
		}
		if !strings.HasPrefix(rest, ":") {
			return "", 0, errors.New("IPv6 地址后的端口格式无效")
		}
		port, err := parseProxyRulePort(rest[1:])
		if err != nil {
			return "", 0, err
		}
		return host, port, nil
	}
	// Bare IP or CIDR, including bare IPv6.
	if ip := net.ParseIP(value); ip != nil {
		return value, 0, nil
	}
	if _, _, err := net.ParseCIDR(value); err == nil {
		return value, 0, nil
	}
	// host:port. net.SplitHostPort requires brackets for IPv6, which is the
	// documented syntax and avoids guessing whether a trailing group is part
	// of the address or a port.
	if host, rawPort, err := net.SplitHostPort(value); err == nil {
		port, err := parseProxyRulePort(rawPort)
		if err != nil {
			return "", 0, err
		}
		return host, port, nil
	}
	if strings.Contains(value, ":") {
		return "", 0, errors.New("端口或 IPv6 地址格式无效；IPv6 带端口请写成 [地址]:端口")
	}
	return value, 0, nil
}

func parseProxyRulePort(raw string) (int, error) {
	port, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || port < 1 || port > 65535 {
		return 0, errors.New("端口必须是 1-65535 的整数")
	}
	return port, nil
}

func classifyProxyRuleHost(host string, port int) (proxyRuleMatch, error) {
	host = strings.Trim(strings.TrimSpace(host), "[]")
	host = strings.TrimSuffix(host, ".")
	if host == "" {
		return proxyRuleMatch{}, errors.New("无法识别域名或 IP")
	}
	if ip := net.ParseIP(host); ip != nil {
		kind := proxyRuleIPv4
		if ip.To4() == nil {
			kind = proxyRuleIPv6
		}
		return proxyRuleMatch{host: ip.String(), port: port, kind: kind}, nil
	}
	if _, network, err := net.ParseCIDR(host); err == nil {
		kind := proxyRuleCIDR4
		if _, bits := network.Mask.Size(); bits == 128 {
			kind = proxyRuleCIDR6
		}
		return proxyRuleMatch{host: network.String(), port: port, kind: kind}, nil
	}

	// A leading *. or . is a common way to spell "this suffix"; DOMAIN-SUFFIX
	// already includes the bare domain and every subdomain.
	domain := strings.TrimPrefix(host, "*.")
	domain = strings.TrimPrefix(domain, ".")
	domain = strings.TrimSuffix(domain, ".")
	if domain == "" {
		return proxyRuleMatch{}, errors.New("域名不能为空")
	}
	if strings.Contains(domain, ":") || strings.Contains(domain, "/") {
		return proxyRuleMatch{}, errors.New("域名格式无效")
	}
	if isNumericHost(domain) {
		// An all-numeric dotted value that failed net.ParseIP above is a typo,
		// not a domain: DNS top-level labels cannot be all digits.
		return proxyRuleMatch{}, errors.New("IP 地址格式无效")
	}
	if !validProxyRuleDomain(domain) {
		return proxyRuleMatch{}, errors.New("域名格式无效，只能包含字母、数字、连字符、下划线和点")
	}
	return proxyRuleMatch{host: domain, port: port, kind: proxyRuleDomain}, nil
}

func validProxyRuleDomain(domain string) bool {
	if len(domain) > 253 {
		return false
	}
	for _, label := range strings.Split(domain, ".") {
		if label == "" || len(label) > 63 {
			return false
		}
		for _, char := range label {
			if !unicode.IsLetter(char) && !unicode.IsDigit(char) && char != '-' && char != '_' {
				return false
			}
		}
	}
	return true
}

func isNumericHost(host string) bool {
	if host == "" {
		return false
	}
	for _, char := range host {
		if (char < '0' || char > '9') && char != '.' {
			return false
		}
	}
	return true
}

// canonical renders the stable form persisted in state.json and shown in the
// UI. IPv6/CIDR6 values are bracketed only when a port is attached.
func (m proxyRuleMatch) canonical() string {
	if m.port == 0 {
		return m.host
	}
	if strings.Contains(m.host, ":") {
		return "[" + m.host + "]:" + strconv.Itoa(m.port)
	}
	return m.host + ":" + strconv.Itoa(m.port)
}

// clashRule renders one mihomo rule line. Domains use DOMAIN-SUFFIX so one
// entry covers the apex and all subdomains. IP rules intentionally omit
// no-resolve: mihomo may resolve a domain to match an explicitly configured
// address, which is the least surprising behavior for a per-IP override.
func (m proxyRuleMatch) clashRule(target string) string {
	var base string
	switch m.kind {
	case proxyRuleIPv4:
		base = "IP-CIDR," + m.host + "/32"
	case proxyRuleIPv6:
		base = "IP-CIDR6," + m.host + "/128"
	case proxyRuleCIDR4:
		base = "IP-CIDR," + m.host
	case proxyRuleCIDR6:
		base = "IP-CIDR6," + m.host
	default:
		base = "DOMAIN-SUFFIX," + m.host
	}
	if m.port > 0 {
		return fmt.Sprintf("AND,((%s),(DST-PORT,%d)),%s", base, m.port, target)
	}
	return base + "," + target
}

// injectLocalProxyRules prepends the local-proxy-only rule table to the rules
// of a rendered kernel config. It only acts in rule mode. Targets that are not
// a proxy, a proxy group or a built-in outbound in that config fall back to
// DIRECT instead of making mihomo reject the whole configuration.
func injectLocalProxyRules(raw []byte, mode string, rules []model.ProxyRule) ([]byte, []string, error) {
	if normalizeProxyMode(mode) != model.ProxyModeRule || len(rules) == 0 {
		return raw, nil, nil
	}
	var cfg map[string]any
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		return nil, nil, fmt.Errorf("解析本地代理配置失败: %w", err)
	}
	if cfg == nil {
		return nil, nil, errors.New("本地代理配置为空")
	}
	targets := localProxyTargets(cfg)
	generated := make([]any, 0, len(rules))
	warnings := make([]string, 0)
	for index, rule := range rules {
		match, err := parseProxyRuleMatch(rule.Match)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("第 %d 条规则「%s」无效：%s", index+1, strings.TrimSpace(rule.Match), err))
			continue
		}
		target, err := normalizeProxyRuleTarget(rule.Target)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("第 %d 条规则「%s」无效：%s", index+1, strings.TrimSpace(rule.Match), err))
			continue
		}
		if _, ok := targets[target]; !ok {
			warnings = append(warnings, fmt.Sprintf("第 %d 条规则「%s」的目标「%s」不在当前配置中，已改为 DIRECT", index+1, match.canonical(), target))
			target = model.ProxyTargetDirect
		}
		generated = append(generated, match.clashRule(target))
	}
	if len(generated) == 0 {
		return raw, warnings, nil
	}

	existing, _ := cfg["rules"].([]any)
	merged := make([]any, 0, len(generated)+len(existing))
	merged = append(merged, generated...)
	merged = append(merged, existing...)
	cfg["rules"] = merged
	rendered, err := yaml.Marshal(cfg)
	if err != nil {
		return nil, nil, fmt.Errorf("写入本地代理自定义规则失败: %w", err)
	}
	return rendered, warnings, nil
}

func localProxyTargets(cfg map[string]any) map[string]struct{} {
	targets := map[string]struct{}{
		model.ProxyTargetDirect: {},
		"REJECT":                {},
		"REJECT-DROP":           {},
		"PASS":                  {},
	}
	for _, key := range []string{"proxies", "proxy-groups"} {
		items, _ := cfg[key].([]any)
		for _, item := range items {
			mapping, _ := item.(map[string]any)
			name, _ := mapping["name"].(string)
			if name = strings.TrimSpace(name); name != "" {
				targets[name] = struct{}{}
			}
		}
	}
	return targets
}
