package netgate

import (
	"net"
	"strings"
	"testing"
)

func TestRenderNFTContainsGatewayRules(t *testing.T) {
	script := RenderNFT(RuleConfig{
		Interface:  "br-lan",
		IP:         "192.168.10.2",
		CIDR:       "192.168.10.0/24",
		TProxyPort: 18785,
		DNSPort:    1053,
	})
	for _, want := range []string{
		"table ip clashrev",
		`iifname "br-lan" ip daddr 192.168.10.2 return`,
		`iifname "br-lan" meta l4proto { tcp, udp } th dport 53 return`,
		`iifname "br-lan" meta l4proto { tcp, udp } tproxy to :18785 meta mark set 0x1 accept`,
		`iifname "br-lan" meta l4proto { tcp, udp } th dport 53 redirect to :1053`,
		`iifname "br-lan" ip daddr != { 10.0.0.0/8`,
		"masquerade",
		"policy accept",
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("script missing %q:\n%s", want, script)
		}
	}
}

func TestRenderNFTSkipsPrivateDestinations(t *testing.T) {
	script := RenderNFT(RuleConfig{Interface: "lan0", IP: "10.0.0.1"})
	for _, cidr := range []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "127.0.0.0/8", "224.0.0.0/4"} {
		if !strings.Contains(script, cidr) {
			t.Fatalf("private destination %s missing:\n%s", cidr, script)
		}
	}
	if !strings.Contains(script, "tproxy to :18785") {
		t.Fatalf("default tproxy port missing:\n%s", script)
	}
	if !strings.Contains(script, "redirect to :1053") {
		t.Fatalf("default dns port missing:\n%s", script)
	}
}

