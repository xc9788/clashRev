// Package parser turns an upstream subscription body into Clash proxy maps.
package parser

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

// MaxProxies bounds memory use from a malicious or broken subscription.
const MaxProxies = 10000

// Result contains accepted proxies and non-fatal diagnostics.
type Result struct {
	Proxies     []map[string]any
	ProxyGroups []map[string]any
	Skipped     int
	Warnings    []string
}

type clashDocument struct {
	Proxies        []map[string]any `yaml:"proxies"`
	ProxyGroups    []map[string]any `yaml:"proxy-groups"`
	ProxyProviders map[string]any   `yaml:"proxy-providers"`
}

// Parse accepts a Clash YAML document, including a base64-wrapped one. Invalid
// individual proxies are skipped; if none remain the subscription is rejected
// so a bad fetch never replaces the last known good snapshot.
func Parse(body []byte) (*Result, error) {
	body = bytes.TrimSpace(bytes.TrimPrefix(body, []byte{0xef, 0xbb, 0xbf}))
	if len(body) == 0 {
		return nil, errors.New("订阅内容为空")
	}
	if looksLikeHTML(body) {
		return nil, errors.New("上游返回了 HTML 页面而不是 Clash 配置（可能是登录页或错误页）")
	}

	proxies, proxyGroups, err := decodeDocument(body)
	if err != nil {
		decoded, decErr := decodeBase64Body(body)
		if decErr == nil && len(decoded) > 0 {
			proxies, proxyGroups, err = decodeDocument(decoded)
			if err != nil && looksLikeURIList(decoded) {
				return nil, errors.New("检测到 base64 节点列表，但当前版本仅支持 Clash YAML；请使用机场提供的 Clash 订阅")
			}
		}
	}
	if err != nil {
		if looksLikeURIList(body) {
			return nil, errors.New("检测到明文节点链接列表，但当前版本仅支持 Clash YAML；请使用机场提供的 Clash 订阅")
		}
		return nil, fmt.Errorf("解析 Clash YAML 失败: %w", err)
	}

	result := &Result{}
	result.ProxyGroups = cloneMaps(proxyGroups)
	for _, raw := range proxies {
		proxy, reason := normalizeProxy(raw)
		if reason != "" {
			result.Skipped++
			if len(result.Warnings) < 8 {
				result.Warnings = append(result.Warnings, reason)
			}
			continue
		}
		result.Proxies = append(result.Proxies, proxy)
		if len(result.Proxies) >= MaxProxies {
			result.Warnings = append(result.Warnings, fmt.Sprintf("节点数量达到 %d 上限，其余节点已忽略", MaxProxies))
			break
		}
	}
	if len(result.Proxies) == 0 {
		if result.Skipped > 0 {
			return nil, errors.New("订阅中没有有效的代理节点（可能使用了暂不支持的协议或字段）")
		}
		return nil, errors.New("订阅中没有 proxies 节点")
	}
	return result, nil
}

func decodeDocument(body []byte) ([]map[string]any, []map[string]any, error) {
	var doc clashDocument
	if err := yaml.Unmarshal(body, &doc); err != nil {
		return nil, nil, err
	}
	if len(doc.Proxies) == 0 && len(doc.ProxyProviders) > 0 {
		return nil, nil, errors.New("该订阅只包含 proxy-providers，没有内联 proxies；暂不支持 provider 格式")
	}
	return doc.Proxies, doc.ProxyGroups, nil
}

func decodeProxies(body []byte) ([]map[string]any, error) {
	proxies, _, err := decodeDocument(body)
	return proxies, err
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
		copyValue := make(map[string]any, len(value))
		for key, item := range value {
			copyValue[key] = item
		}
		out = append(out, copyValue)
	}
	return out
}

func normalizeProxy(raw map[string]any) (map[string]any, string) {
	if raw == nil {
		return nil, "忽略空节点"
	}
	name := stringValue(raw["name"])
	typ := strings.ToLower(strings.TrimSpace(stringValue(raw["type"])))
	server := strings.TrimSpace(stringValue(raw["server"]))
	if name == "" || typ == "" || server == "" {
		return nil, "忽略缺少 name/type/server 的节点"
	}
	port, ok := intValue(raw["port"])
	if !ok || port < 1 || port > 65535 {
		return nil, fmt.Sprintf("忽略端口无效的节点 %q", clip(name, 40))
	}
	if strings.ContainsAny(server, "\r\n\x00") {
		return nil, fmt.Sprintf("忽略服务器地址非法的节点 %q", clip(name, 40))
	}
	// net.JoinHostPort is only used for validation; it accepts bare IPv6 as
	// well as hostnames.
	if _, _, err := net.SplitHostPort(net.JoinHostPort(server, strconv.Itoa(port))); err != nil {
		return nil, fmt.Sprintf("忽略服务器地址非法的节点 %q", clip(name, 40))
	}

	proxy := make(map[string]any, len(raw))
	for k, v := range raw {
		if !isSafeMapKey(k) {
			continue
		}
		proxy[k] = v
	}
	proxy["name"] = cleanName(name)
	proxy["type"] = typ
	proxy["server"] = server
	proxy["port"] = port
	return proxy, ""
}

func cleanName(name string) string {
	name = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == '\t' || unicode.IsControl(r) {
			return ' '
		}
		return r
	}, name)
	name = strings.Join(strings.Fields(name), " ")
	name = strings.TrimSpace(name)
	if utf8.RuneCountInString(name) > 80 {
		r := []rune(name)
		name = string(r[:80])
	}
	return name
}

func stringValue(v any) string {
	switch value := v.(type) {
	case string:
		return value
	case fmt.Stringer:
		return value.String()
	default:
		return ""
	}
}

func intValue(v any) (int, bool) {
	switch value := v.(type) {
	case int:
		return value, true
	case int64:
		return int(value), true
	case uint64:
		if value > 1<<31 {
			return 0, false
		}
		return int(value), true
	case float64:
		if value != float64(int(value)) {
			return 0, false
		}
		return int(value), true
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(value))
		return n, err == nil
	default:
		return 0, false
	}
}

func isSafeMapKey(key string) bool {
	if key == "" || strings.ContainsAny(key, "\x00\r\n") {
		return false
	}
	return true
}

func decodeBase64Body(body []byte) ([]byte, error) {
	compact := make([]byte, 0, len(body))
	for _, r := range body {
		if r == '\n' || r == '\r' || r == ' ' || r == '\t' {
			continue
		}
		compact = append(compact, r)
	}
	if len(compact) < 8 {
		return nil, errors.New("too short")
	}
	encodings := []*base64.Encoding{
		base64.StdEncoding,
		base64.RawStdEncoding,
		base64.URLEncoding,
		base64.RawURLEncoding,
	}
	for _, enc := range encodings {
		decoded, err := enc.DecodeString(string(compact))
		if err == nil && len(decoded) > 0 {
			return decoded, nil
		}
	}
	return nil, errors.New("not base64")
}

func looksLikeHTML(body []byte) bool {
	head := strings.ToLower(string(body[:min(len(body), 512)]))
	return strings.Contains(head, "<!doctype html") || strings.Contains(head, "<html")
}

func looksLikeURIList(body []byte) bool {
	head := strings.TrimSpace(string(body[:min(len(body), 2048)]))
	for _, prefix := range []string{"ss://", "vmess://", "vless://", "trojan://", "hysteria2://", "hysteria://", "tuic://", "socks5://", "http://"} {
		if strings.HasPrefix(strings.ToLower(head), prefix) {
			return true
		}
	}
	return false
}

func clip(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
