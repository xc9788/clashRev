package builder

import (
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"clashrev/internal/model"
)

func proxy(name, typ, server string, port int) map[string]any {
	return map[string]any{
		"name":   name,
		"type":   typ,
		"server": server,
		"port":   port,
	}
}

func TestFingerprintIgnoresName(t *testing.T) {
	a := proxy("A", "ss", "example.com", 443)
	b := proxy("B", "ss", "example.com", 443)
	if Fingerprint(a) != Fingerprint(b) {
		t.Fatal("fingerprint should ignore display name")
	}
	b["port"] = 8443
	if Fingerprint(a) == Fingerprint(b) {
		t.Fatal("fingerprint should change with wire config")
	}
}

func TestCollectFiltersDedupesAndRenames(t *testing.T) {
	profile := model.Profile{
		Include: "(香港|HK|日本|JP)",
		Exclude: "过期",
	}
	sources := []SourceData{
		{
			Source: model.Source{ID: "s1", Name: "one", Enabled: true},
			Proxies: []map[string]any{
				proxy("🇭🇰 香港 01", "ss", "hk.example.com", 443),
				proxy("🇭🇰 香港 01", "ss", "hk2.example.com", 443),
				proxy("🇺🇸 美国 01", "ss", "us.example.com", 443),
				proxy("🇯🇵 日本 过期", "ss", "jp.example.com", 443),
			},
		},
		{
			Source: model.Source{ID: "s2", Name: "two", Enabled: true},
			Proxies: []map[string]any{
				proxy("🇭🇰 香港 重复", "ss", "hk.example.com", 443),
				proxy("🇯🇵 日本 01", "ss", "jp2.example.com", 443),
			},
		},
	}
	collection, err := Collect(profile, sources)
	if err != nil {
		t.Fatal(err)
	}
	if collection.RawCount != 6 {
		t.Fatalf("RawCount=%d", collection.RawCount)
	}
	if collection.Duplicates != 1 {
		t.Fatalf("Duplicates=%d", collection.Duplicates)
	}
	if len(collection.Nodes) != 3 {
		t.Fatalf("nodes=%d, want 3", len(collection.Nodes))
	}
	if collection.Nodes[0].Name == collection.Nodes[1].Name {
		t.Fatalf("duplicate display names: %q", collection.Nodes[0].Name)
	}
	if collection.Nodes[0].Country.Code != "HK" || collection.Nodes[2].Country.Code != "JP" {
		t.Fatalf("unexpected regions: %#v", collection.Nodes)
	}
}

func TestCollectInvalidRegex(t *testing.T) {
	_, err := Collect(model.Profile{Include: "("}, nil)
	if err == nil {
		t.Fatal("expected regex error")
	}
}

