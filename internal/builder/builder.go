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
	groupMain         = model.MainGroupName
	groupLocalNetwork = "🏠 本地网络"
	groupAuto         = "♻️ 自动选择"
	groupFallback     = "🔯 故障转移"
	// groupUDP collects nodes that declare UDP support. QUIC/HTTP3 is relayed
	// through this group so a non-UDP node selected for TCP cannot black-hole
	// captcha widgets and other HTTP/3 resources.
	groupUDP = model.UDPGroupName
	// testURL is used by client-side proxy groups. Keep HTTP for backward
	// compatibility: some clients/networks cannot validate or reach the HTTPS
	// endpoint. ClashRev's own TLS-aware health probe uses
	// CLASHREV_CORE_TEST_URL (HTTPS by default) to rank nodes.
	testURL = "http://www.gstatic.com/generate_204"

	maxGroupNameRunes = 48
	maxCustomGroups   = 20
	maxManualGroups   = 20
)

var reservedGroupNames = map[string]struct{}{
	groupMain:            {},
	groupLocalNetwork:    {},
	groupAuto:            {},
	groupFallback:        {},
	groupUDP:             {},
	model.QUICProbeGroup: {},
	model.QUICRouteGroup: {},
	"DIRECT":             {},
	"REJECT":             {},
	"REJECT-DROP":        {},
	"PASS":               {},
	"COMPATIBLE":         {},
	"GLOBAL":             {},
}

func init() {
	for _, country := range region.AllCountries() {
		reservedGroupNames[countryGroupName(country)] = struct{}{}
	}
	reservedGroupNames[countryGroupName(region.ByCode("XX"))] = struct{}{}
}

// SourceData couples a source with its last known-good proxies.
type SourceData struct {
	Source      model.Source
	Proxies     []map[string]any
	ProxyGroups []map[string]any
}

