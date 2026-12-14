package core

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// SetGateway switches transparent gateway mode and reapplies the current
// profile. It is safe to call when no profile has been applied yet.
func (m *Manager) SetGateway(ctx context.Context, enabled bool, mode, ip string, tproxyPort, dnsPort int, tunDevice, tunStack string) error {
	if tproxyPort < 1 || tproxyPort > 65535 {
		tproxyPort = 18785
	}
	if dnsPort < 1 || dnsPort > 65535 {
		dnsPort = 1053
	}
	m.gatewayMu.Lock()
	m.gatewayEnabled = enabled
	m.gatewayMode = normalizeGatewayMode(mode)
	m.gatewayIP = strings.TrimSpace(ip)
	m.gatewayTProxyPort = tproxyPort
	m.gatewayDNSPort = dnsPort
	m.gatewayTUNDevice = strings.TrimSpace(tunDevice)
	m.gatewayTUNStack = normalizeTUNStack(tunStack)
	m.gatewayMu.Unlock()
	return m.Reapply(ctx)
}

// Reapply re-renders the last applied profile with the current gateway
// settings. It is a no-op before the first successful Apply.
func (m *Manager) Reapply(ctx context.Context) error {
	m.mu.RLock()
	raw := append([]byte(nil), m.lastRaw...)
	profile := m.lastName
	names := cloneNames(m.names)
	m.mu.RUnlock()
	if len(raw) == 0 {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return m.Apply(ctx, raw, profile, names)
}

func (m *Manager) gatewaySettings() (bool, string, int, int, string, string) {
	m.gatewayMu.RLock()
	defer m.gatewayMu.RUnlock()
	tproxyPort := m.gatewayTProxyPort
	if tproxyPort < 1 || tproxyPort > 65535 {
		tproxyPort = 18785
	}
	dnsPort := m.gatewayDNSPort
	if dnsPort < 1 || dnsPort > 65535 {
		dnsPort = 1053
	}
	mode := normalizeGatewayMode(m.gatewayMode)
	tunDevice := strings.TrimSpace(m.gatewayTUNDevice)
	if tunDevice == "" {
		tunDevice = "clashrev0"
	}
	return m.gatewayEnabled, mode, tproxyPort, dnsPort, tunDevice, normalizeTUNStack(m.gatewayTUNStack)
}

func normalizeGatewayMode(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "tun":
		return "tun"
	default:
		return "tproxy"
	}
}

func normalizeTUNStack(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "gvisor", "system":
		return strings.ToLower(strings.TrimSpace(value))
	default:
		return "mixed"
	}
}

// GatewayIP returns the configured LAN address (empty means auto-detect).
func (m *Manager) GatewayIP() string {
	m.gatewayMu.RLock()
	defer m.gatewayMu.RUnlock()
	return m.gatewayIP
}

func gatewayDNSConfig(port int) map[string]any {
	// Use domestic DoH for primary resolution and for proxy server hostnames.
	// proxy-server-nameserver keeps node domains (many subscriptions use
	// domain-based servers) on a fast, local resolver instead of going through
	// the foreign fallback path, which can be slow or polluted on mainland
	// networks. Foreign names are resolved by DoH as well; respect-rules lets
	// those DoH connections follow the profile's proxy rules instead of timing
	// out on a direct connection, while proxy-server-nameserver prevents a
	// resolution loop.
	domesticDoH := []string{
		"https://dns.alidns.com/dns-query",
		"https://doh.pub/dns-query",
	}
	foreignDoH := []string{
		"https://dns.google/dns-query",
		"https://cloudflare-dns.com/dns-query",
	}
	return map[string]any{
		"enable":        true,
		"listen":        fmt.Sprintf("0.0.0.0:%d", port),
		"ipv6":          false,
		"enhanced-mode": "fake-ip",
		"fake-ip-range": "198.18.0.1/16",
		// default-nameserver only bootstraps the DoH hostnames above, so it
		// must stay on plain IP resolvers.
		"default-nameserver":      []string{"223.5.5.5", "119.29.29.29"},
		"nameserver":              append([]string(nil), domesticDoH...),
		"proxy-server-nameserver": append([]string(nil), domesticDoH...),
		"fallback":                foreignDoH,
		"respect-rules":           true,
		"fallback-filter": map[string]any{
			"geoip":      true,
			"geoip-code": "CN",
		},
		"fake-ip-filter": []string{
			"*.lan",
			"*.local",
			"*.localdomain",
			"*.home.arpa",
			"*.internal",
			"localhost",
		},
	}
}

// snifferConfig recovers the destination domain from TLS/HTTP/QUIC so domain
// rules and the forwarding log still work when a client bypasses ClashRev DNS
// (DoH/DoT, a hardcoded IP, or a downstream router answering from its own
// cache). override-destination stays false: the sniffed host only feeds rule
// matching and logs, it never rewrites where the connection actually goes.
func snifferConfig() map[string]any {
	return map[string]any{
		"enable":               true,
		"force-dns-mapping":    true,
		"parse-pure-ip":        true,
		"override-destination": false,
		"sniff": map[string]any{
			"HTTP": map[string]any{"ports": []int{80, 8080, 8880, 2052, 2082, 2086, 2095}},
			"TLS":  map[string]any{"ports": []int{443, 8443}},
			"QUIC": map[string]any{"ports": []int{443, 8443}},
		},
	}
}

// Connection is one live mihomo connection. The fields mirror the controller's
// /connections payload; only the subset used by the traffic monitor is kept.
type Connection struct {
	ID       string             `json:"id"`
	Metadata ConnectionMetadata `json:"metadata"`
	Upload   int64              `json:"upload"`
	Download int64              `json:"download"`
	Start    time.Time          `json:"start"`
	Chains   []string           `json:"chains"`
	Rule     string             `json:"rule"`
	RuleType string             `json:"ruleType"`
}

// ConnectionMetadata describes the source and destination of a connection.
type ConnectionMetadata struct {
	Network         string `json:"network"`
	Type            string `json:"type"`
	SourceIP        string `json:"sourceIP"`
	DestinationIP   string `json:"destinationIP"`
	SourcePort      string `json:"sourcePort"`
	DestinationPort string `json:"destinationPort"`
	Host            string `json:"host"`
	DNSMode         string `json:"dnsMode"`
	ProcessPath     string `json:"processPath"`
}

// Connections returns the kernel's active connection list. Transparent traffic
// is included here; the explicit 18787 gateway's loopback connections are
// filtered by the caller.
func (m *Manager) Connections(ctx context.Context) ([]Connection, error) {
	raw, err := m.controllerJSON(ctx, http.MethodGet, "/connections", nil)
	if err != nil {
		return nil, err
	}
	var payload struct {
		Connections []Connection `json:"connections"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, fmt.Errorf("解析 mihomo 连接列表失败: %w", err)
	}
	return payload.Connections, nil
}
