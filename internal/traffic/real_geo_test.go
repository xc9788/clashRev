package traffic

import (
	"os"
	"testing"
)

// TestRealGeoSite is opt-in because the real GeoSite.dat is a build artifact
// downloaded by the core, not part of the repository.
func TestRealGeoSite(t *testing.T) {
	path := os.Getenv("CLASHREV_TEST_GEOSITE")
	if path == "" {
		t.Skip("set CLASHREV_TEST_GEOSITE to a GeoSite.dat path")
	}
	rules := newSiteRules(siteRulesOptions{geoSitePath: path, configPath: t.TempDir() + "/traffic-sites.json"})
	if err := rules.load(); err != nil {
		t.Fatalf("load: %v", err)
	}
	for host, want := range map[string]string{
		"www.douyin.com":   "douyin",
		"api.bilibili.com": "bilibili",
		"www.qq.com":       "tencent",
		"example.org":      "other",
	} {
		if got := rules.classify(host); got != want {
			t.Errorf("classify(%q) = %q, want %q", host, got, want)
		}
	}
	if len(rules.config().Sites) != len(defaultSites) {
		t.Fatalf("sites = %d", len(rules.config().Sites))
	}
}
