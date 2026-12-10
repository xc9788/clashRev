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
		if summary.Name == "亚洲" && summary.Dimension != "custom" {
			t.Fatalf("custom summary dimension=%q", summary.Dimension)
		}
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
		Sort: model.SortLatency,
	}
	if err := ValidateProfile(valid); err != nil {
		t.Fatalf("valid profile rejected: %v", err)
	}
	cases := map[string]model.Profile{
		"bad dimension":  {GroupBy: []string{"continent"}},
		"bad type":       {GroupBy: []string{model.GroupByRegion}, GroupType: "round-robin"},
		"bad regex":      {GroupBy: []string{}, CustomGroups: []model.CustomGroup{{Name: "x", Pattern: "("}}},
		"comma name":     {GroupBy: []string{}, CustomGroups: []model.CustomGroup{{Name: "a,b", Pattern: "x"}}},
		"reserved name":  {GroupBy: []string{}, CustomGroups: []model.CustomGroup{{Name: "🇭🇰 香港", Pattern: "x"}}},
		"duplicate name": {GroupBy: []string{}, CustomGroups: []model.CustomGroup{{Name: "x", Pattern: "a"}, {Name: "x", Pattern: "b"}}},
		"legacy bad":     {GroupMode: "bad"},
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