func TestBuildOnlyAliveAndRegions(t *testing.T) {
	nodes := []model.Node{
		node("🇭🇰 香港 01", "ss", "hk1.example.com", 443, true, 120, "HK"),
		node("🇭🇰 香港 02", "ss", "hk2.example.com", 443, false, 0, "HK"),
		node("🇯🇵 日本 01", "vmess", "jp.example.com", 443, true, 80, "JP"),
		node("🇺🇸 美国 01", "trojan", "us.example.com", 443, true, 200, "US"),
	}
	profile := model.Profile{OnlyAlive: true, GroupMode: model.GroupRegion, Sort: model.SortLatency, ClientUpdateHours: 6}
	result, err := Build(profile, nodes)
	if err != nil {
		t.Fatal(err)
	}
	if result.NodeCount != 4 || result.Alive != 3 {
		t.Fatalf("node counts: %#v", result)
	}
	if len(result.Nodes) != 3 || result.Regions != 3 {
		t.Fatalf("selected=%d regions=%d", len(result.Nodes), result.Regions)
	}

	var doc outputConfig
	if err := yaml.Unmarshal(result.YAML, &doc); err != nil {
		t.Fatalf("generated YAML does not parse: %v\n%s", err, result.YAML)
	}
	if len(doc.Proxies) != 3 {
		t.Fatalf("YAML proxies=%d", len(doc.Proxies))
	}
	if len(doc.ProxyGroups) < 7 {
		t.Fatalf("groups=%d, want main local auto fallback + regions", len(doc.ProxyGroups))
	}
	regionGroups := map[string]bool{}
	localGroup := outputGroup{}
	for _, group := range doc.ProxyGroups {
		if group.Name == groupLocalNetwork {
			localGroup = group
		}
		if strings.Contains(group.Name, "香港") || strings.Contains(group.Name, "日本") || strings.Contains(group.Name, "美国") {
			regionGroups[group.Name] = true
			if group.Type != "select" {
				t.Fatalf("region group type=%s", group.Type)
			}
			if len(group.Proxies) == 0 {
				t.Fatalf("region group %s has no proxies", group.Name)
			}
		}
	}
	if len(regionGroups) != 3 {
		t.Fatalf("region groups=%v", regionGroups)
	}
	if doc.ProxyGroups[0].Name != groupMain || len(doc.ProxyGroups[0].Proxies) != 6 {
		t.Fatalf("main group: %#v", doc.ProxyGroups[0])
	}
	if doc.ProxyGroups[0].Proxies[0] != groupLocalNetwork {
		t.Fatalf("main group should default to the local-network group: %v", doc.ProxyGroups[0].Proxies)
	}
	if localGroup.Name == "" || localGroup.Type != "select" || len(localGroup.Proxies) != 1 || localGroup.Proxies[0] != "DIRECT" {
		t.Fatalf("local network group: %#v", localGroup)
	}
	if !strings.HasSuffix(doc.Rules[0], ","+groupLocalNetwork) {
		t.Fatalf("local rule should target %s: %v", groupLocalNetwork, doc.Rules)
	}
	ruleText := strings.Join(doc.Rules, "\n")
	for _, needle := range []string{
		"DST-PORT,22," + groupLocalNetwork,
		"IP-CIDR6,fc00::/7," + groupLocalNetwork,
		"IP-CIDR6,fe80::/10," + groupLocalNetwork,
		"DOMAIN-SUFFIX,home.arpa," + groupLocalNetwork,
		"IP-CIDR,169.254.0.0/16," + groupLocalNetwork,
	} {
		if !strings.Contains(ruleText, needle) {
			t.Fatalf("missing built-in rule %q:\n%s", needle, ruleText)
		}
	}
	if !strings.HasPrefix(doc.Rules[len(doc.Rules)-1], "MATCH,") {
		t.Fatalf("last rule is not MATCH: %v", doc.Rules)
	}
	// Fastest node should be first inside its country group by default.
	for _, group := range doc.ProxyGroups {
		if strings.Contains(group.Name, "日本") && group.Proxies[0] != "🇯🇵 日本 01" {
			t.Fatalf("default JP node = %v", group.Proxies)
		}
	}
}

func TestBuildAllowUnverifiedAndGlobal(t *testing.T) {
	nodes := []model.Node{
		node("🇸🇬 新加坡 01", "hysteria2", "sg.example.com", 443, false, 0, "SG"),
	}
	nodes[0].Health.Unverified = true
	profile := model.Profile{OnlyAlive: true, AllowUnverified: true, GroupMode: model.GroupGlobal}
	result, err := Build(profile, nodes)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Nodes) != 1 {
		t.Fatalf("selected=%d", len(result.Nodes))
	}
	if len(result.Groups) != 4 {
		t.Fatalf("global groups=%d, want 4", len(result.Groups))
	}
	if result.Groups[1].Name != groupLocalNetwork {
		t.Fatalf("second group should be local network: %#v", result.Groups)
	}
}

