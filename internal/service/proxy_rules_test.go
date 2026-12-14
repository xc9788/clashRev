package service

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"clashrev/internal/model"
)

func TestParseProxyRuleMatch(t *testing.T) {
	tests := []struct {
		name      string
		input     string
		wantHost  string
		wantPort  int
		wantRule  string
		wantCanon string
		wantErr   bool
	}{
		{name: "domain", input: "Example.COM", wantHost: "example.com", wantRule: "DOMAIN-SUFFIX,example.com,DIRECT", wantCanon: "example.com"},
		{name: "domain wildcard", input: "*.example.com", wantHost: "example.com", wantRule: "DOMAIN-SUFFIX,example.com,DIRECT", wantCanon: "example.com"},
		{name: "domain port", input: "api.example.com:8443", wantHost: "api.example.com", wantPort: 8443, wantRule: "AND,((DOMAIN-SUFFIX,api.example.com),(DST-PORT,8443)),DIRECT", wantCanon: "api.example.com:8443"},
		{name: "ipv4", input: "1.2.3.4", wantHost: "1.2.3.4", wantRule: "IP-CIDR,1.2.3.4/32,DIRECT", wantCanon: "1.2.3.4"},
		{name: "ipv4 port", input: "1.2.3.4:443", wantHost: "1.2.3.4", wantPort: 443, wantRule: "AND,((IP-CIDR,1.2.3.4/32),(DST-PORT,443)),DIRECT", wantCanon: "1.2.3.4:443"},
		{name: "cidr4", input: "10.20.0.0/16", wantHost: "10.20.0.0/16", wantRule: "IP-CIDR,10.20.0.0/16,DIRECT", wantCanon: "10.20.0.0/16"},
		{name: "ipv6", input: "2001:db8::1", wantHost: "2001:db8::1", wantRule: "IP-CIDR6,2001:db8::1/128,DIRECT", wantCanon: "2001:db8::1"},
		{name: "ipv6 port", input: "[2001:db8::1]:443", wantHost: "2001:db8::1", wantPort: 443, wantRule: "AND,((IP-CIDR6,2001:db8::1/128),(DST-PORT,443)),DIRECT", wantCanon: "[2001:db8::1]:443"},
		{name: "cidr6 port", input: "[2001:db8::/32]:53", wantHost: "2001:db8::/32", wantPort: 53, wantRule: "AND,((IP-CIDR6,2001:db8::/32),(DST-PORT,53)),DIRECT", wantCanon: "[2001:db8::/32]:53"},
		{name: "empty", input: "  ", wantErr: true},
		{name: "url", input: "https://example.com", wantErr: true},
		{name: "path", input: "example.com/path", wantErr: true},
		{name: "bad port", input: "example.com:99999", wantErr: true},
		{name: "bad ipv4", input: "999.999.999.999", wantErr: true},
		{name: "space", input: "example .com", wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			match, err := parseProxyRuleMatch(test.input)
			if test.wantErr {
				if err == nil {
					t.Fatalf("parseProxyRuleMatch(%q) = %#v, want error", test.input, match)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseProxyRuleMatch(%q) error: %v", test.input, err)
			}
			if match.host != test.wantHost || match.port != test.wantPort {
				t.Fatalf("parsed = host %q port %d, want host %q port %d", match.host, match.port, test.wantHost, test.wantPort)
			}
			if got := match.clashRule("DIRECT"); got != test.wantRule {
				t.Fatalf("clashRule = %q, want %q", got, test.wantRule)
			}
			if got := match.canonical(); got != test.wantCanon {
				t.Fatalf("canonical = %q, want %q", got, test.wantCanon)
			}
		})
	}
}

func TestNormalizeProxyRuleListDefaultsDirectAndDeduplicates(t *testing.T) {
	rules, err := normalizeProxyRuleList([]model.ProxyRule{
		{Match: "Example.com", Target: ""},
		{Match: "example.com:443", Target: " 节点 A "},
		{Match: "example.com", Target: "别的节点"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(rules) != 2 {
		t.Fatalf("rules = %#v, want 2 entries", rules)
	}
	if rules[0].Match != "example.com" || rules[0].Target != model.ProxyTargetDirect {
		t.Fatalf("first rule = %#v", rules[0])
	}
	if rules[1].Match != "example.com:443" || rules[1].Target != "节点 A" {
		t.Fatalf("second rule = %#v", rules[1])
	}
}

func TestInjectLocalProxyRulesPrependsAndFallsBackToDirect(t *testing.T) {
	raw := []byte(`
proxies:
  - name: 节点 A
    type: ss
    server: 127.0.0.1
    port: 1234
    cipher: aes-128-gcm
    password: secret
proxy-groups:
  - name: 🚀 节点选择
    type: select
    proxies: [节点 A, DIRECT]
rules:
  - DOMAIN-SUFFIX,local,DIRECT
  - MATCH,🚀 节点选择
`)
	rules := []model.ProxyRule{
		{Match: "example.com:443", Target: "🚀 节点选择"},
		{Match: "1.2.3.4", Target: "节点 A"},
		{Match: "missing.example", Target: "不存在的节点"},
	}
	rendered, warnings, err := injectLocalProxyRules(raw, model.ProxyModeRule, rules)
	if err != nil {
		t.Fatal(err)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "不存在的节点") {
		t.Fatalf("warnings = %#v", warnings)
	}
	var cfg struct {
		Rules []string `yaml:"rules"`
	}
	if err := yaml.Unmarshal(rendered, &cfg); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"AND,((DOMAIN-SUFFIX,example.com),(DST-PORT,443)),🚀 节点选择",
		"IP-CIDR,1.2.3.4/32,节点 A",
		"DOMAIN-SUFFIX,missing.example,DIRECT",
		"DOMAIN-SUFFIX,local,DIRECT",
		"MATCH,🚀 节点选择",
	}
	if strings.Join(cfg.Rules, "\n") != strings.Join(want, "\n") {
		t.Fatalf("rules =\n%s\nwant\n%s", strings.Join(cfg.Rules, "\n"), strings.Join(want, "\n"))
	}
}

func TestInjectLocalProxyRulesOnlyAppliesInRuleMode(t *testing.T) {
	raw := []byte("rules:\n  - MATCH,DIRECT\n")
	rules := []model.ProxyRule{{Match: "example.com", Target: "DIRECT"}}
	for _, mode := range []string{model.ProxyModeGlobal, model.ProxyModeDirect, ""} {
		rendered, warnings, err := injectLocalProxyRules(raw, mode, rules)
		if err != nil {
			t.Fatal(err)
		}
		if len(warnings) != 0 || string(rendered) != string(raw) {
			t.Fatalf("mode %q changed config: %q warnings=%v", mode, rendered, warnings)
		}
	}
}