// Collection is the deduplicated, filtered node set before health selection.
type Collection struct {
	Nodes []model.Node
	// SourceGroups contains the upstream proxy-groups keyed by source ID. It
	// is used only when the source grouping dimension is enabled.
	SourceGroups map[string][]map[string]any
	RawCount     int
	Filtered     int
	Duplicates   int
	SourceNames  []string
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

	collection := &Collection{SourceGroups: make(map[string][]map[string]any)}
	seen := make(map[string]struct{})
	usedNames := make(map[string]struct{})
	for _, source := range sources {
		if source.Source.Enabled == false {
			continue
		}
		collection.SourceNames = append(collection.SourceNames, source.Source.Name)
		if len(source.ProxyGroups) > 0 {
			collection.SourceGroups[source.Source.ID] = cloneMaps(source.ProxyGroups)
		}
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
				Name:         uniqueName,
				OriginalName: name,
				SourceID:     source.Source.ID,
				SourceName:   source.Source.Name,
				Fingerprint:  fingerprint,
				Country:      region.Infer(uniqueName),
				Proxy:        cloneProxy(proxy, uniqueName),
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

// Build renders a profile. Nodes are expected to have health attached. The
// optional sourceGroups map carries preserved
// upstream proxy-groups keyed by source ID. Omitting it retains the historical
// node-only behavior for callers that construct nodes directly.
func Build(profile model.Profile, nodes []model.Node, sourceGroups ...map[string][]map[string]any) (*model.BuildResult, error) {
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

	var preserved map[string][]map[string]any
	if len(sourceGroups) > 0 {
		preserved = sourceGroups[0]
	}
	groups, err := buildGroups(profile, selected, preserved)
	if err != nil {
		return nil, err
	}
	result.Groups = groups.summaries
	result.Warnings = append(result.Warnings, groups.warnings...)
	if len(selected) > 0 && groups.udpGroup == "" {
		result.Warnings = append(result.Warnings, "没有节点声明支持 UDP（udp: true），QUIC/HTTP3 将被拒绝并让浏览器回落 TCP；如需 HTTP/3，请在订阅中启用节点 UDP 或改用 Hysteria2/TUIC/WireGuard 节点")
	}
	if len(groups.output) > 40 {
		result.Warnings = append(result.Warnings, fmt.Sprintf("已生成 %d 个策略组，客户端菜单可能较长，可减少分组维度或合并小地区", len(groups.output)))
	}
	config := outputConfig{
		MixedPort:   7890,
		AllowLAN:    false,
		Mode:        "rule",
		LogLevel:    "warning",
		IPv6:        false,
		Proxies:     proxyMaps(selected),
		ProxyGroups: groups.output,
		Rules:       buildRules(profile, len(selected) > 0, groups.udpGroup),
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
	// Raw stores an upstream group map so fields unknown to this builder are
	// emitted unchanged. The canonical fields below are rewritten as needed.
	Raw       map[string]any `yaml:"-"`
	Name      string         `yaml:"name"`
	Type      string         `yaml:"type"`
	Proxies   []string       `yaml:"proxies"`
	URL       string         `yaml:"url,omitempty"`
	Interval  int            `yaml:"interval,omitempty"`
	Tolerance int            `yaml:"tolerance,omitempty"`
	Lazy      bool           `yaml:"lazy,omitempty"`
}

func (group outputGroup) MarshalYAML() (any, error) {
	if group.Raw == nil {
		// Returning an alias avoids changing the existing generated YAML shape.
		type plain outputGroup
		return plain(group), nil
	}
	value := cloneMap(group.Raw)
	value["name"] = group.Name
	value["type"] = group.Type
	if _, exists := value["proxies"]; exists || len(group.Proxies) > 0 {
		value["proxies"] = append([]string(nil), group.Proxies...)
	}
	return value, nil
}

type groupSet struct {
	output    []outputGroup
	summaries []model.GroupSummary
	warnings  []string
	// udpGroup is the name of the generated UDP-capable group, empty when no
	// node declares UDP support. buildRules uses it to compensate QUIC/HTTP3.
	udpGroup string
}

func buildGroups(profile model.Profile, nodes []model.Node, sourceGroups map[string][]map[string]any) (groupSet, error) {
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
		return set, nil
	}

	profile.NormalizeGrouping()
	groupType := normalizedGroupType(profile.GroupType)

	// Group names must not collide with proxy names, otherwise clients cannot
	// tell whether a reference points at a group or a node.
	usedNames := make(map[string]struct{}, len(nodes))
	for _, node := range nodes {
		usedNames[node.Name] = struct{}{}
	}
	// The four built-in groups are emitted with fixed names below. Reserve
	// them before importing upstream groups so an airport cannot create a
	// duplicate Clash group such as another "♻️ 自动选择".
	for _, name := range []string{groupMain, groupLocalNetwork, groupAuto, groupFallback, model.QUICProbeGroup, model.QUICRouteGroup} {
		usedNames[name] = struct{}{}
	}

	// QUIC/HTTP3 only works when the selected outbound actually carries UDP.
	// Build a dedicated group with the nodes that declare UDP support so the
	// transport rule can compensate instead of failing on a TCP-only node.
	udpNodes := make([]model.Node, 0, len(nodes))
	for _, node := range nodes {
		if nodeSupportsUDP(node) {
			udpNodes = append(udpNodes, node)
		}
	}
	var udpOutput outputGroup
	var udpSummary model.GroupSummary
	if len(udpNodes) > 0 {
		udpNames := nodeNames(orderGroupNodes(udpNodes, groupType))
		udpName := uniqueGroupName(groupUDP, usedNames)
		udpOutput = applyGroupType(outputGroup{Name: udpName, Proxies: udpNames}, groupType)
		udpSummary = model.GroupSummary{
			Name:      udpName,
			Type:      udpOutput.Type,
			Dimension: model.GroupByUDP,
			Nodes:     udpNames,
		}
		set.udpGroup = udpName
	}

	var generated []outputGroup
	var summaries []model.GroupSummary
	var preservedOutput []outputGroup
	var preservedSummaries []model.GroupSummary
	add := func(group outputGroup, summary model.GroupSummary) {
		generated = append(generated, group)
		summaries = append(summaries, summary)
	}

	for _, dimension := range profile.GroupBy {
		switch dimension {
		case model.GroupByRegion:
			buckets := bucketNodes(nodes, func(node model.Node) (string, string) {
				return node.Country.Code, countryGroupName(node.Country)
			})
			sort.SliceStable(buckets, func(i, j int) bool {
				left, right := buckets[i].nodes[0].Country, buckets[j].nodes[0].Country
				if left.Rank == right.Rank {
					return left.Name < right.Name
				}
				return left.Rank < right.Rank
			})
			for _, bucket := range buckets {
				country := bucket.nodes[0].Country
				names := nodeNames(orderGroupNodes(bucket.nodes, groupType))
				name := uniqueGroupName(bucket.label, usedNames)
				group := applyGroupType(outputGroup{Name: name, Proxies: names}, groupType)
				add(group, model.GroupSummary{
					Name:      name,
					Type:      group.Type,
					Dimension: model.GroupByRegion,
					Country:   country,
					Nodes:     names,
				})
			}
		case model.GroupBySource:
			buckets := bucketNodes(nodes, func(node model.Node) (string, string) {
				key := node.SourceID
				if key == "" {
					key = node.SourceName
				}
				label := strings.TrimSpace(node.SourceName)
				if label == "" {
					label = key
				}
				if label == "" {
					label = "未知来源"
				}
				return key, "📦 " + label
			})
			for _, bucket := range buckets {
				ordered := orderGroupNodes(bucket.nodes, groupType)
				names := nodeNames(ordered)
				inner, innerNames := preservedSourceGroups(bucket.nodes, sourceGroups[bucket.nodes[0].SourceID], usedNames)
				preservedOutput = append(preservedOutput, inner...)
				for _, innerGroup := range inner {
					preservedSummaries = append(preservedSummaries, model.GroupSummary{
						Name: innerGroup.Name, Type: innerGroup.Type, Dimension: model.GroupBySource,
						Nodes: innerGroup.Proxies,
					})
				}
				wrapperMembers := names
				if len(innerNames) > 0 {
					wrapperMembers = innerNames
				}
				name := uniqueGroupName(bucket.label, usedNames)
				group := applyGroupType(outputGroup{Name: name, Proxies: wrapperMembers}, groupType)
				add(group, model.GroupSummary{
					Name:      name,
					Type:      group.Type,
					Dimension: model.GroupBySource,
					Nodes:     wrapperMembers,
				})
			}
		case model.GroupByProtocol:
			buckets := bucketNodes(nodes, func(node model.Node) (string, string) {
				protocol, _ := node.Proxy["type"].(string)
				protocol = strings.ToLower(strings.TrimSpace(protocol))
				if protocol == "" {
					protocol = "unknown"
				}
				return protocol, protocolGroupName(protocol)
			})
			for _, bucket := range buckets {
				names := nodeNames(orderGroupNodes(bucket.nodes, groupType))
				name := uniqueGroupName(bucket.label, usedNames)
				group := applyGroupType(outputGroup{Name: name, Proxies: names}, groupType)
				add(group, model.GroupSummary{
					Name:      name,
					Type:      group.Type,
					Dimension: model.GroupByProtocol,
					Nodes:     names,
				})
			}
		}
	}

	if len(profile.CustomGroups) > 0 {
		type customMatcher struct {
			name  string
			regex *regexp.Regexp
			nodes []model.Node
		}
		matchers := make([]customMatcher, 0, len(profile.CustomGroups))
		for _, custom := range profile.CustomGroups {
			regex, err := regexp.Compile(custom.Pattern)
			if err != nil {
				return set, fmt.Errorf("自定义分组「%s」的正则无效: %w", strings.TrimSpace(custom.Name), err)
			}
			matchers = append(matchers, customMatcher{
				name:  strings.TrimSpace(custom.Name),
				regex: regex,
			})
		}
		// First match wins so a node belongs to at most one custom overlay
		// group while still appearing in every dimension group.
		for _, node := range nodes {
			for i := range matchers {
				if matchers[i].regex.MatchString(node.Name) {
					matchers[i].nodes = append(matchers[i].nodes, node)
					break
				}
			}
		}
		for _, matcher := range matchers {
			if len(matcher.nodes) == 0 {
				set.warnings = append(set.warnings, fmt.Sprintf("自定义分组「%s」未匹配到节点，已跳过", matcher.name))
				continue
			}
			names := nodeNames(orderGroupNodes(matcher.nodes, groupType))
			name := uniqueGroupName(matcher.name, usedNames)
			group := applyGroupType(outputGroup{Name: name, Proxies: names}, groupType)
			add(group, model.GroupSummary{
				Name:       name,
				Type:       group.Type,
				Dimension:  "custom",
				ConfigName: matcher.name,
				Nodes:      names,
			})
		}
	}

	if len(profile.ManualGroups) > 0 {
		for _, raw := range profile.ManualGroups {
			manual := normalizeManualGroup(raw)
			name := manual.Name
			manualType := groupType
			if manual.Type != "" {
				manualType = normalizedGroupType(manual.Type)
			}
			matcher, err := newManualGroupMatcher(manual)
			if err != nil {
				return set, fmt.Errorf("手动分组「%s」的匹配规则无效: %w", name, err)
			}
			// Manual groups are live rules, not frozen node lists: every build
			// and every source refresh re-evaluates them, so newly added nodes
			// that satisfy the rules join automatically. Overlapping custom or
			// dimension groups are allowed.
			bucket := make([]model.Node, 0, len(nodes))
			for _, node := range nodes {
				if matcher.matches(node) {
					bucket = append(bucket, node)
				}
			}
			if len(bucket) == 0 {
				set.warnings = append(set.warnings, fmt.Sprintf("手动分组「%s」没有匹配到节点，已跳过", name))
				continue
			}
			if missing := matcher.missingIncludes(nodes); missing > 0 {
				set.warnings = append(set.warnings, fmt.Sprintf("手动分组「%s」有 %d 个指定节点当前不可用，已忽略", name, missing))
			}
			names := nodeNames(orderGroupNodes(bucket, manualType))
			groupName := uniqueGroupName(name, usedNames)
			group := applyGroupType(outputGroup{Name: groupName, Proxies: names}, manualType)
			add(group, model.GroupSummary{
				Name:       groupName,
				Type:       group.Type,
				Dimension:  "manual",
				ConfigName: name,
				Nodes:      names,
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
	// A Clash fallback group picks the first member that passes its own
	// health check. Ordering it by the smart quality score (rather than only
	// the profile's latency/name sort) keeps low-latency but intermittently
	// failing nodes behind stable ones without changing membership or type.
	fallbackNames := nodeNames(orderGroupNodes(nodes, model.GroupTypeFallback))
	fallback := outputGroup{
		Name:     groupFallback,
		Type:     "fallback",
		Proxies:  fallbackNames,
		URL:      testURL,
		Interval: 300,
		Lazy:     true,
	}

	// The local-network group only exposes DIRECT. It is the stable target for
	// LAN/private/SSH rules and must never introduce a proxy path by itself.
	local := outputGroup{Name: groupLocalNetwork, Type: "select", Proxies: []string{"DIRECT"}}

	// The main selector defaults to the local-network group so a freshly
	// imported profile does not silently proxy all traffic. Users can switch it
	// to the automatic, a dimension or a custom group in their client.
	mainChoices := []string{groupLocalNetwork, groupAuto}
	for _, group := range generated {
		mainChoices = append(mainChoices, group.Name)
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
	if set.udpGroup != "" {
		set.output = append(set.output, udpOutput)
		set.summaries = append(set.summaries, udpSummary)
	}
	set.output = append(set.output, preservedOutput...)
	set.summaries = append(set.summaries, preservedSummaries...)
	set.output = append(set.output, generated...)
	set.summaries = append(set.summaries, summaries...)
	return set, nil
}

// preservedSourceGroups relinks one source's upstream groups to the selected
// and possibly renamed nodes. Group names are made unique against all output
// nodes and generated groups, while all unknown group fields remain in Raw.
func preservedSourceGroups(nodes []model.Node, rawGroups []map[string]any, usedNames map[string]struct{}) ([]outputGroup, []string) {
	if len(rawGroups) == 0 || len(nodes) == 0 {
		return nil, nil
	}
	nodeNamesByOriginal := make(map[string]string, len(nodes)*2)
	for _, node := range nodes {
		original := strings.TrimSpace(node.OriginalName)
		if original == "" {
			original = node.Name
		}
		if _, exists := nodeNamesByOriginal[original]; !exists {
			nodeNamesByOriginal[original] = node.Name
		}
		nodeNamesByOriginal[node.Name] = node.Name
	}

	groupNames := make(map[string]string, len(rawGroups))
	valid := make([]map[string]any, 0, len(rawGroups))
	for _, raw := range rawGroups {
		if raw == nil {
			continue
		}
		original := strings.TrimSpace(anyString(raw["name"]))
		if original == "" {
			continue
		}
		name := uniqueGroupName(original, usedNames)
		if _, exists := groupNames[original]; !exists {
			groupNames[original] = name
		}
		valid = append(valid, raw)
	}
	if len(valid) == 0 {
		return nil, nil
	}

	groups := make([]outputGroup, 0, len(valid))
	for _, raw := range valid {
		originalName := strings.TrimSpace(anyString(raw["name"]))
		name := groupNames[originalName]
		typ := strings.TrimSpace(anyString(raw["type"]))
		if typ == "" {
			typ = model.GroupTypeSelect
		}
		members := relinkSourceMembers(raw["proxies"], nodeNamesByOriginal, groupNames)
		groups = append(groups, outputGroup{
			Raw:     cloneMap(raw),
			Name:    name,
			Type:    typ,
			Proxies: members,
		})
	}
	names := make([]string, 0, len(groups))
	for _, group := range groups {
		names = append(names, group.Name)
	}
	return groups, names
}

func relinkSourceMembers(raw any, nodes, groups map[string]string) []string {
	values, ok := raw.([]any)
	if !ok {
		if stringsList, ok := raw.([]string); ok {
			values = make([]any, len(stringsList))
			for i, value := range stringsList {
				values[i] = value
			}
		} else {
			return nil
		}
	}
	result := make([]string, 0, len(values))
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		member := strings.TrimSpace(anyString(value))
		if member == "" {
			continue
		}
		if renamed, ok := groups[member]; ok {
			member = renamed
		} else if renamed, ok := nodes[member]; ok {
			member = renamed
		} else if !isBuiltInProxyTarget(member) {
			continue
		}
		if _, ok := seen[member]; ok {
			continue
		}
		seen[member] = struct{}{}
		result = append(result, member)
	}
	return result
}

func isBuiltInProxyTarget(value string) bool {
	switch strings.ToUpper(strings.TrimSpace(value)) {
	case "DIRECT", "REJECT", "REJECT-DROP", "PASS", "COMPATIBLE", "GLOBAL":
		return true
	default:
		return false
	}
}

func anyString(value any) string {
	if value == nil {
		return ""
	}
	switch typed := value.(type) {
	case string:
		return typed
	case fmt.Stringer:
		return typed.String()
	default:
		return fmt.Sprint(typed)
	}
}

func cloneMaps(values []map[string]any) []map[string]any {
	if len(values) == 0 {
		return nil
	}
	out := make([]map[string]any, 0, len(values))
	for _, value := range values {
		if value == nil {
			continue
		}
		out = append(out, cloneMap(value))
	}
	return out
}

func cloneMap(value map[string]any) map[string]any {
	if value == nil {
		return nil
	}
	out := make(map[string]any, len(value))
	for key, item := range value {
		out[key] = item
	}
	return out
}

type nodeBucket struct {
	label string
	nodes []model.Node
}

// bucketNodes preserves the node order (which is already sorted by latency or
// name) and the first-seen order of buckets.
func bucketNodes(nodes []model.Node, key func(model.Node) (string, string)) []nodeBucket {
	buckets := make([]nodeBucket, 0)
	index := make(map[string]int)
	for _, node := range nodes {
		bucketKey, label := key(node)
		if bucketKey == "" {
			bucketKey = label
		}
		position, ok := index[bucketKey]
		if !ok {
			position = len(buckets)
			index[bucketKey] = position
			buckets = append(buckets, nodeBucket{label: label})
		}
		buckets[position].nodes = append(buckets[position].nodes, node)
	}
	return buckets
}

func normalizedGroupType(value string) string {
	switch value {
	case model.GroupTypeURLTest, model.GroupTypeFallback, model.GroupTypeLoadBalance, model.GroupTypeSmart:
		return value
	default:
		return model.GroupTypeSelect
	}
}

// orderGroupNodes applies the smart quality order to dimension/custom/manual
// buckets for group types whose member order changes which outbound is picked
// (smart renders as fallback; fallback itself also chooses the first healthy
// member). Other group types keep the profile's normal sort.
func orderGroupNodes(nodes []model.Node, groupType string) []model.Node {
	if (groupType != model.GroupTypeSmart && groupType != model.GroupTypeFallback) || len(nodes) < 2 {
		return nodes
	}
	ordered := append([]model.Node(nil), nodes...)
	sortNodes(ordered, model.SortSmart)
	return ordered
}

func applyGroupType(group outputGroup, groupType string) outputGroup {
	if groupType == model.GroupTypeSmart {
		// Clash has no native smart type; a fallback group with smart-ordered
		// members gives the same "best first, next if dead" behaviour.
		group.Type = model.GroupTypeFallback
	} else {
		group.Type = groupType
	}
	switch groupType {
	case model.GroupTypeURLTest:
		group.URL = testURL
		group.Interval = 300
		group.Tolerance = 50
		group.Lazy = true
	case model.GroupTypeFallback, model.GroupTypeLoadBalance, model.GroupTypeSmart:
		group.URL = testURL
		group.Interval = 300
		group.Lazy = true
	}
	return group
}

// cleanManualTerms trims, de-duplicates and optionally case-folds a selector
// list so the same rule is stable no matter how a client spells it.
func cleanManualTerms(values []string, transform func(string) string) []string {
	out := make([]string, 0, len(values))
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if transform != nil {
			value = transform(value)
		}
		key := strings.ToLower(value)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, value)
	}
	return out
}

// NormalizeManualGroup trims and de-duplicates a manual group's selector
// specification. The service uses it before persisting so API responses and
// state files stay canonical.
func NormalizeManualGroup(group model.ManualGroup) model.ManualGroup {
	return normalizeManualGroup(group)
}

func normalizeManualGroup(group model.ManualGroup) model.ManualGroup {
	group.Name = strings.TrimSpace(group.Name)
	group.Type = strings.ToLower(strings.TrimSpace(group.Type))
	group.Pattern = strings.TrimSpace(group.Pattern)
	group.Keywords = cleanManualTerms(group.Keywords, nil)
	group.Exclude = cleanManualTerms(group.Exclude, nil)
	group.Regions = cleanManualTerms(group.Regions, strings.ToUpper)
	group.Protocols = cleanManualTerms(group.Protocols, strings.ToLower)
	group.SourceIDs = cleanManualTerms(group.SourceIDs, nil)
	group.IncludeNodes = cleanManualTerms(group.IncludeNodes, nil)
	group.ExcludeNodes = cleanManualTerms(group.ExcludeNodes, nil)
	return group
}

func manualGroupHasRules(group model.ManualGroup) bool {
	return len(group.Keywords) > 0 ||
		group.Pattern != "" ||
		len(group.Regions) > 0 ||
		len(group.Protocols) > 0 ||
		len(group.SourceIDs) > 0
}

type manualGroupMatcher struct {
	group     model.ManualGroup
	pattern   *regexp.Regexp
	regions   map[string]struct{}
	protocols map[string]struct{}
	sources   map[string]struct{}
	includes  map[string]struct{}
	excludes  map[string]struct{}
}

func newManualGroupMatcher(group model.ManualGroup) (*manualGroupMatcher, error) {
	matcher := &manualGroupMatcher{
		group:     group,
		regions:   make(map[string]struct{}, len(group.Regions)),
		protocols: make(map[string]struct{}, len(group.Protocols)),
		sources:   make(map[string]struct{}, len(group.SourceIDs)),
		includes:  make(map[string]struct{}, len(group.IncludeNodes)),
		excludes:  make(map[string]struct{}, len(group.ExcludeNodes)),
	}
	if group.Pattern != "" {
		pattern, err := regexp.Compile(group.Pattern)
		if err != nil {
			return nil, err
		}
		matcher.pattern = pattern
	}
	for _, code := range group.Regions {
		matcher.regions[strings.ToUpper(code)] = struct{}{}
	}
	for _, protocol := range group.Protocols {
		matcher.protocols[strings.ToLower(protocol)] = struct{}{}
	}
	for _, sourceID := range group.SourceIDs {
		matcher.sources[sourceID] = struct{}{}
	}
	for _, name := range group.IncludeNodes {
		matcher.includes[name] = struct{}{}
	}
	for _, name := range group.ExcludeNodes {
		matcher.excludes[name] = struct{}{}
	}
	return matcher, nil
}

func (matcher *manualGroupMatcher) matches(node model.Node) bool {
	if _, excluded := matcher.excludes[node.Name]; excluded {
		return false
	}
	// Explicit pins override keyword/rule exclusions but not the explicit
	// ExcludeNodes list above, matching the preview checkbox semantics.
	if _, pinned := matcher.includes[node.Name]; pinned {
		return true
	}
	lowerName := strings.ToLower(node.Name)
	for _, term := range matcher.group.Exclude {
		if strings.Contains(lowerName, strings.ToLower(term)) {
			return false
		}
	}
	if matcher.group.All {
		return true
	}
	if !manualGroupHasRules(matcher.group) {
		return false
	}
	if len(matcher.group.Keywords) > 0 {
		matched := false
		for _, keyword := range matcher.group.Keywords {
			if strings.Contains(lowerName, strings.ToLower(keyword)) {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	if matcher.pattern != nil && !matcher.pattern.MatchString(node.Name) {
		return false
	}
	if len(matcher.regions) > 0 {
		if _, ok := matcher.regions[strings.ToUpper(node.Country.Code)]; !ok {
			return false
		}
	}
	if len(matcher.protocols) > 0 {
		protocol, _ := node.Proxy["type"].(string)
		if _, ok := matcher.protocols[strings.ToLower(strings.TrimSpace(protocol))]; !ok {
			return false
		}
	}
	if len(matcher.sources) > 0 {
		if _, ok := matcher.sources[node.SourceID]; !ok {
			return false
		}
	}
	return true
}

func (matcher *manualGroupMatcher) missingIncludes(nodes []model.Node) int {
	if len(matcher.includes) == 0 {
		return 0
	}
	present := make(map[string]struct{}, len(nodes))
	for _, node := range nodes {
		present[node.Name] = struct{}{}
	}
	missing := 0
	for name := range matcher.includes {
		if _, ok := present[name]; !ok {
			missing++
		}
	}
	return missing
}

var protocolLabels = map[string]string{
	"ss":        "Shadowsocks",
	"ssr":       "ShadowsocksR",
	"vmess":     "VMess",
	"vless":     "VLESS",
	"trojan":    "Trojan",
	"hysteria":  "Hysteria",
	"hysteria2": "Hysteria2",
	"tuic":      "TUIC",
	"wireguard": "WireGuard",
	"socks5":    "SOCKS5",
	"http":      "HTTP",
	"snell":     "Snell",
	"mieru":     "Mieru",
	"anytls":    "AnyTLS",
}

func protocolGroupName(protocol string) string {
	label, ok := protocolLabels[protocol]
	if !ok {
		label = strings.ToUpper(protocol)
	}
	return "🧩 " + label
}

// uniqueGroupName sanitizes a group name and appends a numeric suffix when it
// collides with a node or an already generated group.
func uniqueGroupName(name string, used map[string]struct{}) string {
	name = sanitizeGroupName(name)
	if _, exists := used[name]; !exists {
		used[name] = struct{}{}
		return name
	}
	base := []rune(name)
	for i := 2; ; i++ {
		suffix := fmt.Sprintf(" %d", i)
		trimmed := base
		if len(trimmed)+utf8.RuneCountInString(suffix) > maxGroupNameRunes {
			trimmed = trimmed[:maxGroupNameRunes-utf8.RuneCountInString(suffix)]
		}
		candidate := string(trimmed) + suffix
		if _, exists := used[candidate]; !exists {
			used[candidate] = struct{}{}
			return candidate
		}
	}
}

// sanitizeGroupName removes characters that Clash rule syntax cannot express
// inside a group target and keeps names short enough for client menus.
func sanitizeGroupName(name string) string {
	name = strings.NewReplacer(",", " ", "\r", " ", "\n", " ").Replace(strings.TrimSpace(name))
	name = strings.Join(strings.Fields(name), " ")
	if name == "" {
		name = "未命名分组"
	}
	if utf8.RuneCountInString(name) > maxGroupNameRunes {
		name = string([]rune(name)[:maxGroupNameRunes])
	}
	return name
}

func buildRules(profile model.Profile, hasNodes bool, udpGroup string) []string {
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
	// QUIC/HTTP3 runs on UDP and therefore cannot use a node that only carries
	// TCP. Send it to the UDP-capable group so the browser keeps HTTP/3 when
	// possible; when no node declares UDP support, reject it so the browser
	// falls back to TCP instead of waiting on a black-holed QUIC handshake.
	// A profile without any proxy node keeps QUIC on DIRECT.
	quicTarget := "REJECT"
	switch {
	case !hasNodes:
		quicTarget = "DIRECT"
	case udpGroup != "":
		quicTarget = udpGroup
	}
	for _, port := range []string{"443", "8443"} {
		custom = append(custom, fmt.Sprintf("AND,((NETWORK,udp),(DST-PORT,%s)),%s", port, quicTarget))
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

// udpOnlyProtocols cannot fall back to TCP: their carrier is UDP itself.
var udpOnlyProtocols = map[string]struct{}{
	"hysteria":  {},
	"hysteria2": {},
	"tuic":      {},
	"wireguard": {},
}

// nodeSupportsUDP reports whether the outbound can carry UDP. Subscriptions
// declare it with `udp: true`; UDP-only protocols are always capable even when
// the flag is omitted.
func nodeSupportsUDP(node model.Node) bool {
	protocol, _ := node.Proxy["type"].(string)
	if _, ok := udpOnlyProtocols[strings.ToLower(strings.TrimSpace(protocol))]; ok {
		return true
	}
	udp, ok := node.Proxy["udp"].(bool)
	return ok && udp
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
		if mode == model.SortSmart {
			si, sj := nodes[i].Health.SmartScore(), nodes[j].Health.SmartScore()
			if si != sj {
				return si < sj
			}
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
	// GroupMode is deprecated but still accepted from old clients and state
	// files. Validate it before NormalizeGrouping rewrites it into a derived
	// label, otherwise an unknown value would silently become "global".
	if profile.GroupBy == nil {
		switch profile.GroupMode {
		case "", model.GroupRegion, model.GroupRegionAuto, model.GroupGlobal:
		default:
			return errors.New("分组方式必须是 region、region_auto、global，或改用 group_by 指定分类维度")
		}
	}
	profile.NormalizeGrouping()
	switch profile.GroupType {
	case model.GroupTypeSelect, model.GroupTypeURLTest, model.GroupTypeFallback, model.GroupTypeLoadBalance, model.GroupTypeSmart:
	default:
		return errors.New("组内策略必须是 select、url-test、fallback、load-balance 或 smart")
	}
	for _, dimension := range profile.GroupBy {
		switch dimension {
		case model.GroupByRegion, model.GroupBySource, model.GroupByProtocol:
		default:
			return fmt.Errorf("不支持的分类维度 %q，必须是 region、source 或 protocol", dimension)
		}
	}
	if len(profile.CustomGroups) > maxCustomGroups {
		return fmt.Errorf("自定义分组不能超过 %d 个", maxCustomGroups)
	}
	customNames := make(map[string]struct{}, len(profile.CustomGroups))
	for _, custom := range profile.CustomGroups {
		name := strings.TrimSpace(custom.Name)
		pattern := strings.TrimSpace(custom.Pattern)
		if name == "" {
			return errors.New("自定义分组名称不能为空")
		}
		if utf8.RuneCountInString(name) > 40 {
			return fmt.Errorf("自定义分组名称「%s」不能超过 40 个字符", name)
		}
		if strings.ContainsAny(name, ",\r\n") {
			return fmt.Errorf("自定义分组名称「%s」不能包含逗号或换行", name)
		}
		if _, reserved := reservedGroupNames[name]; reserved {
			return fmt.Errorf("自定义分组名称「%s」与内置或地区组重名", name)
		}
		if _, exists := customNames[name]; exists {
			return fmt.Errorf("自定义分组名称「%s」重复", name)
		}
		customNames[name] = struct{}{}
		if pattern == "" {
			return fmt.Errorf("自定义分组「%s」的正则不能为空", name)
		}
		if _, err := regexp.Compile(pattern); err != nil {
			return fmt.Errorf("自定义分组「%s」的正则无效: %w", name, err)
		}
	}
	switch profile.Sort {
	case "", model.SortLatency, model.SortName, model.SortSmart:
	default:
		return errors.New("排序方式必须是 latency、name 或 smart")
	}
	if len(profile.ManualGroups) > maxManualGroups {
		return fmt.Errorf("手动分组不能超过 %d 个", maxManualGroups)
	}
	manualNames := make(map[string]struct{}, len(profile.ManualGroups))
	for _, raw := range profile.ManualGroups {
		manual := normalizeManualGroup(raw)
		name := manual.Name
		if name == "" {
			return errors.New("手动分组名称不能为空")
		}
		if utf8.RuneCountInString(name) > 40 {
			return fmt.Errorf("手动分组名称「%s」不能超过 40 个字符", name)
		}
		if strings.ContainsAny(name, ",\r\n") {
			return fmt.Errorf("手动分组名称「%s」不能包含逗号或换行", name)
		}
		if _, reserved := reservedGroupNames[name]; reserved {
			return fmt.Errorf("手动分组名称「%s」与内置或地区组重名", name)
		}
		if _, exists := customNames[name]; exists {
			return fmt.Errorf("手动分组名称「%s」与自定义分组重名", name)
		}
		if _, exists := manualNames[name]; exists {
			return fmt.Errorf("手动分组名称「%s」重复", name)
		}
		manualNames[name] = struct{}{}
		switch manual.Type {
		case "", model.GroupTypeSelect, model.GroupTypeURLTest, model.GroupTypeFallback, model.GroupTypeLoadBalance, model.GroupTypeSmart:
		default:
			return fmt.Errorf("手动分组「%s」的策略必须是 select、url-test、fallback、load-balance 或 smart", name)
		}
		if !manual.All && !manualGroupHasRules(manual) && len(manual.IncludeNodes) == 0 {
			return fmt.Errorf("手动分组「%s」至少需要一条匹配规则或指定节点", name)
		}
		if manual.Pattern != "" {
			if _, err := regexp.Compile(manual.Pattern); err != nil {
				return fmt.Errorf("手动分组「%s」的正则无效: %w", name, err)
			}
		}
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
		// Domain-based domestic matching runs before the IP database: GeoIP
		// regularly classifies Chinese CDN / anycast addresses as overseas
		// (for example NetActuate or Akamai edges used by domestic apps), and
		// proxying those through a nearby region is both slow and unnecessary.
		"GEOSITE,cn,DIRECT",
		"GEOIP,CN,DIRECT",
	}
}

// DefaultRules returns a copy of the built-in rule list for the UI.
func DefaultRules() []string {
	return append(defaultRuleBase(), "MATCH,"+groupMain)
}
