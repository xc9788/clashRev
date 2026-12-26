package parser

import (
	"encoding/base64"
	"strings"
	"testing"
)

const sampleYAML = `
mixed-port: 7890
proxies:
  - name: "🇭🇰 香港 01"
    type: socks5
    server: 127.0.0.1
    port: 1080
  - name: "no port"
    type: vmess
    server: example.com
  - name: "🇯🇵 日本 01"
    type: vmess
    server: jp.example.com
    port: "443"
    uuid: 11111111-1111-1111-1111-111111111111
`

func TestParseYAML(t *testing.T) {
	result, err := Parse([]byte(sampleYAML))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if len(result.Proxies) != 2 {
		t.Fatalf("got %d proxies, want 2", len(result.Proxies))
	}
	if result.Skipped != 1 {
		t.Fatalf("Skipped = %d, want 1", result.Skipped)
	}
	if port, ok := result.Proxies[1]["port"].(int); !ok || port != 443 {
		t.Fatalf("string port was not normalized: %#v", result.Proxies[1]["port"])
	}
}

func TestParsePreservesProxyGroups(t *testing.T) {
	result, err := Parse([]byte(`proxies:
  - name: node-a
    type: ss
    server: example.com
    port: 443
proxy-groups:
  - name: 原机场选择
    type: select
    proxies: [node-a]
    filter: "香港"
`))
	if err != nil {
		t.Fatal(err)
	}
	if len(result.ProxyGroups) != 1 || result.ProxyGroups[0]["name"] != "原机场选择" {
		t.Fatalf("proxy groups were not preserved: %#v", result.ProxyGroups)
	}
	if result.ProxyGroups[0]["filter"] != "香港" {
		t.Fatalf("unknown upstream group fields were lost: %#v", result.ProxyGroups[0])
	}
}

func TestParseBase64WrappedYAML(t *testing.T) {
	encoded := base64.StdEncoding.EncodeToString([]byte(sampleYAML))
	result, err := Parse([]byte(encoded))
	if err != nil {
		t.Fatalf("Parse base64: %v", err)
	}
	if len(result.Proxies) != 2 {
		t.Fatalf("got %d proxies", len(result.Proxies))
	}
}

func TestParseRejectsHTML(t *testing.T) {
	_, err := Parse([]byte("<!doctype html><html><body>login</body></html>"))
	if err == nil || !strings.Contains(err.Error(), "HTML") {
		t.Fatalf("expected HTML error, got %v", err)
	}
}

func TestParseRejectsURIList(t *testing.T) {
	_, err := Parse([]byte("ss://YWVzLTI1Ni1nY206cGFzcw==@example.com:443#node\nvmess://abc"))
	if err == nil || !strings.Contains(err.Error(), "YAML") {
		t.Fatalf("expected YAML-only error, got %v", err)
	}
}

func TestParseRejectsProvidersOnly(t *testing.T) {
	_, err := Parse([]byte("proxy-providers:\n  demo:\n    type: http\n    url: https://example.com\n"))
	if err == nil || !strings.Contains(err.Error(), "provider") {
		t.Fatalf("expected provider error, got %v", err)
	}
}

func TestParseRejectsAllInvalid(t *testing.T) {
	_, err := Parse([]byte("proxies:\n  - name: broken\n    type: ss\n    server: ''\n    port: 0\n"))
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestParseBOMAndCRLF(t *testing.T) {
	body := append([]byte{0xef, 0xbb, 0xbf}, []byte(strings.ReplaceAll(sampleYAML, "\n", "\r\n"))...)
	result, err := Parse(body)
	if err != nil || len(result.Proxies) != 2 {
		t.Fatalf("Parse with BOM: n=%d err=%v", len(result.Proxies), err)
	}
}
