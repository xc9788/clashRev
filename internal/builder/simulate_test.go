package builder

import (
	"strings"
	"testing"
	"time"

	"clashrev/internal/model"
)

func simulateNode(name, typ, countryCode, countryName, flag string, latency int64, alive bool) model.Node {
	return model.Node{
		Name:  name,
		Proxy: map[string]any{"name": name, "type": typ, "server": "127.0.0.1", "port": 443},
		Country: model.Country{
			Code: countryCode,
			Name: countryName,
			Flag: flag,
		},
		Health: model.Health{Alive: alive, LatencyMS: latency, CheckedAt: timePtr()},
	}
}

func timePtr() *time.Time {
	now := time.Now()
	return &now
}

func TestSimulateDefaultRuleFallsBackToLocalNetwork(t *testing.T) {
	profile := model.Profile{GroupBy: []string{model.GroupByRegion}}
	nodes := []model.Node{simulateNode("🇭🇰 香港 01", "socks5", "HK", "香港", "🇭🇰", 30, true)}

	simulation, err := Simulate(profile, nodes, model.RuleQuery{Input: "https://chatgpt.com/", Port: 443})
	if err != nil {
		t.Fatal(err)
	}
	if simulation.InputKind != "domain" || simulation.Query.Host != "chatgpt.com" || simulation.Query.Port != 443 {
		t.Fatalf("query=%#v kind=%q", simulation.Query, simulation.InputKind)
	}
	if simulation.Matched == nil || simulation.Matched.Type != "MATCH" {
		t.Fatalf("matched=%#v rules=%#v", simulation.Matched, simulation.Rules)
	}
	if simulation.Result.Kind != "direct" || simulation.Result.Name != "DIRECT" {
		t.Fatalf("result=%#v path=%#v", simulation.Result, simulation.Path)
	}
	if !pathContains(simulation.Path, groupMain) || !pathContains(simulation.Path, groupLocalNetwork) {
		t.Fatalf("path missing default groups: %#v", simulation.Path)
	}
	if simulation.Skipped == 0 {
		t.Fatalf("expected GeoIP rule to be skipped: %#v", simulation.Rules)
	}
	if !hasWarning(simulation.Warnings, "默认直连") {
		t.Fatalf("warnings=%v", simulation.Warnings)
	}
	// IP-CIDR rules with no-resolve must not be reported as uncertain for a domain.
	for _, evaluation := range simulation.Rules {
		if evaluation.Type == "IP-CIDR" && evaluation.Status == "skipped" {
			t.Fatalf("no-resolve IP rule should pass without uncertainty: %#v", evaluation)
		}
	}
}

func TestSimulateCustomRuleSelectsNodeInCustomGroup(t *testing.T) {
	profile := model.Profile{
		GroupBy: []string{model.GroupByRegion},
		Rules:   []string{"DOMAIN-SUFFIX,example.com,AI 节点"},
		CustomGroups: []model.CustomGroup{
			{Name: "AI 节点", Pattern: "香港"},
		},
	}
	nodes := []model.Node{
		simulateNode("🇭🇰 香港 01", "socks5", "HK", "香港", "🇭🇰", 30, true),
		simulateNode("🇯🇵 日本 01", "socks5", "JP", "日本", "🇯🇵", 10, true),
	}

	simulation, err := Simulate(profile, nodes, model.RuleQuery{Input: "sub.example.com", Port: 443})
	if err != nil {
		t.Fatal(err)
	}
	if simulation.Matched == nil || simulation.Matched.Type != "DOMAIN-SUFFIX" || simulation.Matched.Target != "AI 节点" {
		t.Fatalf("matched=%#v", simulation.Matched)
	}
	if simulation.Result.Kind != "node" || simulation.Result.Name != "🇭🇰 香港 01" {
		t.Fatalf("result=%#v path=%#v", simulation.Result, simulation.Path)
	}
	if !pathContainsGroup(simulation.Path, "AI 节点") {
		t.Fatalf("path missing custom group: %#v", simulation.Path)
	}
}

