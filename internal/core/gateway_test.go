package core

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const gatewaySampleConfig = `
proxies:
  - {name: n1, type: ss, server: 1.2.3.4, port: 443, cipher: aes-128-gcm, password: secret}
proxy-groups:
  - {name: G, type: select, proxies: [n1]}
rules:
  - MATCH,G
`

func assertStringList(t *testing.T, value any, want []string) {
	t.Helper()
	got, ok := value.([]any)
	if !ok {
		t.Fatalf("value = %#v, want []any", value)
	}
	if len(got) != len(want) {
		t.Fatalf("value = %#v, want %#v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("value[%d] = %v, want %v", i, got[i], want[i])
		}
	}
}

func testManager(t *testing.T, enabled bool) *Manager {
	t.Helper()
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
	m, err := New(Options{
		Enabled:           true,
		DataDir:           t.TempDir(),
		InternalPort:      18786,
		GatewayEnabled:    enabled,
		GatewayTProxyPort: 18785,
		GatewayDNSPort:    1053,
	}, logger)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return m
}

func TestGatewayConfigEnablesTPROXY(t *testing.T) {
	m := testManager(t, true)
	if _, err := m.writeConfig([]byte(gatewaySampleConfig)); err != nil {
		t.Fatalf("writeConfig: %v", err)
	}
	raw, err := os.ReadFile(m.configPath)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	var cfg map[string]any
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if out := os.Getenv("CLASHREV_TEST_CONFIG_OUT"); out != "" {
		if err := os.WriteFile(out, raw, 0o600); err != nil {
			t.Fatalf("write config snapshot: %v", err)
		}
	}
	if got := cfg["mixed-port"]; got != 0 {
		t.Fatalf("mixed-port = %v, want 0", got)
	}
	if got := cfg["tproxy-port"]; got != 18785 {
		t.Fatalf("tproxy-port = %v, want 18785", got)
	}
	if got := cfg["allow-lan"]; got != true {
		t.Fatalf("allow-lan = %v, want true", got)
	}
	if got := cfg["bind-address"]; got != "0.0.0.0" {
		t.Fatalf("bind-address = %v, want 0.0.0.0", got)
	}
	listeners, _ := cfg["listeners"].([]any)
	if len(listeners) != 1 {
		t.Fatalf("listeners = %v, want one internal mixed listener", cfg["listeners"])
	}
	listener, _ := listeners[0].(map[string]any)
	if listener["listen"] != "127.0.0.1" || listener["port"] != 18786 {
		t.Fatalf("internal listener = %v", listener)
	}
	dns, _ := cfg["dns"].(map[string]any)
	if dns["listen"] != "0.0.0.0:1053" {
		t.Fatalf("dns.listen = %v", dns["listen"])
	}
	if dns["enhanced-mode"] != "fake-ip" {
		t.Fatalf("dns.enhanced-mode = %v", dns["enhanced-mode"])
	}
	if dns["respect-rules"] != true {
		t.Fatalf("dns.respect-rules = %v, want true", dns["respect-rules"])
	}
	assertStringList(t, dns["default-nameserver"], []string{"223.5.5.5", "119.29.29.29"})
	assertStringList(t, dns["nameserver"], []string{"https://dns.alidns.com/dns-query", "https://doh.pub/dns-query"})
	assertStringList(t, dns["proxy-server-nameserver"], []string{"https://dns.alidns.com/dns-query", "https://doh.pub/dns-query"})
	assertStringList(t, dns["fallback"], []string{"https://dns.google/dns-query", "https://cloudflare-dns.com/dns-query"})
	tun, _ := cfg["tun"].(map[string]any)
	if tun["enable"] != false {
		t.Fatalf("tun.enable = %v, want false", tun["enable"])
	}
}