func TestNormalizeFirewall(t *testing.T) {
	cases := map[string]string{
		"":           FirewallNFTables,
		"auto":       FirewallNFTables,
		"nftables":   FirewallNFTables,
		"off":        FirewallOff,
		"none":       FirewallOff,
		"disabled":   FirewallOff,
		"unexpected": FirewallNFTables,
	}
	for input, want := range cases {
		if got := normalizeFirewall(input); got != want {
			t.Fatalf("normalizeFirewall(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestFirewallOffDoesNotRequirePrivileges(t *testing.T) {
	m := New(Options{Enabled: true, Firewall: FirewallOff}, nil)
	if err := m.Start(nil); err != nil {
		t.Fatalf("Start: %v", err)
	}
	status := m.Status()
	if status.Running {
		t.Fatalf("Running = true with firewall off: %+v", status)
	}
	if status.IP == "" || status.Error == "" {
		t.Fatalf("expected resolved IP and explanatory error: %+v", status)
	}
	m.Stop()
}

func TestRenderTUNNFTSkipsTPROXY(t *testing.T) {
	script := RenderNFT(RuleConfig{
		Mode: "tun", Interface: "eth0", IP: "172.16.8.240", DNSPort: 1053,
		TUNDevice: "clashrev0",
	})
	if strings.Contains(script, "tproxy") {
		t.Fatalf("TUN mode must not install tproxy rules:\n%s", script)
	}
	for _, want := range []string{"dns_redirect", "redirect to :1053", "masquerade", "table ip clashrev"} {
		if !strings.Contains(script, want) {
			t.Fatalf("TUN script missing %q:\n%s", want, script)
		}
	}
}

// Forwarded client traffic enters the TUN device, so masquerading it would
// rewrite every source address to the TUN address (198.18.0.1) and make the
// forwarding log useless. Only non-TUN egress may be translated.
func TestRenderTUNNFTPreservesClientSource(t *testing.T) {
	script := RenderNFT(RuleConfig{
		Mode: "tun", Interface: "eth0", IP: "172.16.8.240", DNSPort: 1053,
		TUNDevice: "clashrev0",
	})
	if !strings.Contains(script, `oifname != "clashrev0" ip daddr != {`) {
		t.Fatalf("TUN postrouting must skip the TUN device:\n%s", script)
	}
	if strings.Contains(script, `iifname "eth0" ip daddr != {`) {
		t.Fatalf("TUN mode must not masquerade forwarded traffic by ingress interface:\n%s", script)
	}
	// The host still needs NAT when it dials upstream itself.
	if strings.Contains(script, "ip saddr 172.16.8.240") {
		t.Fatalf("host source rule is covered by the oifname rule and must not be duplicated:\n%s", script)
	}
}

func TestRenderTUNNFTDefaultsDeviceName(t *testing.T) {
	script := RenderNFT(RuleConfig{Mode: "tun", Interface: "eth0", DNSPort: 1053})
	if !strings.Contains(script, `oifname != "clashrev0"`) {
		t.Fatalf("empty TUN device should default to clashrev0:\n%s", script)
	}
}

func TestRenderNFTRejectsQUICBeforeTPROXY(t *testing.T) {
	script := RenderNFT(RuleConfig{Interface: "eth0", IP: "172.16.8.240", BlockQUIC: true})
	reject := `iifname "eth0" meta l4proto udp th dport 443 reject`
	if !strings.Contains(script, reject) {
		t.Fatalf("QUIC must be rejected when BlockQUIC is set:\n%s", script)
	}
	// The reject must run before TPROXY, otherwise QUIC is delivered to the
	// kernel and black-holes instead of falling back to TCP.
	rejectAt := strings.Index(script, reject)
	tproxyAt := strings.Index(script, "tproxy to :18785")
	if rejectAt < 0 || tproxyAt < 0 || rejectAt > tproxyAt {
		t.Fatalf("QUIC reject must precede TPROXY:\n%s", script)
	}
	// DNS and private destinations still short-circuit before the reject.
	if !strings.Contains(script, `meta l4proto { tcp, udp } th dport 53 return`) {
		t.Fatalf("DNS return rule missing:\n%s", script)
	}
}

func TestRenderTUNNFTRejectsForwardedQUIC(t *testing.T) {
	script := RenderNFT(RuleConfig{Mode: "tun", Interface: "eth0", BlockQUIC: true})
	for _, want := range []string{
		"chain forward",
		"type filter hook forward priority filter; policy accept;",
		`iifname "eth0" ip daddr { 10.0.0.0/8`,
		`iifname "eth0" meta l4proto udp th dport 443 reject`,
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("TUN script missing %q:\n%s", want, script)
		}
	}
	// A forward chain is only needed for the QUIC guard; it must not appear
	// when the option is off.
	off := RenderNFT(RuleConfig{Mode: "tun", Interface: "eth0"})
	if strings.Contains(off, "chain forward") {
		t.Fatalf("forward chain must be opt-in:\n%s", off)
	}
}

func TestRenderNFTQUICGuardDisabled(t *testing.T) {
	for _, cfg := range []RuleConfig{
		{Interface: "eth0", IP: "172.16.8.240"},
		{Mode: "tun", Interface: "eth0"},
	} {
		script := RenderNFT(cfg)
		if strings.Contains(script, "th dport 443 reject") {
			t.Fatalf("QUIC guard must be opt-in:\n%s", script)
		}
	}
}

func TestRenderIPv6Guard(t *testing.T) {
	script := RenderIPv6Guard(RuleConfig{Interface: "eth0", BlockIPv6: true})
	for _, want := range []string{
		"table ip6 clashrev",
		`iifname "eth0" ip6 daddr { fe80::/10, ff00::/8 } return`,
		`iifname "eth0" drop`,
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("script missing %q:\n%s", want, script)
		}
	}
	if strings.Contains(script, "table ip clashrev") {
		t.Fatalf("IPv6 guard must be a standalone script so it can fail independently:\n%s", script)
	}
}

func TestRenderNFTNeverIncludesIPv6Guard(t *testing.T) {
	// The IPv4 script is installed in its own transaction; folding the ip6 table
	// into it would let an unsupported ip6 family roll back the whole gateway.
	for _, cfg := range []RuleConfig{
		{Interface: "eth0", IP: "172.16.8.240", BlockIPv6: true},
		{Mode: "tun", Interface: "eth0", BlockIPv6: true},
	} {
		if script := RenderNFT(cfg); strings.Contains(script, "table ip6") {
			t.Fatalf("RenderNFT must not embed the IPv6 guard:\n%s", script)
		}
	}
}

func TestRenderIPv6GuardDisabled(t *testing.T) {
	if script := RenderIPv6Guard(RuleConfig{Interface: "eth0"}); script != "" {
		t.Fatalf("IPv6 guard must be opt-in:\n%s", script)
	}
}

func TestInterfaceIPv6SkipsLoopbackAndMissingNIC(t *testing.T) {
	if got := interfaceIPv6("definitely-not-a-real-nic"); len(got) != 0 {
		t.Fatalf("missing NIC must return no addresses: %v", got)
	}
	ifaces, err := net.Interfaces()
	if err != nil {
		t.Fatal(err)
	}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagLoopback == 0 {
			continue
		}
		if got := interfaceIPv6(iface.Name); len(got) != 0 {
			t.Fatalf("loopback %s must be skipped: %v", iface.Name, got)
		}
	}
}