func TestSimulateURLTestPicksFastestAliveNode(t *testing.T) {
	profile := model.Profile{
		GroupBy: []string{},
		Rules:   []string{"DOMAIN,test.example,♻️ 自动选择"},
	}
	nodes := []model.Node{
		simulateNode("🇭🇰 香港 01", "socks5", "HK", "香港", "🇭🇰", 50, true),
		simulateNode("🇯🇵 日本 01", "socks5", "JP", "日本", "🇯🇵", 10, true),
		simulateNode("🇺🇸 美国 Dead", "vmess", "US", "美国", "🇺🇸", 5, false),
	}

	simulation, err := Simulate(profile, nodes, model.RuleQuery{Input: "test.example"})
	if err != nil {
		t.Fatal(err)
	}
	if simulation.Result.Kind != "node" || simulation.Result.Name != "🇯🇵 日本 01" || simulation.Result.LatencyMS != 10 {
		t.Fatalf("result=%#v path=%#v", simulation.Result, simulation.Path)
	}
	if simulation.Result.Status != "alive" {
		t.Fatalf("status=%q", simulation.Result.Status)
	}
}

func TestSimulateFallbackSkipsDeadFirstNode(t *testing.T) {
	profile := model.Profile{
		GroupBy: []string{},
		Rules:   []string{"DOMAIN,test.example,🔯 故障转移"},
	}
	nodes := []model.Node{
		simulateNode("🇭🇰 香港 01", "socks5", "HK", "香港", "🇭🇰", 5, false),
		simulateNode("🇯🇵 日本 01", "socks5", "JP", "日本", "🇯🇵", 40, true),
	}

	simulation, err := Simulate(profile, nodes, model.RuleQuery{Input: "test.example"})
	if err != nil {
		t.Fatal(err)
	}
	if simulation.Result.Kind != "node" || simulation.Result.Name != "🇯🇵 日本 01" {
		t.Fatalf("result=%#v path=%#v", simulation.Result, simulation.Path)
	}
}

func TestSimulateIPAndPortRules(t *testing.T) {
	profile := model.Profile{
		GroupBy: []string{},
		Rules: []string{
			"IP-CIDR,10.0.0.0/8,🏠 本地网络",
			"DST-PORT,22,🏠 本地网络",
			"MATCH,🚀 节点选择",
		},
	}
	nodes := []model.Node{simulateNode("🇭🇰 香港 01", "socks5", "HK", "香港", "🇭🇰", 30, true)}

	ipSimulation, err := Simulate(profile, nodes, model.RuleQuery{Input: "10.1.2.3:22"})
	if err != nil {
		t.Fatal(err)
	}
	if ipSimulation.InputKind != "ip" || ipSimulation.Query.Port != 22 {
		t.Fatalf("query=%#v", ipSimulation.Query)
	}
	if ipSimulation.Matched == nil || ipSimulation.Matched.Type != "IP-CIDR" {
		t.Fatalf("matched=%#v", ipSimulation.Matched)
	}
	if ipSimulation.Result.Kind != "direct" {
		t.Fatalf("result=%#v", ipSimulation.Result)
	}

	portSimulation, err := Simulate(profile, nodes, model.RuleQuery{Input: "192.168.1.1", Port: 22})
	if err != nil {
		t.Fatal(err)
	}
	if portSimulation.Matched == nil || portSimulation.Matched.Type != "DST-PORT" {
		t.Fatalf("matched=%#v", portSimulation.Matched)
	}

	domainSimulation, err := Simulate(profile, nodes, model.RuleQuery{Input: "example.com", Port: 22})
	if err != nil {
		t.Fatal(err)
	}
	if domainSimulation.Matched == nil || domainSimulation.Matched.Type != "DST-PORT" {
		t.Fatalf("matched=%#v", domainSimulation.Matched)
	}
	if domainSimulation.Skipped != 1 {
		t.Fatalf("skipped=%d rules=%#v", domainSimulation.Skipped, domainSimulation.Rules)
	}
}

