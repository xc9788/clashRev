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

func TestSmartSortPrefersStableNode(t *testing.T) {
	stable := smartNode("stable", 80, true, true, true, true, true, true)
	flapping := smartNode("flapping", 40, true, false, true, false, true, false)
	nodes := []model.Node{flapping, stable}
	sortNodes(nodes, model.SortSmart)
	if nodes[0].Name != "stable" || nodes[1].Name != "flapping" {
		t.Fatalf("order=%s,%s", nodes[0].Name, nodes[1].Name)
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
