package builder

import (
	"slices"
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
	// main + local network + auto + fallback + UDP compensation group (the
	// hysteria2 node is UDP-only and therefore UDP capable).
	if len(result.Groups) != 5 {
		t.Fatalf("global groups=%d, want 5", len(result.Groups))
	}
	if result.Groups[1].Name != groupLocalNetwork {
		t.Fatalf("second group should be local network: %#v", result.Groups)
	}
	if result.Groups[4].Name != groupUDP || len(result.Groups[4].Nodes) != 1 {
		t.Fatalf("UDP compensation group missing: %#v", result.Groups)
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
	// Custom rules are preserved, then the generated QUIC transport rules and
	// finally the custom MATCH target. The ss node does not declare UDP, so
	// QUIC falls back to REJECT.
	if len(doc.Rules) != 5 {
		t.Fatalf("rules=%v", doc.Rules)
	}
	if doc.Rules[0] != "DOMAIN-SUFFIX,example.com,DIRECT" || doc.Rules[1] != "GEOIP,CN,DIRECT" {
		t.Fatalf("custom rules reordered: %v", doc.Rules)
	}
	for _, want := range []string{
		"AND,((NETWORK,udp),(DST-PORT,443)),REJECT",
		"AND,((NETWORK,udp),(DST-PORT,8443)),REJECT",
	} {
		if doc.Rules[2] != want && doc.Rules[3] != want {
			t.Fatalf("missing %q: %v", want, doc.Rules)
		}
	}
	if doc.Rules[4] != "MATCH,DIRECT" {
		t.Fatalf("MATCH must stay last: %v", doc.Rules)
	}
}

func TestNodeSupportsUDP(t *testing.T) {
	cases := []struct {
		name string
		typ  string
		udp  any
		want bool
	}{
		{"udp true", "ss", true, true},
		{"udp false", "ss", false, false},
		{"udp absent", "ss", nil, false},
		{"hysteria2", "hysteria2", nil, true},
		{"tuic", "tuic", nil, true},
		{"wireguard", "wireguard", nil, true},
		{"hysteria", "hysteria", nil, true},
		{"vmess udp false", "vmess", false, false},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			p := proxy("n", test.typ, "example.com", 443)
			if test.udp != nil {
				p["udp"] = test.udp
			}
			node := model.Node{Name: "n", Proxy: p}
			if got := nodeSupportsUDP(node); got != test.want {
				t.Fatalf("nodeSupportsUDP(%s udp=%v) = %v, want %v", test.typ, test.udp, got, test.want)
			}
		})
	}
}

func TestBuildQUICCompensationGroupAndRules(t *testing.T) {
	tcpOnly := node("🇭🇰 香港 01", "ss", "hk1.example.com", 443, true, 30, "HK")
	udpNode := node("🇯🇵 日本 01", "ss", "jp.example.com", 443, true, 80, "JP")
	udpNode.Proxy["udp"] = true
	hysteria := node("🇸🇬 新加坡 01", "hysteria2", "sg.example.com", 443, true, 120, "SG")
	profile := model.Profile{OnlyAlive: true, GroupBy: []string{model.GroupByRegion}, GroupType: model.GroupTypeSelect}
	result, err := Build(profile, []model.Node{tcpOnly, udpNode, hysteria})
	if err != nil {
		t.Fatal(err)
	}
	udpGroup := findGroup(t, result, groupUDP)
	if udpGroup.Type != model.GroupTypeSelect {
		t.Fatalf("UDP group type = %q", udpGroup.Type)
	}
	// Only the two UDP-capable nodes join the compensation group.
	want := []string{"🇯🇵 日本 01", "🇸🇬 新加坡 01"}
	if strings.Join(udpGroup.Nodes, ",") != strings.Join(want, ",") {
		t.Fatalf("UDP group nodes = %v, want %v", udpGroup.Nodes, want)
	}
	var doc outputConfig
	if err := yaml.Unmarshal(result.YAML, &doc); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(doc.Rules, "\n")
	for _, rule := range []string{
		"AND,((NETWORK,udp),(DST-PORT,443))," + groupUDP,
		"AND,((NETWORK,udp),(DST-PORT,8443))," + groupUDP,
	} {
		if !strings.Contains(joined, rule) {
			t.Fatalf("missing %q:\n%s", rule, joined)
		}
	}
	// The domestic-direct rules must stay ahead so CN QUIC keeps going DIRECT.
	geosite := strings.Index(joined, "GEOSITE,cn,DIRECT")
	geoip := strings.Index(joined, "GEOIP,CN,DIRECT")
	compensation := strings.Index(joined, "AND,((NETWORK,udp),(DST-PORT,443))")
	if geosite < 0 || geoip < 0 || compensation < 0 || compensation < geoip {
		t.Fatalf("QUIC compensation must run after domestic direct rules:\n%s", joined)
	}
	if !strings.HasPrefix(doc.Rules[len(doc.Rules)-1], "MATCH,") {
		t.Fatalf("MATCH must stay last: %v", doc.Rules)
	}
}

