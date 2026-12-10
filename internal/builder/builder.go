// Package builder merges proxies from multiple sources, applies profile
// filters, selects healthy nodes and renders a Clash/Mihomo compatible YAML
// profile.
package builder

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"clashrev/internal/health"
	"clashrev/internal/model"
	"clashrev/internal/region"
)

const (
	groupMain         = "🚀 节点选择"
	groupLocalNetwork = "🏠 本地网络"
	groupAuto         = "♻️ 自动选择"
	groupFallback     = "🔯 故障转移"
	testURL           = "http://www.gstatic.com/generate_204"
)

var reservedGroupNames = map[string]struct{}{
	groupMain:         {},
	groupLocalNetwork: {},
	groupAuto:         {},
	groupFallback:     {},
	"DIRECT":          {},
	"REJECT":          {},
	"REJECT-DROP":     {},
	"PASS":            {},
	"COMPATIBLE":      {},
	"GLOBAL":          {},
}

func init() {
	for _, country := range region.AllCountries() {
		reservedGroupNames[countryGroupName(country)] = struct{}{}
	}
	reservedGroupNames[countryGroupName(region.ByCode("XX"))] = struct{}{}
}

// SourceData couples a source with its last known-good proxies.
type SourceData struct {
	Source  model.Source
	Proxies []map[string]any
}

// Collection is the deduplicated, filtered node set before health selection.
type Collection struct {
	Nodes       []model.Node
	RawCount    int
	Filtered    int
	Duplicates  int
	SourceNames []string
}

// Collect merges sources and applies include/exclude regex filters. Health is
// applied separately so the service can probe only candidates that survive
// profile filters.
func Collect(profile model.Profile, sources []SourceData) (*Collection, error) {
	var include, exclude *regexp.Regexp
	var err error
	if strings.TrimSpace(profile.Include) != "" {
		include, err = regexp.Compile(profile.Include)
		if err != nil {
			return nil, fmt.Errorf("包含规则不是有效正则: %w", err)
		}
	}
	if strings.TrimSpace(profile.Exclude) != "" {
		exclude, err = regexp.Compile(profile.Exclude)
		if err != nil {
			return nil, fmt.Errorf("排除规则不是有效正则: %w", err)
		}
	}

	collection := &Collection{}
	seen := make(map[string]struct{})
	usedNames := make(map[string]struct{})
	for _, source := range sources {
		if source.Source.Enabled == false {
			continue
		}
		collection.SourceNames = append(collection.SourceNames, source.Source.Name)
		for _, proxy := range source.Proxies {
			collection.RawCount++
			name := proxyName(proxy)
			if include != nil && !include.MatchString(name) {
				collection.Filtered++
				continue
			}
			if exclude != nil && exclude.MatchString(name) {
				collection.Filtered++
				continue
			}
			fingerprint := Fingerprint(proxy)
			if _, exists := seen[fingerprint]; exists {
				collection.Duplicates++
				continue
			}
			seen[fingerprint] = struct{}{}
			uniqueName := uniqueNodeName(name, usedNames)
			usedNames[uniqueName] = struct{}{}
			collection.Nodes = append(collection.Nodes, model.Node{
				Name:        uniqueName,
				SourceID:    source.Source.ID,
				SourceName:  source.Source.Name,
				Fingerprint: fingerprint,
				Country:     region.Infer(uniqueName),
				Proxy:       cloneProxy(proxy, uniqueName),
			})
		}
	}
	return collection, nil
}

// ApplyHealth attaches cached health records to nodes.
func ApplyHealth(nodes []model.Node, results map[string]model.Health) {
	for i := range nodes {
		if h, ok := results[nodes[i].Fingerprint]; ok {
			nodes[i].Health = h
		}
	}
}

// Candidates returns the unique health probes needed for the node set.
func Candidates(nodes []model.Node) []health.Candidate {
	seen := make(map[string]struct{}, len(nodes))
	out := make([]health.Candidate, 0, len(nodes))
	for _, node := range nodes {
		if _, ok := seen[node.Fingerprint]; ok {
			continue
		}
		seen[node.Fingerprint] = struct{}{}
		typ, _ := node.Proxy["type"].(string)
		server, _ := node.Proxy["server"].(string)
		port, _ := node.Proxy["port"].(int)
		out = append(out, health.Candidate{
			Fingerprint: node.Fingerprint,
			Type:        typ,
			Server:      server,
			Port:        port,
		})
	}
	return out
}

