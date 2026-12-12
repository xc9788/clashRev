package service

import (
	"context"
	"testing"

	"clashrev/internal/config"
	"clashrev/internal/model"
	"clashrev/internal/netgate"
)

func TestValidateGatewaySettings(t *testing.T) {
	s := &Service{cfg: config.Config{CoreInternalPort: 18786, CoreMixedPort: 18787}}
	base := model.GatewaySettings{Enabled: true, Mode: "tproxy", TProxyPort: 18785, DNSPort: 1053, Firewall: netgate.FirewallNFTables, TUNDevice: "clashrev0", TUNStack: "mixed"}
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
		{"bad mode", func(g *model.GatewaySettings) { g.Mode = "redirect" }},
		{"bad tun stack", func(g *model.GatewaySettings) { g.Mode = "tun"; g.TUNStack = "bad" }},
		{"missing tun device", func(g *model.GatewaySettings) { g.Mode = "tun"; g.TUNDevice = "" }},
	}
	tun := base
	tun.Mode = "tun"
	if err := s.validateGatewaySettings(tun); err != nil {
		t.Fatalf("valid TUN settings rejected: %v", err)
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

func TestNormalizeGatewayModeAndStack(t *testing.T) {
	if got := normalizeGatewayMode("TUN"); got != "tun" {
		t.Fatalf("normalizeGatewayMode(TUN) = %q", got)
	}
	if got := normalizeGatewayMode(""); got != "tproxy" {
		t.Fatalf("normalizeGatewayMode(empty) = %q", got)
	}
	if got := normalizeGatewayTUNStack("system"); got != "system" {
		t.Fatalf("normalizeGatewayTUNStack(system) = %q", got)
	}
	if got := normalizeGatewayTUNStack("bad"); got != "mixed" {
		t.Fatalf("normalizeGatewayTUNStack(bad) = %q", got)
	}
}

func TestUpdateGatewaySettingsPersistsQUICBlock(t *testing.T) {
	env := newTestEnv(t, "")
	mode := "tproxy"
	firewall := "nftables"
	tproxyPort := 18785
	dnsPort := 1053
	base := GatewaySettingsInput{
		Mode: &mode, Firewall: &firewall, TProxyPort: &tproxyPort, DNSPort: &dnsPort,
	}
	enabled := true
	base.BlockQUIC = &enabled
	view, err := env.svc.UpdateGatewaySettings(context.Background(), base)
	if err != nil {
		t.Fatalf("enable: %v", err)
	}
	if !view.BlockQUICEnabled() {
		t.Fatalf("quic_block not persisted as enabled: %+v", view.GatewaySettings)
	}
	if !env.svc.cfg.GatewayBlockQUIC {
		t.Fatal("resolved config must follow the persisted switch")
	}

	disabled := false
	view, err = env.svc.UpdateGatewaySettings(context.Background(), GatewaySettingsInput{BlockQUIC: &disabled})
	if err != nil {
		t.Fatalf("disable: %v", err)
	}
	if view.BlockQUICEnabled() {
		t.Fatalf("quic_block not persisted as disabled: %+v", view.GatewaySettings)
	}
	if env.svc.cfg.GatewayBlockQUIC {
		t.Fatal("resolved config must follow the persisted switch")
	}

	// Omitting the field must keep the current value.
	view, err = env.svc.UpdateGatewaySettings(context.Background(), GatewaySettingsInput{})
	if err != nil {
		t.Fatalf("noop: %v", err)
	}
	if view.BlockQUICEnabled() {
		t.Fatalf("omitted quic_block must not flip the setting: %+v", view.GatewaySettings)
	}
}