func TestBuildRejectsQUICWithoutUDPNodes(t *testing.T) {
	profile := model.Profile{OnlyAlive: true, GroupBy: []string{model.GroupByRegion}}
	result, err := Build(profile, []model.Node{node("🇭🇰 香港 01", "ss", "hk.example.com", 443, true, 20, "HK")})
	if err != nil {
		t.Fatal(err)
	}
	for _, group := range result.Groups {
		if group.Name == groupUDP {
			t.Fatalf("UDP group must not exist without UDP nodes: %#v", result.Groups)
		}
	}
	var doc outputConfig
	if err := yaml.Unmarshal(result.YAML, &doc); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(doc.Rules, "\n")
	if !strings.Contains(joined, "AND,((NETWORK,udp),(DST-PORT,443)),REJECT") {
		t.Fatalf("QUIC must fall back to REJECT when no node supports UDP:\n%s", joined)
	}
	found := false
	for _, warning := range result.Warnings {
		if strings.Contains(warning, "没有节点声明支持 UDP") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected a UDP support warning: %v", result.Warnings)
	}
}

func TestBuildNoNodesKeepsQUICDirect(t *testing.T) {
	result, err := Build(model.Profile{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var doc outputConfig
	if err := yaml.Unmarshal(result.YAML, &doc); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(doc.Rules, "\n")
	if !strings.Contains(joined, "AND,((NETWORK,udp),(DST-PORT,443)),DIRECT") {
		t.Fatalf("node-less profile should keep QUIC on DIRECT:\n%s", joined)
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

func TestNormalizeGroupingFromLegacyMode(t *testing.T) {
	cases := []struct {
		mode     string
		groupBy  []string
		groupTyp string
	}{
		{model.GroupRegion, []string{model.GroupByRegion}, model.GroupTypeSelect},
		{model.GroupRegionAuto, []string{model.GroupByRegion}, model.GroupTypeURLTest},
		{model.GroupGlobal, []string{}, model.GroupTypeSelect},
		{"", []string{model.GroupByRegion}, model.GroupTypeSelect},
	}
	for _, tc := range cases {
		profile := model.Profile{GroupMode: tc.mode}
		profile.NormalizeGrouping()
		if !slices.Equal(profile.GroupBy, tc.groupBy) {
			t.Fatalf("mode %q group_by=%v, want %v", tc.mode, profile.GroupBy, tc.groupBy)
		}
		if profile.GroupType != tc.groupTyp {
			t.Fatalf("mode %q group_type=%q, want %q", tc.mode, profile.GroupType, tc.groupTyp)
		}
	}
}

func TestBuildBySourceAndProtocol(t *testing.T) {
	hk := node("🇭🇰 香港 01", "ss", "hk.example.com", 443, true, 30, "HK")
	hk.SourceID, hk.SourceName = "s-a", "机场 A"
	jp := node("🇯🇵 日本 01", "vmess", "jp.example.com", 443, true, 20, "JP")
	jp.SourceID, jp.SourceName = "s-b", "机场 B"
	us := node("🇺🇸 美国 01", "trojan", "us.example.com", 443, true, 40, "US")
	us.SourceID, us.SourceName = "s-a", "机场 A"

	profile := model.Profile{
		OnlyAlive: true,
		GroupBy:   []string{model.GroupBySource, model.GroupByProtocol},
		GroupType: model.GroupTypeSelect,
		Sort:      model.SortLatency,
	}
	result, err := Build(profile, []model.Node{hk, jp, us})
	if err != nil {
		t.Fatal(err)
	}
	var doc outputConfig
	if err := yaml.Unmarshal(result.YAML, &doc); err != nil {
		t.Fatal(err)
	}
	groups := map[string]outputGroup{}
	for _, group := range doc.ProxyGroups {
		groups[group.Name] = group
	}
	for name, want := range map[string][]string{
		"📦 机场 A":        {hk.Name, us.Name},
		"📦 机场 B":        {jp.Name},
		"🧩 Shadowsocks": {hk.Name},
		"🧩 VMess":       {jp.Name},
		"🧩 Trojan":      {us.Name},
	} {
		group, ok := groups[name]
		if !ok {
			t.Fatalf("missing group %q, have %v", name, groupNames(doc.ProxyGroups))
		}
		if !slices.Equal(group.Proxies, want) {
			t.Fatalf("group %q proxies=%v, want %v", name, group.Proxies, want)
		}
		if group.Type != model.GroupTypeSelect {
			t.Fatalf("group %q type=%q", name, group.Type)
		}
	}
	main := groups[groupMain]
	for _, name := range []string{"📦 机场 A", "📦 机场 B", "🧩 Shadowsocks", "🧩 VMess", "🧩 Trojan"} {
		if !slices.Contains(main.Proxies, name) {
			t.Fatalf("main group missing %q: %v", name, main.Proxies)
		}
	}
}

func TestBuildBySourcePreservesUpstreamGroupsWithWrapper(t *testing.T) {
	node := node("香港 01", "ss", "hk.example.com", 443, true, 30, "HK")
	node.SourceID, node.SourceName, node.OriginalName = "s-a", "机场 A", "香港 01"
	profile := model.Profile{GroupBy: []string{model.GroupBySource}, GroupType: model.GroupTypeSelect}
	upstream := map[string][]map[string]any{
		"s-a": {{"name": "机场默认", "type": "select", "proxies": []any{"香港 01"}, "filter": "香港"}},
	}
	result, err := Build(profile, []model.Node{node}, upstream)
	if err != nil {
		t.Fatal(err)
	}
	var doc outputConfig
	if err := yaml.Unmarshal(result.YAML, &doc); err != nil {
		t.Fatal(err)
	}
	groups := map[string]outputGroup{}
	for _, group := range doc.ProxyGroups {
		groups[group.Name] = group
	}
	inner, ok := groups["机场默认"]
	if !ok || !slices.Equal(inner.Proxies, []string{"香港 01"}) {
		t.Fatalf("upstream group was not preserved: %#v", groups)
	}
	if !strings.Contains(string(result.YAML), "filter: 香港") {
		t.Fatalf("upstream group fields were not preserved: %s", result.YAML)
	}
	wrapper, ok := groups["📦 机场 A"]
	if !ok || !slices.Equal(wrapper.Proxies, []string{"机场默认"}) {
		t.Fatalf("source wrapper did not point to upstream group: %#v", wrapper)
	}
}

func TestBuildBySourceRenamesUpstreamBuiltinGroupCollision(t *testing.T) {
	node := node("香港 01", "ss", "hk.example.com", 443, true, 30, "HK")
	node.SourceID, node.SourceName, node.OriginalName = "s-a", "机场 A", "香港 01"
	profile := model.Profile{GroupBy: []string{model.GroupBySource}, GroupType: model.GroupTypeSelect}
	upstream := map[string][]map[string]any{
		"s-a": {{"name": groupAuto, "type": "select", "proxies": []any{"香港 01"}}},
	}
	result, err := Build(profile, []model.Node{node}, upstream)
	if err != nil {
		t.Fatal(err)
	}
	var doc outputConfig
	if err := yaml.Unmarshal(result.YAML, &doc); err != nil {
		t.Fatal(err)
	}
	names := groupNames(doc.ProxyGroups)
	if !slices.Contains(names, groupAuto) || !slices.Contains(names, groupAuto+" 2") {
		t.Fatalf("built-in group collision was not resolved: %v", names)
	}
	for _, group := range doc.ProxyGroups {
		if group.Name == "📦 机场 A" && !slices.Equal(group.Proxies, []string{groupAuto + " 2"}) {
			t.Fatalf("source wrapper points at the wrong group: %#v", group)
		}
	}
}

func TestBuildGroupTypeURLTest(t *testing.T) {
	nodes := []model.Node{
		node("🇭🇰 香港 01", "ss", "hk.example.com", 443, true, 30, "HK"),
		node("🇯🇵 日本 01", "vmess", "jp.example.com", 443, true, 20, "JP"),
	}
	profile := model.Profile{
		OnlyAlive: true,
		GroupBy:   []string{model.GroupByRegion},
		GroupType: model.GroupTypeURLTest,
	}
	result, err := Build(profile, nodes)
	if err != nil {
		t.Fatal(err)
	}
	var doc outputConfig
	if err := yaml.Unmarshal(result.YAML, &doc); err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, group := range doc.ProxyGroups {
		if !strings.Contains(group.Name, "香港") && !strings.Contains(group.Name, "日本") {
			continue
		}
		found++
		if group.Type != model.GroupTypeURLTest || group.URL != testURL {
			t.Fatalf("group %q type=%q url=%q", group.Name, group.Type, group.URL)
		}
		if group.Interval != 300 || group.Tolerance != 50 || !group.Lazy {
			t.Fatalf("group %q interval=%d tolerance=%d lazy=%v", group.Name, group.Interval, group.Tolerance, group.Lazy)
		}
	}
	if found != 2 {
		t.Fatalf("url-test groups=%d", found)
	}
}

func TestBuildCustomGroups(t *testing.T) {
	nodes := []model.Node{
		node("🇭🇰 香港 01", "ss", "hk.example.com", 443, true, 30, "HK"),
		node("🇯🇵 日本 01", "vmess", "jp.example.com", 443, true, 20, "JP"),
		node("🇺🇸 美国 01", "trojan", "us.example.com", 443, true, 40, "US"),
	}
	profile := model.Profile{
		OnlyAlive: true,
		GroupBy:   []string{model.GroupByRegion},
		GroupType: model.GroupTypeSelect,
		CustomGroups: []model.CustomGroup{
			{Name: "亚洲", Pattern: "香港|日本"},
			{Name: "美洲", Pattern: "美国"},
			{Name: "空组", Pattern: "新加坡"},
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
	groups := map[string]outputGroup{}
	for _, group := range doc.ProxyGroups {
		groups[group.Name] = group
	}
	if got := groups["亚洲"].Proxies; !slices.Equal(got, []string{nodes[1].Name, nodes[0].Name}) {
		t.Fatalf("亚洲 proxies=%v", got)
	}
	if got := groups["美洲"].Proxies; !slices.Equal(got, []string{nodes[2].Name}) {
		t.Fatalf("美洲 proxies=%v", got)
	}
	if _, ok := groups["空组"]; ok {
		t.Fatal("empty custom group should be skipped")
	}
	warnings := strings.Join(result.Warnings, "\n")
	if !strings.Contains(warnings, "空组") || !strings.Contains(warnings, "未匹配") {
		t.Fatalf("warnings=%v", result.Warnings)
	}
	for _, summary := range result.Groups {
		if summary.Name == "亚洲" && (summary.Dimension != "custom" || summary.ConfigName != "亚洲") {
			t.Fatalf("custom summary = %#v", summary)
		}
	}
}

func TestBuildManualGroups(t *testing.T) {
	hk := node("🇭🇰 香港 01", "ss", "hk.example.com", 443, true, 30, "HK")
	jp := node("🇯🇵 日本 AI 01", "vmess", "jp.example.com", 443, true, 20, "JP")
	us := node("🇺🇸 美国 专线 01", "trojan", "us.example.com", 443, true, 40, "US")
	profile := model.Profile{
		OnlyAlive: true,
		GroupBy:   []string{model.GroupByRegion},
		GroupType: model.GroupTypeSelect,
		ManualGroups: []model.ManualGroup{
			{Name: "AI 服务", Type: model.GroupTypeURLTest, Keywords: []string{"AI", "专线", "ai"}},
			{Name: "亚洲", Regions: []string{"HK", "JP"}},
			{Name: "已下线", Keywords: []string{"不存在的关键字"}},
		},
	}
	result, err := Build(profile, []model.Node{hk, jp, us})
	if err != nil {
		t.Fatal(err)
	}
	var doc outputConfig
	if err := yaml.Unmarshal(result.YAML, &doc); err != nil {
		t.Fatal(err)
	}
	groups := map[string]outputGroup{}
	for _, group := range doc.ProxyGroups {
		groups[group.Name] = group
	}
	if got := groups["AI 服务"].Proxies; !slices.Equal(got, []string{jp.Name, us.Name}) {
		t.Fatalf("AI 服务 proxies=%v", got)
	}
	if groups["AI 服务"].Type != model.GroupTypeURLTest || groups["AI 服务"].URL == "" {
		t.Fatalf("AI 服务 type=%q url=%q", groups["AI 服务"].Type, groups["AI 服务"].URL)
	}
	// Manual groups may overlap: a node can appear in multiple curated groups
	// and still remains in its region group.
	if got := groups["亚洲"].Proxies; !slices.Equal(got, []string{jp.Name, hk.Name}) {
		t.Fatalf("亚洲 proxies=%v", got)
	}
	if got := groups["🇯🇵 日本"].Proxies; !slices.Equal(got, []string{jp.Name}) {
		t.Fatalf("region proxies=%v", got)
	}
	if _, ok := groups["已下线"]; ok {
		t.Fatal("manual group with no available node should be skipped")
	}
	warnings := strings.Join(result.Warnings, "\n")
	if !strings.Contains(warnings, "已下线") || !strings.Contains(warnings, "没有匹配到节点") {
		t.Fatalf("warnings=%v", result.Warnings)
	}
	manualSummary := false
	for _, summary := range result.Groups {
		if summary.Name == "AI 服务" && summary.Dimension == "manual" {
			manualSummary = true
			if summary.ConfigName != "AI 服务" {
				t.Fatalf("manual summary config name=%q", summary.ConfigName)
			}
		}
	}
	if !manualSummary {
		t.Fatalf("manual group summary missing: %#v", result.Groups)
	}
}

func TestBuildManualGroupRulesRefreshMembership(t *testing.T) {
	jpAI := node("🇯🇵 日本 AI 01", "vmess", "jp1.example.com", 443, true, 20, "JP")
	jpAI2 := node("🇯🇵 日本 AI 02", "vmess", "jp2.example.com", 443, true, 25, "JP")
	usPinned := node("🇺🇸 美国 手工 01", "trojan", "us.example.com", 443, true, 40, "US")
	hk := node("🇭🇰 香港 01", "ss", "hk.example.com", 443, true, 30, "HK")
	profile := model.Profile{
		OnlyAlive: true,
		GroupBy:   []string{},
		ManualGroups: []model.ManualGroup{
			{
				Name:         "AI 精选",
				Keywords:     []string{"AI"},
				Exclude:      []string{"实验"},
				IncludeNodes: []string{usPinned.Name},
				ExcludeNodes: []string{jpAI2.Name},
			},
		},
	}
	first, err := Build(profile, []model.Node{jpAI, jpAI2, usPinned, hk})
	if err != nil {
		t.Fatal(err)
	}
	group := findGroup(t, first, "AI 精选")
	if got := group.Nodes; !slices.Equal(got, []string{jpAI.Name, usPinned.Name}) {
		t.Fatalf("proxies=%v", got)
	}

	// A source refresh adds a new matching node and removes nothing: the same
	// rule re-evaluates and the new node joins without editing the profile.
	jpAI3 := node("🇯🇵 日本 AI 03", "vmess", "jp3.example.com", 443, true, 15, "JP")
	second, err := Build(profile, []model.Node{jpAI, jpAI2, jpAI3, usPinned, hk})
	if err != nil {
		t.Fatal(err)
	}
	group = findGroup(t, second, "AI 精选")
	if got := group.Nodes; !slices.Equal(got, []string{jpAI3.Name, jpAI.Name, usPinned.Name}) {
		t.Fatalf("refreshed proxies=%v", got)
	}
	if slices.Contains(group.Nodes, jpAI2.Name) || slices.Contains(group.Nodes, hk.Name) {
		t.Fatalf("excluded nodes leaked into group: %v", group.Nodes)
	}
}

func findGroup(t *testing.T, result *model.BuildResult, name string) model.GroupSummary {
	t.Helper()
	for _, group := range result.Groups {
		if group.Name == name {
			return group
		}
	}
	t.Fatalf("group %q not found: %#v", name, result.Groups)
	return model.GroupSummary{}
}

func TestBuildManualGroupCombinedSelectors(t *testing.T) {
	usAI := node("🇺🇸 美国 AI 01", "ss", "us1.example.com", 443, true, 20, "US")
	usAI.SourceID, usAI.SourceName = "s-one", "机场 A"
	usAI2 := node("🇺🇸 美国 AI 02", "ss", "us2.example.com", 443, true, 25, "US")
	usAI2.SourceID, usAI2.SourceName = "s-two", "机场 B"
	hkAI := node("🇭🇰 香港 AI 01", "ss", "hk.example.com", 443, true, 30, "HK")
	hkAI.SourceID, hkAI.SourceName = "s-one", "机场 A"
	usVmess := node("🇺🇸 美国 AI 03", "vmess", "us3.example.com", 443, true, 35, "US")
	usVmess.SourceID, usVmess.SourceName = "s-one", "机场 A"
	profile := model.Profile{
		OnlyAlive: true,
		GroupBy:   []string{},
		ManualGroups: []model.ManualGroup{{
			Name:      "美国 SS AI",
			Keywords:  []string{"AI"},
			Pattern:   "(?i)ai",
			Regions:   []string{"US"},
			Protocols: []string{"ss"},
			SourceIDs: []string{"s-one"},
		}},
	}
	result, err := Build(profile, []model.Node{usAI, usAI2, hkAI, usVmess})
	if err != nil {
		t.Fatal(err)
	}
	group := findGroup(t, result, "美国 SS AI")
	if got := group.Nodes; !slices.Equal(got, []string{usAI.Name}) {
		t.Fatalf("combined selectors matched %v", got)
	}
}

func TestBuildManualGroupAll(t *testing.T) {
	hk := node("🇭🇰 香港 01", "ss", "hk.example.com", 443, true, 30, "HK")
	hk.SourceID = "s-one"
	jp := node("🇯🇵 日本 01", "ss", "jp.example.com", 443, true, 20, "JP")
	jp.SourceID = "s-one"
	profile := model.Profile{
		OnlyAlive: true,
		GroupBy:   []string{},
		ManualGroups: []model.ManualGroup{{
			Name:         "全部（排除香港）",
			All:          true,
			ExcludeNodes: []string{hk.Name},
		}},
	}
	result, err := Build(profile, []model.Node{hk, jp})
	if err != nil {
		t.Fatal(err)
	}
	group := findGroup(t, result, "全部（排除香港）")
	if got := group.Nodes; !slices.Equal(got, []string{jp.Name}) {
		t.Fatalf("all nodes with exclusion=%v", got)
	}
}

func TestBuildManualGroupPinOverridesKeywordExclusion(t *testing.T) {
	experimental := node("🇯🇵 日本 AI 实验 01", "vmess", "jp-exp.example.com", 443, true, 20, "JP")
	profile := model.Profile{
		OnlyAlive: true,
		GroupBy:   []string{},
		ManualGroups: []model.ManualGroup{{
			Name:         "AI 精选",
			Keywords:     []string{"AI"},
			Exclude:      []string{"实验"},
			IncludeNodes: []string{experimental.Name},
		}},
	}
	result, err := Build(profile, []model.Node{experimental})
	if err != nil {
		t.Fatal(err)
	}
	group := findGroup(t, result, "AI 精选")
	if got := group.Nodes; !slices.Equal(got, []string{experimental.Name}) {
		t.Fatalf("pinned node should override keyword exclusion: %v", got)
	}
}

func TestBuildManualGroupWarnsMissingNodes(t *testing.T) {
	hk := node("🇭🇰 香港 01", "ss", "hk.example.com", 443, true, 30, "HK")
	profile := model.Profile{
		OnlyAlive: true,
		GroupBy:   []string{},
		ManualGroups: []model.ManualGroup{
			{Name: "混选", IncludeNodes: []string{hk.Name, "已改名节点"}},
		},
	}
	result, err := Build(profile, []model.Node{hk})
	if err != nil {
		t.Fatal(err)
	}
	warnings := strings.Join(result.Warnings, "\n")
	if !strings.Contains(warnings, "混选") || !strings.Contains(warnings, "1 个指定节点当前不可用") {
		t.Fatalf("warnings=%v", result.Warnings)
	}
}

func TestBuildCustomGroupFirstMatch(t *testing.T) {
	nodes := []model.Node{node("🇯🇵 日本 01", "vmess", "jp.example.com", 443, true, 20, "JP")}
	profile := model.Profile{
		OnlyAlive: true,
		GroupBy:   []string{},
		CustomGroups: []model.CustomGroup{
			{Name: "全部", Pattern: ".*"},
			{Name: "日本", Pattern: "日本"},
		},
	}
	result, err := Build(profile, nodes)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Groups) != 5 {
		t.Fatalf("groups=%d, want 4 base + 1 custom: %#v", len(result.Groups), result.Groups)
	}
	if result.Groups[4].Name != "全部" {
		t.Fatalf("custom group=%q", result.Groups[4].Name)
	}
	warnings := strings.Join(result.Warnings, "\n")
	if !strings.Contains(warnings, "日本") {
		t.Fatalf("second custom group should warn: %v", result.Warnings)
	}
}

func TestBuildSanitizesAndDeduplicatesGroupNames(t *testing.T) {
	hk := node("📦 机场 A", "ss", "hk.example.com", 443, true, 30, "HK")
	hk.SourceID, hk.SourceName = "s-a", "机场 A"
	jp := node("🇯🇵 日本 01", "ss", "jp.example.com", 443, true, 20, "JP")
	jp.SourceID, jp.SourceName = "s-b", "机场,B"

	profile := model.Profile{OnlyAlive: true, GroupBy: []string{model.GroupBySource}}
	result, err := Build(profile, []model.Node{hk, jp})
	if err != nil {
		t.Fatal(err)
	}
	var doc outputConfig
	if err := yaml.Unmarshal(result.YAML, &doc); err != nil {
		t.Fatal(err)
	}
	names := groupNames(doc.ProxyGroups)
	for _, name := range names {
		if strings.Contains(name, ",") {
			t.Fatalf("group name still contains a comma: %q", name)
		}
	}
	// The node already owns "📦 机场 A", so the generated group is suffixed.
	if !slices.Contains(names, "📦 机场 A 2") {
		t.Fatalf("generated group was not deduplicated: %v", names)
	}
	if !slices.Contains(names, "📦 机场 B") {
		t.Fatalf("comma in source name was not sanitized: %v", names)
	}
}

func TestValidateGrouping(t *testing.T) {
	valid := model.Profile{
		GroupBy:   []string{model.GroupByRegion, model.GroupBySource},
		GroupType: model.GroupTypeFallback,
		CustomGroups: []model.CustomGroup{
			{Name: "流媒体", Pattern: "(?i)(netflix|disney)"},
		},
		ManualGroups: []model.ManualGroup{
			{Name: "AI 服务", Type: model.GroupTypeURLTest, Keywords: []string{"AI", "专线"}},
		},
		Sort: model.SortLatency,
	}
	if err := ValidateProfile(valid); err != nil {
		t.Fatalf("valid profile rejected: %v", err)
	}
	cases := map[string]model.Profile{
		"bad dimension":         {GroupBy: []string{"continent"}},
		"bad type":              {GroupBy: []string{model.GroupByRegion}, GroupType: "round-robin"},
		"bad regex":             {GroupBy: []string{}, CustomGroups: []model.CustomGroup{{Name: "x", Pattern: "("}}},
		"comma name":            {GroupBy: []string{}, CustomGroups: []model.CustomGroup{{Name: "a,b", Pattern: "x"}}},
		"reserved name":         {GroupBy: []string{}, CustomGroups: []model.CustomGroup{{Name: "🇭🇰 香港", Pattern: "x"}}},
		"duplicate name":        {GroupBy: []string{}, CustomGroups: []model.CustomGroup{{Name: "x", Pattern: "a"}, {Name: "x", Pattern: "b"}}},
		"manual empty rules":    {GroupBy: []string{}, ManualGroups: []model.ManualGroup{{Name: "x"}}},
		"manual bad type":       {GroupBy: []string{}, ManualGroups: []model.ManualGroup{{Name: "x", Type: "round-robin", IncludeNodes: []string{"n"}}}},
		"manual reserved name":  {GroupBy: []string{}, ManualGroups: []model.ManualGroup{{Name: "🇭🇰 香港", IncludeNodes: []string{"n"}}}},
		"manual custom clash":   {GroupBy: []string{}, CustomGroups: []model.CustomGroup{{Name: "x", Pattern: "a"}}, ManualGroups: []model.ManualGroup{{Name: "x", IncludeNodes: []string{"n"}}}},
		"manual duplicate name": {GroupBy: []string{}, ManualGroups: []model.ManualGroup{{Name: "x", IncludeNodes: []string{"a"}}, {Name: "x", IncludeNodes: []string{"b"}}}},
		"manual bad regex":      {GroupBy: []string{}, ManualGroups: []model.ManualGroup{{Name: "x", Pattern: "("}}},
		"legacy bad":            {GroupMode: "bad"},
	}
	for label, profile := range cases {
		if err := ValidateProfile(profile); err == nil {
			t.Fatalf("%s: expected validation error", label)
		}
	}
}

func groupNames(groups []outputGroup) []string {
	names := make([]string, 0, len(groups))
	for _, group := range groups {
		names = append(names, group.Name)
	}
	return names
}

func TestBuildGroupTypeFallbackAndLoadBalance(t *testing.T) {
	nodes := []model.Node{node("🇭🇰 香港 01", "ss", "hk.example.com", 443, true, 30, "HK")}
	for _, groupType := range []string{model.GroupTypeFallback, model.GroupTypeLoadBalance} {
		profile := model.Profile{
			OnlyAlive: true,
			GroupBy:   []string{model.GroupByRegion},
			GroupType: groupType,
		}
		result, err := Build(profile, nodes)
		if err != nil {
			t.Fatal(err)
		}
		var doc outputConfig
		if err := yaml.Unmarshal(result.YAML, &doc); err != nil {
			t.Fatal(err)
		}
		var group outputGroup
		found := false
		for _, candidate := range doc.ProxyGroups {
			if strings.Contains(candidate.Name, "香港") {
				group = candidate
				found = true
			}
		}
		if !found {
			t.Fatalf("%s: region group missing", groupType)
		}
		if group.Type != groupType || group.URL != testURL || group.Interval != 300 || !group.Lazy || group.Tolerance != 0 {
			t.Fatalf("%s: group=%#v", groupType, group)
		}
	}
}

func TestDefaultRulesMatchDomesticDomainsBeforeGeoIP(t *testing.T) {
	rules := DefaultRules()
	geoSite, geoIP := -1, -1
	for index, rule := range rules {
		switch rule {
		case "GEOSITE,cn,DIRECT":
			geoSite = index
		case "GEOIP,CN,DIRECT":
			geoIP = index
		}
	}
	if geoSite < 0 || geoIP < 0 {
		t.Fatalf("default rules missing domestic rules: %v", rules)
	}
	if geoSite > geoIP {
		t.Fatalf("GEOSITE,cn must run before GEOIP,CN so misclassified CDN IPs stay direct: %v", rules)
	}
}