// Fingerprint hashes a proxy's wire configuration, excluding its display name
// and transient fields. Identical endpoints from multiple providers collapse
// into a single node.
func Fingerprint(proxy map[string]any) string {
	canonical := make(map[string]any, len(proxy))
	for key, value := range proxy {
		switch key {
		case "name", "dialer-proxy":
			continue
		default:
			canonical[key] = value
		}
	}
	raw, err := yaml.Marshal(canonical)
	if err != nil {
		raw = []byte(fmt.Sprintf("%v", canonical))
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// Build renders a profile. Nodes are expected to have health attached.
func Build(profile model.Profile, nodes []model.Node) (*model.BuildResult, error) {
	selected := make([]model.Node, 0, len(nodes))
	for _, node := range nodes {
		if profile.OnlyAlive && !node.Health.Alive {
			if node.Health.Unverified && profile.AllowUnverified {
				selected = append(selected, node)
			}
			continue
		}
		selected = append(selected, node)
	}
	sortNodes(selected, profile.Sort)

	result := &model.BuildResult{
		NodeCount: len(nodes),
		Alive:     countAlive(nodes),
		Nodes:     selected,
	}
	regionsSeen := make(map[string]struct{})
	for _, node := range selected {
		regionsSeen[node.Country.Code] = struct{}{}
	}
	result.Regions = len(regionsSeen)

	if len(selected) == 0 {
		result.Warnings = append(result.Warnings, "当前没有符合条件且存活的节点，已生成仅直连的兜底配置")
	}

	groups := buildGroups(profile, selected)
	result.Groups = groups.summaries
	config := outputConfig{
		MixedPort:   7890,
		AllowLAN:    false,
		Mode:        "rule",
		LogLevel:    "warning",
		IPv6:        false,
		Proxies:     proxyMaps(selected),
		ProxyGroups: groups.output,
		Rules:       buildRules(profile, len(selected) > 0),
	}
	raw, err := marshalConfig(config)
	if err != nil {
		return nil, fmt.Errorf("生成 YAML 失败: %w", err)
	}
	result.YAML = readableYAML(raw)
	if profile.OnlyAlive && len(selected) < len(nodes) {
		result.Warnings = append(result.Warnings, fmt.Sprintf("已过滤 %d 个未通过存活检测的节点", len(nodes)-len(selected)))
	}
	return result, nil
}

type outputConfig struct {
	MixedPort   int              `yaml:"mixed-port"`
	AllowLAN    bool             `yaml:"allow-lan"`
	Mode        string           `yaml:"mode"`
	LogLevel    string           `yaml:"log-level"`
	IPv6        bool             `yaml:"ipv6"`
	Proxies     []map[string]any `yaml:"proxies"`
	ProxyGroups []outputGroup    `yaml:"proxy-groups"`
	Rules       []string         `yaml:"rules"`
}

type outputGroup struct {
	Name      string   `yaml:"name"`
	Type      string   `yaml:"type"`
	Proxies   []string `yaml:"proxies"`
	URL       string   `yaml:"url,omitempty"`
	Interval  int      `yaml:"interval,omitempty"`
	Tolerance int      `yaml:"tolerance,omitempty"`
	Lazy      bool     `yaml:"lazy,omitempty"`
}

type groupSet struct {
	output    []outputGroup
	summaries []model.GroupSummary
}

func buildGroups(profile model.Profile, nodes []model.Node) groupSet {
	set := groupSet{}
	allNames := nodeNames(nodes)
	if len(nodes) == 0 {
		set.output = []outputGroup{
			{
				Name:    groupMain,
				Type:    "select",
				Proxies: []string{groupLocalNetwork, "DIRECT"},
			},
			{
				Name:    groupLocalNetwork,
				Type:    "select",
				Proxies: []string{"DIRECT"},
			},
		}
		set.summaries = []model.GroupSummary{
			{Name: groupMain, Type: "select", Nodes: []string{groupLocalNetwork, "DIRECT"}},
			{Name: groupLocalNetwork, Type: "select", Nodes: []string{"DIRECT"}},
		}
		return set
	}

	mode := profile.GroupMode
	if mode == "" {
		mode = model.GroupRegion
	}
	var regionGroups []outputGroup
	var regionSummaries []model.GroupSummary
	if mode == model.GroupRegion || mode == model.GroupRegionAuto {
		byRegion := make(map[string][]model.Node)
		order := make([]model.Country, 0)
		for _, node := range nodes {
			if _, ok := byRegion[node.Country.Code]; !ok {
				order = append(order, node.Country)
			}
			byRegion[node.Country.Code] = append(byRegion[node.Country.Code], node)
		}
		sort.SliceStable(order, func(i, j int) bool {
			if order[i].Rank == order[j].Rank {
				return order[i].Name < order[j].Name
			}
			return order[i].Rank < order[j].Rank
		})
		groupType := "select"
		if mode == model.GroupRegionAuto {
			groupType = "url-test"
		}
		for _, country := range order {
			names := nodeNames(byRegion[country.Code])
			name := countryGroupName(country)
			group := outputGroup{Name: name, Type: groupType, Proxies: names}
			if groupType == "url-test" {
				group.URL = testURL
				group.Interval = 300
				group.Tolerance = 50
				group.Lazy = true
			}
			regionGroups = append(regionGroups, group)
			regionSummaries = append(regionSummaries, model.GroupSummary{
				Name:    name,
				Type:    groupType,
				Country: country,
				Nodes:   names,
			})
		}
	}

	auto := outputGroup{
		Name:      groupAuto,
		Type:      "url-test",
		Proxies:   allNames,
		URL:       testURL,
		Interval:  300,
		Tolerance: 50,
		Lazy:      true,
	}
	fallback := outputGroup{
		Name:     groupFallback,
		Type:     "fallback",
		Proxies:  allNames,
		URL:      testURL,
		Interval: 300,
		Lazy:     true,
	}

	// The local-network group only exposes DIRECT. It is the stable target for
	// LAN/private/SSH rules and must never introduce a proxy path by itself.
	local := outputGroup{Name: groupLocalNetwork, Type: "select", Proxies: []string{"DIRECT"}}

	// The main selector defaults to the local-network group so a freshly
	// imported profile does not silently proxy all traffic. Users can switch it
	// to the automatic or a region group in their client.
	mainChoices := []string{groupLocalNetwork, groupAuto}
	if len(regionGroups) > 0 {
		for _, group := range regionGroups {
			mainChoices = append(mainChoices, group.Name)
		}
	}
	mainChoices = append(mainChoices, "DIRECT")
	main := outputGroup{Name: groupMain, Type: "select", Proxies: mainChoices}

	set.output = append(set.output, main, local, auto, fallback)
	set.summaries = append(set.summaries,
		model.GroupSummary{Name: main.Name, Type: main.Type, Nodes: main.Proxies},
		model.GroupSummary{Name: local.Name, Type: local.Type, Nodes: local.Proxies},
		model.GroupSummary{Name: auto.Name, Type: auto.Type, Nodes: auto.Proxies},
		model.GroupSummary{Name: fallback.Name, Type: fallback.Type, Nodes: fallback.Proxies},
	)
	set.output = append(set.output, regionGroups...)
	set.summaries = append(set.summaries, regionSummaries...)
	return set
}

func buildRules(profile model.Profile, hasNodes bool) []string {
	target := groupMain
	if !hasNodes {
		target = "DIRECT"
	}
	custom := make([]string, 0, len(profile.Rules)+8)
	matchTarget := target
	if len(profile.Rules) > 0 {
		for _, raw := range profile.Rules {
			rule := strings.TrimSpace(raw)
			if rule == "" || strings.HasPrefix(rule, "#") {
				continue
			}
			if strings.HasPrefix(strings.ToUpper(rule), "MATCH,") {
				parts := strings.SplitN(rule, ",", 2)
				if len(parts) == 2 && strings.TrimSpace(parts[1]) != "" {
					matchTarget = strings.TrimSpace(parts[1])
				}
				continue
			}
			custom = append(custom, rule)
		}
	}
	if len(custom) == 0 {
		custom = defaultRuleBase()
	}
	custom = append(custom, "MATCH,"+matchTarget)
	return custom
}

func marshalConfig(config outputConfig) ([]byte, error) {
	var buffer strings.Builder
	buffer.WriteString("# Generated by ClashRev. Nodes are filtered by liveness and grouped by region.\n")
	encoder := yaml.NewEncoder(&buffer)
	encoder.SetIndent(2)
	if err := encoder.Encode(config); err != nil {
		return nil, err
	}
	if err := encoder.Close(); err != nil {
		return nil, err
	}
	return []byte(buffer.String()), nil
}

// readableYAML converts escaped non-BMP characters back to UTF-8 only when the
// rewrite is semantically identical. This protects literal strings that happen
// to contain quotes and backslash escapes.
func readableYAML(raw []byte) []byte {
	rewritten := unescapeQuotedUnicode(raw)
	if len(rewritten) == len(raw) && string(rewritten) == string(raw) {
		return raw
	}
	var original, candidate any
	if err := yaml.Unmarshal(raw, &original); err != nil {
		return raw
	}
	if err := yaml.Unmarshal(rewritten, &candidate); err != nil {
		return raw
	}
	if !reflect.DeepEqual(original, candidate) {
		return raw
	}
	return rewritten
}

// unescapeQuotedUnicode rewrites YAML \UXXXXXXXX and \uXXXX escapes inside
// double-quoted scalars to UTF-8. gopkg.in/yaml.v3 only considers BMP code
// points printable, so emoji flags (U+1F1ED etc.) are emitted as escapes. The
// rewrite is semantically lossless and makes generated profiles readable.
func unescapeQuotedUnicode(input []byte) []byte {
	out := make([]byte, 0, len(input))
	inDouble := false
	for i := 0; i < len(input); {
		ch := input[i]
		if !inDouble {
			out = append(out, ch)
			if ch == '"' {
				inDouble = true
			}
			i++
			continue
		}
		if ch == '"' {
			inDouble = false
			out = append(out, ch)
			i++
			continue
		}
		if ch == '\\' && i+1 < len(input) {
			width := 0
			switch input[i+1] {
			case 'U':
				width = 8
			case 'u':
				width = 4
			}
			if width > 0 && i+2+width <= len(input) {
				if value, ok := parseHexRune(input[i+2 : i+2+width]); ok {
					out = utf8.AppendRune(out, value)
					i += 2 + width
					continue
				}
			}
			out = append(out, input[i], input[i+1])
			i += 2
			continue
		}
		out = append(out, ch)
		i++
	}
	return out
}

func parseHexRune(raw []byte) (rune, bool) {
	var value rune
	for _, ch := range raw {
		value <<= 4
		switch {
		case ch >= '0' && ch <= '9':
			value += rune(ch - '0')
		case ch >= 'a' && ch <= 'f':
			value += rune(ch-'a') + 10
		case ch >= 'A' && ch <= 'F':
			value += rune(ch-'A') + 10
		default:
			return 0, false
		}
	}
	if !utf8.ValidRune(value) {
		return 0, false
	}
	return value, true
}

func proxyMaps(nodes []model.Node) []map[string]any {
	out := make([]map[string]any, 0, len(nodes))
	for _, node := range nodes {
		out = append(out, node.Proxy)
	}
	return out
}

func nodeNames(nodes []model.Node) []string {
	out := make([]string, 0, len(nodes))
	for _, node := range nodes {
		out = append(out, node.Name)
	}
	return out
}

func countAlive(nodes []model.Node) int {
	count := 0
	for _, node := range nodes {
		if node.Health.Alive {
			count++
		}
	}
	return count
}

func sortNodes(nodes []model.Node, mode string) {
	sort.SliceStable(nodes, func(i, j int) bool {
		if mode == model.SortName {
			return nodes[i].Name < nodes[j].Name
		}
		li, lj := latency(nodes[i]), latency(nodes[j])
		if li == lj {
			if nodes[i].Country.Rank == nodes[j].Country.Rank {
				return nodes[i].Name < nodes[j].Name
			}
			return nodes[i].Country.Rank < nodes[j].Country.Rank
		}
		return li < lj
	})
}

func latency(node model.Node) int64 {
	if node.Health.LatencyMS <= 0 {
		if node.Health.Alive {
			return 1
		}
		return 1 << 40
	}
	return node.Health.LatencyMS
}

func countryGroupName(country model.Country) string {
	flag := country.Flag
	if flag == "" {
		flag = "🌐"
	}
	name := country.Name
	if name == "" {
		name = "其他"
	}
	return strings.TrimSpace(flag + " " + name)
}

func uniqueNodeName(name string, used map[string]struct{}) string {
	name = strings.TrimSpace(name)
	if name == "" {
		name = "未命名节点"
	}
	if _, reserved := reservedGroupNames[name]; reserved {
		name += " 节点"
	}
	base := name
	for i := 2; ; i++ {
		if _, exists := used[name]; !exists {
			return name
		}
		suffix := fmt.Sprintf(" %d", i)
		if utf8.RuneCountInString(base)+utf8.RuneCountInString(suffix) > 80 {
			runes := []rune(base)
			name = string(runes[:80-utf8.RuneCountInString(suffix)]) + suffix
		} else {
			name = base + suffix
		}
	}
}

func cloneProxy(proxy map[string]any, name string) map[string]any {
	out := make(map[string]any, len(proxy))
	for key, value := range proxy {
		out[key] = value
	}
	out["name"] = name
	return out
}

func proxyName(proxy map[string]any) string {
	if name, ok := proxy["name"].(string); ok {
		return strings.TrimSpace(name)
	}
	return ""
}

// ValidateProfile checks profile fields without touching the network. It is
// used by both the API and tests.
func ValidateProfile(profile model.Profile) error {
	switch profile.GroupMode {
	case "", model.GroupRegion, model.GroupRegionAuto, model.GroupGlobal:
	default:
		return errors.New("分组模式必须是 region、region_auto 或 global")
	}
	switch profile.Sort {
	case "", model.SortLatency, model.SortName:
	default:
		return errors.New("排序方式必须是 latency 或 name")
	}
	if profile.ClientUpdateHours < 0 || profile.ClientUpdateHours > 24*30 {
		return errors.New("客户端更新间隔必须在 0 到 720 小时之间")
	}
	if profile.Include != "" {
		if _, err := regexp.Compile(profile.Include); err != nil {
			return fmt.Errorf("包含规则不是有效正则: %w", err)
		}
	}
	if profile.Exclude != "" {
		if _, err := regexp.Compile(profile.Exclude); err != nil {
			return fmt.Errorf("排除规则不是有效正则: %w", err)
		}
	}
	return nil
}

// defaultRuleBase is the built-in direct/geo rule list shared by generated
// profiles and the UI. Private destinations target the local-network group,
// which only contains DIRECT, so the main proxy selection never hijacks LAN
// traffic. 100.64.0.0/10 covers CGNAT, which is also the range Tailscale hands
// out, so panel/subscription fetches over a tailnet stay direct instead of
// being sent to a remote proxy (which answers 502). SSH (TCP 22) is kept direct
// because many airport nodes block outbound port 22; users who need SSH through
// a proxy can use custom rules.
func defaultRuleBase() []string {
	return []string{
		"DOMAIN-SUFFIX,local," + groupLocalNetwork,
		"DOMAIN-SUFFIX,lan," + groupLocalNetwork,
		"DOMAIN-SUFFIX,home.arpa," + groupLocalNetwork,
		"DOMAIN-SUFFIX,internal," + groupLocalNetwork,
		"DOMAIN-SUFFIX,localdomain," + groupLocalNetwork,
		"IP-CIDR,127.0.0.0/8," + groupLocalNetwork + ",no-resolve",
		"IP-CIDR,10.0.0.0/8," + groupLocalNetwork + ",no-resolve",
		"IP-CIDR,100.64.0.0/10," + groupLocalNetwork + ",no-resolve",
		"IP-CIDR,169.254.0.0/16," + groupLocalNetwork + ",no-resolve",
		"IP-CIDR,172.16.0.0/12," + groupLocalNetwork + ",no-resolve",
		"IP-CIDR,192.168.0.0/16," + groupLocalNetwork + ",no-resolve",
		"IP-CIDR6,fc00::/7," + groupLocalNetwork + ",no-resolve",
		"IP-CIDR6,fe80::/10," + groupLocalNetwork + ",no-resolve",
		// Airport nodes frequently block outbound TCP 22. Keep SSH direct by
		// default so a proxy selection in the main group does not break shells;
		// users who need SSH over a proxy can override this with custom rules.
		"DST-PORT,22," + groupLocalNetwork,
		"GEOIP,CN,DIRECT",
	}
}

// DefaultRules returns a copy of the built-in rule list for the UI.
func DefaultRules() []string {
	return append(defaultRuleBase(), "MATCH,"+groupMain)
}
