package core

import "testing"

func TestInjectCoreSettings(t *testing.T) {
	e := &Engine{opts: Options{
		MixedPort:         18787,
		BindAddress:       "127.0.0.1",
		AllowLAN:          false,
		GeoAutoUpdate:     true,
		GeoUpdateInterval: 24 * 60 * 60 * 1e9,
		GeoIPURL:          "https://example.com/geoip.dat",
		GeoSiteURL:        "https://example.com/geosite.dat",
		GeoMMDBURL:        "https://example.com/geoip.metadb",
		GeoASNURL:         "https://example.com/asn.mmdb",
	}}
	cfg := map[string]any{
		"proxy-groups": []any{
			map[string]any{"name": "🚀 节点选择", "type": "select", "proxies": []any{"🏠 本地网络", "♻️ 自动选择", "DIRECT"}},
		},
		"rules": []any{"GEOIP,CN,DIRECT", "MATCH,🚀 节点选择"},
	}
	e.inject(cfg)

	if got := cfg["mixed-port"]; got != 18787 {
		t.Fatalf("mixed-port = %v", got)
	}
	if got := cfg["allow-lan"]; got != false {
		t.Fatalf("allow-lan = %v", got)
	}
	groups := cfg["proxy-groups"].([]any)
	proxies := groups[0].(map[string]any)["proxies"].([]any)
	if proxies[0] != "♻️ 自动选择" {
		t.Fatalf("main group should start on auto, got %v", proxies)
	}
	geoIP, geoSite, asn := needsGeo(cfg)
	if !geoIP || geoSite || asn {
		t.Fatalf("needsGeo = %v, %v, %v", geoIP, geoSite, asn)
	}
}

func TestNeedsGeoHandlesGeoSite(t *testing.T) {
	cfg := map[string]any{"rules": []any{"GEOSITE,netflix,PROXY", "MATCH,DIRECT"}}
	geoIP, geoSite, asn := needsGeo(cfg)
	if geoIP || !geoSite || asn {
		t.Fatalf("needsGeo = %v, %v, %v", geoIP, geoSite, asn)
	}
}

func TestInjectAuthIsOptional(t *testing.T) {
	base := map[string]any{}
	e := &Engine{opts: Options{MixedPort: 18787, BindAddress: "0.0.0.0", AllowLAN: true}}
	e.inject(base)
	if _, ok := base["authentication"]; ok {
		t.Fatal("authentication should be absent when no auth is configured")
	}
	withAuth := map[string]any{}
	e.opts.Auth = "alice:secret,bob:hunter2"
	e.inject(withAuth)
	got, ok := withAuth["authentication"].([]string)
	if !ok || len(got) != 2 || got[0] != "alice:secret" {
		t.Fatalf("unexpected authentication: %#v", withAuth["authentication"])
	}
}

func TestStatusAdvertisesLANAndAuth(t *testing.T) {
	e := &Engine{opts: Options{
		Enabled: true, MixedPort: 18787, BindAddress: "0.0.0.0", AllowLAN: true, Auth: "alice:secret",
	}}
	e.status.Enabled = true
	e.status.MixedPort = 18787
	e.status.BindAddress = "0.0.0.0"
	status := e.Status()
	if !status.AuthRequired {
		t.Fatal("auth_required should be true")
	}
	if len(status.LANAddresses) == 0 {
		t.Fatal("expected at least one LAN address on a networked test host")
	}
}

func TestPromoteAutoGroupWithoutAuto(t *testing.T) {
	cfg := map[string]any{
		"proxy-groups": []any{
			map[string]any{"name": "🚀 节点选择", "type": "select", "proxies": []any{"🏠 本地网络", "DIRECT"}},
		},
	}
	promoteAutoGroup(cfg)
	proxies := cfg["proxy-groups"].([]any)[0].(map[string]any)["proxies"].([]any)
	if proxies[0] != "🏠 本地网络" {
		t.Fatalf("unexpected order: %v", proxies)
	}
}