func TestSimulateLoadBalanceHasNoSingleExit(t *testing.T) {
	profile := model.Profile{
		GroupBy:   []string{model.GroupByRegion},
		GroupType: model.GroupTypeLoadBalance,
		Rules:     []string{"DOMAIN,lb.example,🇭🇰 香港"},
	}
	nodes := []model.Node{
		simulateNode("🇭🇰 香港 01", "socks5", "HK", "香港", "🇭🇰", 30, true),
		simulateNode("🇭🇰 香港 02", "socks5", "HK", "香港", "🇭🇰", 60, true),
	}

	simulation, err := Simulate(profile, nodes, model.RuleQuery{Input: "lb.example"})
	if err != nil {
		t.Fatal(err)
	}
	if simulation.Result.Kind != "group" || simulation.Result.Type != model.GroupTypeLoadBalance {
		t.Fatalf("result=%#v", simulation.Result)
	}
	if len(simulation.Result.Members) != 2 {
		t.Fatalf("members=%v", simulation.Result.Members)
	}
}

func TestSimulateUnknownTargetAndInvalidInput(t *testing.T) {
	profile := model.Profile{GroupBy: []string{}, Rules: []string{"DOMAIN,test.example,不存在的组"}}
	nodes := []model.Node{simulateNode("🇭🇰 香港 01", "socks5", "HK", "香港", "🇭🇰", 30, true)}

	simulation, err := Simulate(profile, nodes, model.RuleQuery{Input: "test.example"})
	if err != nil {
		t.Fatal(err)
	}
	if simulation.Result.Kind != "unknown" || !hasWarning(simulation.Warnings, "不在当前生成") {
		t.Fatalf("result=%#v warnings=%v", simulation.Result, simulation.Warnings)
	}

	for _, query := range []model.RuleQuery{
		{Input: ""},
		{Input: "example.com", Port: 70000},
		{Input: "example.com", Network: "icmp"},
		{Input: "https://"},
		{Input: "example.com:not-a-port"},
	} {
		if _, err := Simulate(profile, nodes, query); err == nil {
			t.Fatalf("expected error for query %#v", query)
		}
	}
}

func TestMatchDomainRuleBoundaries(t *testing.T) {
	host := "sub.example.com"
	for _, rule := range []ruleParts{
		{Type: "DOMAIN", Payload: "sub.example.com"},
		{Type: "DOMAIN-SUFFIX", Payload: "example.com"},
		{Type: "DOMAIN-SUFFIX", Payload: ".example.com"},
		{Type: "DOMAIN-KEYWORD", Payload: "example"},
		{Type: "DOMAIN-REGEX", Payload: `^sub\.example\.com$`},
		{Type: "DOMAIN-WILDCARD", Payload: "*.example.com"},
	} {
		matched, reason := matchRule(rule, model.RuleQuery{Host: host, Port: 443, Network: "tcp"}, "domain")
		if !matched || reason != "" {
			t.Fatalf("rule %#v matched=%v reason=%q", rule, matched, reason)
		}
	}
	matched, _ := matchRule(ruleParts{Type: "DOMAIN-SUFFIX", Payload: "example.com"}, model.RuleQuery{Host: "notexample.com"}, "domain")
	if matched {
		t.Fatal("suffix rule must not match a longer unrelated suffix")
	}
}

func TestSplitRuleFieldsKeepsLogicalRuleParentheses(t *testing.T) {
	fields := splitRuleFields("AND,((DOMAIN,example.com),(NETWORK,tcp)),REJECT")
	if len(fields) != 3 || fields[0] != "AND" || fields[1] != "((DOMAIN,example.com),(NETWORK,tcp))" || fields[2] != "REJECT" {
		t.Fatalf("fields=%#v", fields)
	}
}

func hasWarning(warnings []string, needle string) bool {
	for _, warning := range warnings {
		if strings.Contains(warning, needle) {
			return true
		}
	}
	return false
}

func pathContainsGroup(path []model.SimulationStep, name string) bool {
	for _, step := range path {
		if step.Kind == "group" && step.Name == name {
			return true
		}
	}
	return false
}
