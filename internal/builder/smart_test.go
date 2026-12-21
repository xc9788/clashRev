package builder

import (
	"testing"
	"time"

	"clashrev/internal/model"
)

func smartNode(name string, latency int64, alivePattern ...bool) model.Node {
	health := model.Health{}
	now := time.Now().Add(-time.Duration(len(alivePattern)) * time.Minute)
	for index, alive := range alivePattern {
		checked := now.Add(time.Duration(index) * time.Minute)
		health.CheckedAt = &checked
		health.Alive = alive
		health.LatencyMS = latency
		health.Record()
	}
	return model.Node{
		Name:    name,
		Proxy:   map[string]any{"name": name, "type": "socks5", "server": "127.0.0.1", "port": 443},
		Country: model.Country{Code: "HK", Name: "香港", Flag: "🇭🇰"},
		Health:  health,
	}
}

func smartTLSNode(name string, latency int64, failAt int) model.Node {
	health := model.Health{}
	now := time.Now().Add(-8 * time.Minute)
	for index := 0; index < 8; index++ {
		checked := now.Add(time.Duration(index) * time.Minute)
		health.CheckedAt = &checked
		health.Alive = true
		health.LatencyMS = latency
		health.Attempts = 3
		health.Failures = 0
		health.TLSProbe = true
		health.TLSFailures = 0
		if index == failAt {
			// One lost TLS handshake out of 24 attempts (~4.2%).
			health.Failures = 1
			health.TLSFailures = 1
		}
		health.Record()
	}
	return model.Node{
		Name:    name,
		Proxy:   map[string]any{"name": name, "type": "ss", "server": "127.0.0.1", "port": 443},
		Country: model.Country{Code: "HK", Name: "香港", Flag: "🇭🇰"},
		Health:  health,
	}
}

func TestSmartSortPrefersStableNode(t *testing.T) {
	stable := smartNode("stable", 80, true, true, true, true, true, true)
	flapping := smartNode("flapping", 40, true, false, true, false, true, false)
	nodes := []model.Node{flapping, stable}
	sortNodes(nodes, model.SortSmart)
	if nodes[0].Name != "stable" || nodes[1].Name != "flapping" {
		t.Fatalf("order=%s,%s", nodes[0].Name, nodes[1].Name)
	}
}

func TestSmartSortPenalizesIntermittentTLSFailure(t *testing.T) {
	stable := smartTLSNode("stable", 80, -1)
	flaky := smartTLSNode("flaky", 40, 7)
	nodes := []model.Node{flaky, stable}
	sortNodes(nodes, model.SortSmart)
	if nodes[0].Name != "stable" || nodes[1].Name != "flaky" {
		t.Fatalf("order=%s,%s", nodes[0].Name, nodes[1].Name)
	}
}

func TestOrderGroupNodesFallbackUsesSmartOrder(t *testing.T) {
	flaky := smartTLSNode("flaky", 40, 7)
	stable := smartTLSNode("stable", 80, -1)
	input := []model.Node{flaky, stable}

	ordered := orderGroupNodes(input, model.GroupTypeFallback)
	if len(ordered) != 2 || ordered[0].Name != "stable" || ordered[1].Name != "flaky" {
		t.Fatalf("fallback order=%v", []string{ordered[0].Name, ordered[1].Name})
	}
	if input[0].Name != "flaky" || input[1].Name != "stable" {
		t.Fatalf("input slice was mutated: %s,%s", input[0].Name, input[1].Name)
	}
	selectOrder := orderGroupNodes(input, model.GroupTypeSelect)
	if selectOrder[0].Name != "flaky" || selectOrder[1].Name != "stable" {
		t.Fatalf("select order=%s,%s", selectOrder[0].Name, selectOrder[1].Name)
	}
}

func TestBuildFallbackGroupsUseSmartOrder(t *testing.T) {
	profile := model.Profile{
		OnlyAlive: true,
		GroupBy:   []string{model.GroupByRegion},
		GroupType: model.GroupTypeSelect,
		Sort:      model.SortLatency,
		ManualGroups: []model.ManualGroup{
			{Name: "东亚怪物", Type: model.GroupTypeFallback, All: true},
		},
	}
	nodes := []model.Node{
		smartTLSNode("flaky", 40, 7),
		smartTLSNode("stable", 80, -1),
	}
	result, err := Build(profile, nodes)
	if err != nil {
		t.Fatal(err)
	}
	manual := findGroup(t, result, "东亚怪物")
	if manual.Type != model.GroupTypeFallback {
		t.Fatalf("manual group type=%q", manual.Type)
	}
	if len(manual.Nodes) != 2 || manual.Nodes[0] != "stable" || manual.Nodes[1] != "flaky" {
		t.Fatalf("manual fallback order=%v", manual.Nodes)
	}
	builtin := findGroup(t, result, groupFallback)
	if builtin.Type != model.GroupTypeFallback {
		t.Fatalf("built-in fallback type=%q", builtin.Type)
	}
	if len(builtin.Nodes) != 2 || builtin.Nodes[0] != "stable" || builtin.Nodes[1] != "flaky" {
		t.Fatalf("built-in fallback order=%v", builtin.Nodes)
	}
}

func TestSmartGroupTypeRendersFallbackAndOrdersMembers(t *testing.T) {
	profile := model.Profile{
		GroupBy:   []string{model.GroupByRegion},
		GroupType: model.GroupTypeSmart,
	}
	nodes := []model.Node{
		smartNode("flapping", 40, true, false, true, false, true, false),
		smartNode("stable", 80, true, true, true, true, true, true),
	}
	result, err := Build(profile, nodes)
	if err != nil {
		t.Fatal(err)
	}
	var region *model.GroupSummary
	for index := range result.Groups {
		if result.Groups[index].Dimension == model.GroupByRegion {
			region = &result.Groups[index]
			break
		}
	}
	if region == nil {
		t.Fatalf("region group missing: %#v", result.Groups)
	}
	if region.Type != model.GroupTypeFallback {
		t.Fatalf("group type=%q", region.Type)
	}
	if len(region.Nodes) != 2 || region.Nodes[0] != "stable" || region.Nodes[1] != "flapping" {
		t.Fatalf("group nodes=%v", region.Nodes)
	}
	if err := ValidateProfile(profile); err != nil {
		t.Fatalf("validate smart profile: %v", err)
	}
}