func TestGatewayConfigDisabledKeepsLoopback(t *testing.T) {
	m := testManager(t, false)
	if _, err := m.writeConfig([]byte(gatewaySampleConfig)); err != nil {
		t.Fatalf("writeConfig: %v", err)
	}
	raw, err := os.ReadFile(m.configPath)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	var cfg map[string]any
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if cfg["mixed-port"] != 18786 || cfg["tproxy-port"] != 0 || cfg["allow-lan"] != false || cfg["bind-address"] != "127.0.0.1" {
		t.Fatalf("unexpected disabled gateway config: %v", cfg)
	}
	if _, exists := cfg["listeners"]; exists {
		t.Fatalf("listeners should be removed when gateway is off")
	}
	if _, exists := cfg["dns"]; exists {
		t.Fatalf("dns should be removed when gateway is off")
	}
}

func TestConnectionsParsesController(t *testing.T) {
	payload := map[string]any{
		"connections": []any{
			map[string]any{
				"id": "abc",
				"metadata": map[string]any{
					"network":         "tcp",
					"type":            "Tun",
					"sourceIP":        "192.168.2.23",
					"destinationIP":   "1.1.1.1",
					"destinationPort": "443",
					"host":            "example.com",
				},
				"upload":   12,
				"download": 34,
				"start":    "2026-01-02T03:04:05Z",
				"chains":   []string{"G", "n1"},
				"rule":     "Match",
			},
		},
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/connections" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer test-secret" {
			t.Errorf("unexpected auth %q", r.Header.Get("Authorization"))
		}
		_ = json.NewEncoder(w).Encode(payload)
	}))
	defer server.Close()

	m := testManager(t, true)
	m.controller = strings.TrimPrefix(server.URL, "http://")
	m.secret = "test-secret"
	conns, err := m.Connections(context.Background())
	if err != nil {
		t.Fatalf("Connections: %v", err)
	}
	if len(conns) != 1 {
		t.Fatalf("connections = %d, want 1", len(conns))
	}
	if conns[0].Metadata.SourceIP != "192.168.2.23" || conns[0].Metadata.Host != "example.com" {
		t.Fatalf("unexpected connection: %+v", conns[0])
	}
	if conns[0].Upload != 12 || conns[0].Download != 34 {
		t.Fatalf("unexpected traffic: %+v", conns[0])
	}
}

func TestGatewayConfigEnablesTUN(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
	m, err := New(Options{
		Enabled:           true,
		DataDir:           t.TempDir(),
		InternalPort:      18786,
		GatewayEnabled:    true,
		GatewayMode:       "tun",
		GatewayTProxyPort: 18785,
		GatewayDNSPort:    1053,
		GatewayTUNDevice:  "clashrev0",
		GatewayTUNStack:   "mixed",
	}, logger)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := m.writeConfig([]byte(gatewaySampleConfig)); err != nil {
		t.Fatalf("writeConfig: %v", err)
	}
	raw, err := os.ReadFile(m.configPath)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	var cfg map[string]any
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	tun, _ := cfg["tun"].(map[string]any)
	if tun["enable"] != true {
		t.Fatalf("tun.enable = %v, want true", tun["enable"])
	}
	if tun["device"] != "clashrev0" || tun["stack"] != "mixed" {
		t.Fatalf("unexpected tun config: %v", tun)
	}
	if tun["auto-route"] != true {
		t.Fatalf("tun.auto-route = %v, want true", tun["auto-route"])
	}
	if cfg["tproxy-port"] != 0 {
		t.Fatalf("tproxy-port = %v, want 0 in TUN mode", cfg["tproxy-port"])
	}
	if cfg["allow-lan"] != true || cfg["bind-address"] != "0.0.0.0" {
		t.Fatalf("unexpected lan config: %v", cfg)
	}
	if cfg["dns"] == nil {
		t.Fatal("dns config missing in TUN mode")
	}
	if out := os.Getenv("CLASHREV_TEST_TUN_CONFIG_OUT"); out != "" {
		if err := os.WriteFile(out, raw, 0o600); err != nil {
			t.Fatalf("write TUN config snapshot: %v", err)
		}
	}
}
