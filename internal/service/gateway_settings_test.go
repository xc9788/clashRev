package service

import (
	"testing"

	"clashrev/internal/config"
	"clashrev/internal/model"
	"clashrev/internal/netgate"
)

func TestValidateGatewaySettings(t *testing.T) {
	s := &Service{cfg: config.Config{CoreInternalPort: 18786, CoreMixedPort: 18787}}
	base := model.GatewaySettings{Enabled: true, TProxyPort: 18785, DNSPort: 1053, Firewall: netgate.FirewallNFTables}
	if err := s.validateGatewaySettings(base); err != nil {
		t.Fatalf("base settings rejected: %v", err)
	}
	cases := []struct {
		name   string
		change func(*model.GatewaySettings)
	}{
		{"bad ip", func(g *model.GatewaySettings) { g.IP = "not-an-ip" }},
		{"ipv6", func(g *model.GatewaySettings) { g.IP = "2001:db8::1" }},
		{"same ports", func(g *model.GatewaySettings) { g.DNSPort = g.TProxyPort }},
		{"tproxy conflict", func(g *model.GatewaySettings) { g.TProxyPort = 18787 }},
		{"dns conflict", func(g *model.GatewaySettings) { g.DNSPort = 18786 }},
		{"bad firewall", func(g *model.GatewaySettings) { g.Firewall = "iptables" }},
		{"missing interface", func(g *model.GatewaySettings) { g.Interface = "definitely-not-a-real-nic" }},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			g := base
			test.change(&g)
			if err := s.validateGatewaySettings(g); err == nil {
				t.Fatalf("expected validation error for %+v", g)
			}
		})
	}
}

func TestNormalizeGatewayFirewall(t *testing.T) {
	cases := map[string]string{
		"":           netgate.FirewallNFTables,
		"auto":       netgate.FirewallNFTables,
		"nftables":   netgate.FirewallNFTables,
		"off":        netgate.FirewallOff,
		"none":       netgate.FirewallOff,
		"disabled":   netgate.FirewallOff,
		"unexpected": netgate.FirewallNFTables,
	}
	for input, want := range cases {
		if got := normalizeGatewayFirewall(input); got != want {
			t.Fatalf("normalizeGatewayFirewall(%q) = %q, want %q", input, got, want)
		}
	}
}
