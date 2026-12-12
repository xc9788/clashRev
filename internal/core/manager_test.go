package core

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

func TestCompareVersions(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"v1.19.35", "v1.19.34", 1},
		{"1.19.34", "v1.19.34", 0},
		{"v1.19.4", "v1.19.34", -1},
		{"v1.20.0", "v1.19.99", 1},
		{"v1.19.34-alpha", "v1.19.34", 0},
	}
	for _, tc := range cases {
		if got := compareVersions(tc.a, tc.b); got != tc.want {
			t.Fatalf("compareVersions(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestNeedsGeo(t *testing.T) {
	raw := []byte(`rules:
  - GEOIP,CN,DIRECT
  - GEOSITE,netflix,PROXY
  - IP-ASN,13335,DIRECT
  - MATCH,DIRECT
`)
	geoIP, geoSite, asn := needsGeo(raw)
	if !geoIP || !geoSite || !asn {
		t.Fatalf("needsGeo = %v, %v, %v", geoIP, geoSite, asn)
	}
}

func TestWriteConfigInjectsInternalSettings(t *testing.T) {
	dir := t.TempDir()
	m := &Manager{
		opts: Options{
			InternalPort:      18786,
			GeoUpdateInterval: 24 * time.Hour,
			GeoIPURL:          "https://example.test/geoip.dat",
			GeoSiteURL:        "https://example.test/geosite.dat",
			GeoMMDBURL:        "https://example.test/geoip.metadb",
			GeoASNURL:         "https://example.test/asn.mmdb",
		},
		home:       dir,
		configPath: filepath.Join(dir, "config.yaml"),
		controller: "127.0.0.1:19090",
		secret:     "test-secret",
		mode:       "direct",
	}
	raw := []byte(`mixed-port: 7890
allow-lan: true
authentication:
  - static:secret
proxies:
  - {name: D, type: direct}
proxy-groups:
  - {name: PROXY, type: select, proxies: [D]}
rules:
  - MATCH,PROXY
`)
	if _, err := m.writeConfig(raw); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(m.configPath)
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg["mixed-port"] != 18786 {
		t.Fatalf("mixed-port = %v", cfg["mixed-port"])
	}
	if cfg["allow-lan"] != false || cfg["bind-address"] != "127.0.0.1" {
		t.Fatalf("unexpected listener: %v %v", cfg["allow-lan"], cfg["bind-address"])
	}
	if cfg["secret"] != "test-secret" || cfg["external-controller"] != "127.0.0.1:19090" {
		t.Fatalf("unexpected controller config")
	}
	if cfg["mode"] != "direct" {
		t.Fatalf("mode = %v", cfg["mode"])
	}
	profile, _ := cfg["profile"].(map[string]any)
	if profile["store-selected"] != true {
		t.Fatalf("store-selected = %v, want true so selector choices survive kernel restarts", profile["store-selected"])
	}
	if profile["store-fake-ip"] != false {
		t.Fatalf("store-fake-ip = %v, want false", profile["store-fake-ip"])
	}
	if _, exists := cfg["authentication"]; exists {
		t.Fatal("gateway handles authentication; kernel must not keep static auth")
	}
	sniffer, _ := cfg["sniffer"].(map[string]any)
	if sniffer["enable"] != true {
		t.Fatalf("sniffer.enable = %v, want true so DoH/raw-IP traffic keeps a domain for rules and logs", sniffer["enable"])
	}
	sniff, _ := sniffer["sniff"].(map[string]any)
	for _, protocol := range []string{"HTTP", "TLS", "QUIC"} {
		if _, ok := sniff[protocol]; !ok {
			t.Fatalf("sniffer.sniff missing %s: %#v", protocol, sniff)
		}
	}
}

func TestAssetName(t *testing.T) {
	m := &Manager{}
	name, format := m.assetName("v1.19.34")
	if format != "gz" && format != "zip" {
		t.Fatalf("unexpected format %q", format)
	}
	if name == "" {
		t.Fatal("empty asset name")
	}
}

func TestCopyExecutable(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "source")
	target := filepath.Join(dir, "bin", "mihomo")
	content := []byte("#!/bin/sh\necho mihomo\n")
	if err := os.WriteFile(source, content, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := copyExecutable(source, target); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(content) {
		t.Fatalf("copied content = %q", got)
	}
	info, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&0o111 == 0 {
		t.Fatalf("target is not executable: %v", info.Mode())
	}
}