func TestBuildEmptyFallback(t *testing.T) {
	result, err := Build(model.Profile{OnlyAlive: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(result.YAML), "DIRECT") {
		t.Fatalf("empty config should have DIRECT fallback:\n%s", result.YAML)
	}
	var doc outputConfig
	if err := yaml.Unmarshal(result.YAML, &doc); err != nil {
		t.Fatalf("empty config YAML: %v", err)
	}
	if len(doc.ProxyGroups) != 2 || doc.ProxyGroups[0].Name != groupMain || doc.ProxyGroups[1].Name != groupLocalNetwork {
		t.Fatalf("empty config groups=%#v", doc.ProxyGroups)
	}
	if doc.ProxyGroups[0].Proxies[0] != groupLocalNetwork || doc.ProxyGroups[1].Proxies[0] != "DIRECT" {
		t.Fatalf("empty config defaults=%#v", doc.ProxyGroups)
	}
	if len(result.Warnings) == 0 {
		t.Fatal("expected warning")
	}
}

func TestBuildCustomRules(t *testing.T) {
	nodes := []model.Node{node("🇭🇰 香港 01", "ss", "hk.example.com", 443, true, 12, "HK")}
	profile := model.Profile{
		OnlyAlive: true,
		Rules: []string{
			"DOMAIN-SUFFIX,example.com,DIRECT",
			"MATCH,DIRECT",
			"GEOIP,CN,DIRECT",
		},
	}
	result, err := Build(profile, nodes)
	if err != nil {
		t.Fatal(err)
	}
	var doc outputConfig
	if err := yaml.Unmarshal(result.YAML, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Rules) != 3 || doc.Rules[0] != "DOMAIN-SUFFIX,example.com,DIRECT" || doc.Rules[2] != "MATCH,DIRECT" {
		t.Fatalf("rules=%v", doc.Rules)
	}
}

func TestValidateProfile(t *testing.T) {
	if err := ValidateProfile(model.Profile{GroupMode: model.GroupRegion, Sort: model.SortLatency}); err != nil {
		t.Fatal(err)
	}
	if err := ValidateProfile(model.Profile{GroupMode: "bad"}); err == nil {
		t.Fatal("expected bad group error")
	}
	if err := ValidateProfile(model.Profile{GroupMode: model.GroupRegion, Sort: model.SortLatency, Include: "("}); err == nil {
		t.Fatal("expected regex error")
	}
}

func timeNow() time.Time { return time.Now() }

func node(name, typ, server string, port int, alive bool, latency int64, code string) model.Node {
	p := proxy(name, typ, server, port)
	now := timeNow()
	return model.Node{
		Name:        name,
		SourceID:    "s1",
		SourceName:  "test",
		Fingerprint: Fingerprint(p),
		Country:     countryFor(code),
		Proxy:       p,
		Health:      model.Health{Alive: alive, LatencyMS: latency, CheckedAt: &now},
	}
}

func countryFor(code string) model.Country {
	switch code {
	case "HK":
		return model.Country{Code: "HK", Name: "香港", Flag: "🇭🇰", Rank: 10}
	case "JP":
		return model.Country{Code: "JP", Name: "日本", Flag: "🇯🇵", Rank: 40}
	case "US":
		return model.Country{Code: "US", Name: "美国", Flag: "🇺🇸", Rank: 60}
	default:
		return model.Country{Code: "SG", Name: "新加坡", Flag: "🇸🇬", Rank: 50}
	}
}

func TestUnescapeQuotedUnicode(t *testing.T) {
	input := []byte("# header\nname: \"\\U0001F1ED\\U0001F1F0 香港\"\npassword: \"\\\\U0001F600\"\nplain: \\U0001F600\n")
	output := string(unescapeQuotedUnicode(input))
	if !strings.Contains(output, "🇭🇰 香港") {
		t.Fatalf("emoji was not unescaped: %q", output)
	}
	if !strings.Contains(output, `"\\U0001F600"`) {
		t.Fatalf("literal escape was modified: %q", output)
	}
	if !strings.Contains(output, `plain: \U0001F600`) {
		t.Fatalf("plain scalar should be untouched: %q", output)
	}
}

func TestBuildReservedNodeNames(t *testing.T) {
	proxies := []map[string]any{
		proxy("DIRECT", "ss", "a.example.com", 443),
		proxy("🇭🇰 香港", "ss", "b.example.com", 443),
		proxy("🚀 节点选择", "ss", "c.example.com", 443),
		proxy(groupLocalNetwork, "ss", "d.example.com", 443),
	}
	collection, err := Collect(model.Profile{}, []SourceData{{
		Source:  model.Source{ID: "s", Name: "source", Enabled: true},
		Proxies: proxies,
	}})
	if err != nil {
		t.Fatal(err)
	}
	now := timeNow()
	for i := range collection.Nodes {
		collection.Nodes[i].Health = model.Health{Alive: true, LatencyMS: 10, CheckedAt: &now}
	}
	result, err := Build(model.Profile{OnlyAlive: true}, collection.Nodes)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, node := range result.Nodes {
		names[node.Name] = true
	}
	for _, reserved := range []string{"DIRECT", "🇭🇰 香港", "🚀 节点选择", groupLocalNetwork} {
		if names[reserved] {
			t.Fatalf("node name %q was not renamed", reserved)
		}
	}
}

func TestReadableYAMLPreservesLiteralEscapes(t *testing.T) {
	proxyMap := map[string]any{
		"name":     `a"b c\U0001F1ED`,
		"type":     "ss",
		"server":   "example.com",
		"port":     443,
		"password": `p"w\U0001F600`,
	}
	now := timeNow()
	node := model.Node{
		Name: "literal", Fingerprint: Fingerprint(proxyMap), Country: countryFor("HK"),
		Proxy: proxyMap, Health: model.Health{Alive: true, LatencyMS: 1, CheckedAt: &now},
	}
	result, err := Build(model.Profile{OnlyAlive: true}, []model.Node{node})
	if err != nil {
		t.Fatal(err)
	}
	var doc outputConfig
	if err := yaml.Unmarshal(result.YAML, &doc); err != nil {
		t.Fatal(err)
	}
	if got := doc.Proxies[0]["name"]; got != `a"b c\U0001F1ED` {
		t.Fatalf("name was modified: %q", got)
	}
	if got := doc.Proxies[0]["password"]; got != `p"w\U0001F600` {
		t.Fatalf("password was modified: %q", got)
	}
}
