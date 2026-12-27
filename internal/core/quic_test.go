package core

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"clashrev/internal/model"
)

const quicSample = `
proxies:
  - {name: a, type: direct}
  - {name: b, type: direct}
proxy-groups:
  - {name: "🚀 节点选择", type: select, proxies: [auto]}
  - {name: auto, type: select, proxies: [a, b]}
  - {name: "📡 UDP 节点", type: fallback, proxies: [b, a], url: "http://127.0.0.1", interval: 300, lazy: true}
rules:
  - DOMAIN,custom.test,DIRECT
  - AND,((NETWORK,udp),(DST-PORT,443)),📡 UDP 节点
  - AND,((NETWORK,udp),(DST-PORT,8443)),📡 UDP 节点
  - MATCH,🚀 节点选择
`

func TestManagedQUICConfig(t *testing.T) {
	m := testManager(t, true)
	render := func(raw string) map[string]any {
		t.Helper()
		body, err := m.writeConfig([]byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		var cfg map[string]any
		if err := yaml.Unmarshal(body, &cfg); err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	cfg := render(quicSample)
	rules := cfg["rules"].([]any)
	if rules[0] != "DOMAIN,custom.test,DIRECT" || m.quicPlan.tcpRule != 1 {
		t.Fatalf("unexpected rule order: %v", rules)
	}
	for i, index := range m.quicPlan.siteRules {
		match := rules[index].(string)
		if !strings.Contains(match, quicSites[i].domains[0]) || !strings.Contains(match, "IN-TYPE,TUN/TPROXY") ||
			rules[index+1] != strings.TrimSuffix(match, model.QUICRouteGroup)+"REJECT" {
			t.Fatalf("incorrect site rules: %v", rules)
		}
	}
	assertStringList(t, rules[len(rules)-3:], []string{
		"AND,((NETWORK,udp),(DST-PORT,443))," + model.QUICRouteGroup,
		"AND,((NETWORK,udp),(DST-PORT,8443))," + model.QUICRouteGroup,
		"MATCH," + model.MainGroupName,
	})
	if cfg["profile"].(map[string]any)["store-fake-ip"] != true {
		t.Fatal("gateway must retain downstream fake-IP mappings across restarts")
	}
	tunnel := cfg["tunnels"].([]any)[0].(map[string]any)
	addr, err := net.ResolveUDPAddr("udp4", tunnel["address"].(string))
	if err != nil || !addr.IP.IsLoopback() || tunnel["proxy"] != model.QUICProbeGroup {
		t.Fatalf("invalid probe tunnel: %v", tunnel)
	}
	if !slices.Equal(render(quicSample)["rules"].([]any), cfg["rules"].([]any)) || m.quicPlan.addresses[0] != addr.String() {
		t.Fatal("identical renders should reuse the tunnel and rules")
	}
	for _, raw := range []string{
		strings.Replace(quicSample, "type: fallback", "type: select", 1),
		strings.Replace(quicSample, "MATCH,"+model.MainGroupName, "MATCH,DIRECT", 1),
		strings.Replace(quicSample, "DST-PORT,443", "DST-PORT,1443", 1),
	} {
		if render(raw)["tunnels"] != nil {
			t.Fatal("manual UDP and custom routing must be preserved")
		}
	}
}

func TestQUICSelectionAndRecovery(t *testing.T) {
	m := testManager(t, true)
	m.status.Running = true
	m.quicPlan = &quicPlan{tcpRule: 1, siteRules: [3]int{3, 5, 7}}
	var disabled map[int]bool
	index := map[string]proxyEntry{
		model.MainGroupName: {Type: "Selector", Now: "auto", All: []string{"auto"}},
		"auto":              {Type: "Fallback", Now: "a", All: []string{"a", "b"}},
		"a":                 {Type: "Vless"}, "b": {Type: "Vless"},
		model.UDPGroupName:   {Type: "Fallback", Now: "b", All: []string{"b", "a"}},
		model.QUICProbeGroup: {Type: "Selector", Now: "b", All: []string{"b", "a"}},
		model.QUICRouteGroup: {Type: "Selector", Now: model.UDPGroupName, All: []string{model.UDPGroupName, "b", "a"}},
	}
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method == http.MethodGet {
			_ = json.NewEncoder(w).Encode(map[string]any{"proxies": index})
			return
		}
		if r.Method == http.MethodPatch && r.URL.Path == "/rules/disable" {
			if err := json.NewDecoder(r.Body).Decode(&disabled); err != nil {
				t.Error(err)
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		group := strings.TrimPrefix(r.URL.Path, "/proxies/")
		var body struct{ Name string }
		item := index[group]
		if !internalQUICGroup(group) || json.NewDecoder(r.Body).Decode(&body) != nil || !slices.Contains(item.All, body.Name) {
			http.Error(w, "unexpected selector update", 400)
			return
		}
		item.Now = body.Name
		index[group] = item
		w.WriteHeader(204)
	}))
	defer srv.Close()
	m.controller = strings.TrimPrefix(srv.URL, "http://")
	for _, tc := range []struct {
		available, want string
		attempts        int
	}{
		{"a", "a", 1}, {"b", "b", 2}, {"", model.UDPGroupName, 2}, {"a", "a", 1},
	} {
		m.quicStatus = nil
		probe := func(ctx context.Context, host, addr string) siteSample {
			mu.Lock()
			defer mu.Unlock()
			if index[model.QUICProbeGroup].Now != tc.available {
				return siteSample{}
			}
			if host == "www.youtube.com" {
				return siteSample{tcp: 40 * time.Millisecond, h3: 180 * time.Millisecond}
			}
			return siteSample{tcp: 60 * time.Millisecond, h3: 45 * time.Millisecond}
		}
		if err := m.refreshQUIC(context.Background(), probe); err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		got := index[model.QUICRouteGroup].Now
		if disabled[1] != (tc.available == "b") || disabled[3] || disabled[5] || disabled[7] != (tc.available != "") {
			t.Errorf("wrong site or TCP decision for %q: %v", tc.available, disabled)
		}
		mu.Unlock()
		state := m.QUICStatus()
		if got != tc.want || state == nil || state.Attempts != tc.attempts || state.Node != tc.available {
			t.Fatalf("available %q: got %q, status %+v", tc.available, got, state)
		}
	}
	if err := m.refreshQUIC(context.Background(), func(context.Context, string, string) siteSample {
		t.Fatal("successful result should be cached")
		return siteSample{}
	}); err != nil {
		t.Fatal(err)
	}
	if err := m.SetQUICBlocked(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if disabled[1] || disabled[7] || m.QUICStatus() != nil {
		t.Fatal("stale override after blocking QUIC")
	}
}

func TestQUICSkipsAmbiguousAndTCPOnlyExits(t *testing.T) {
	for _, item := range []proxyEntry{
		{Type: "LoadBalance", Now: "udp", All: []string{"udp"}},
		{Type: "Selector", Now: "tcp", All: []string{"tcp"}},
		{Type: "Selector", Now: model.MainGroupName, All: []string{model.MainGroupName}},
	} {
		idx := map[string]proxyEntry{
			model.MainGroupName: item, model.UDPGroupName: {All: []string{"udp"}, Now: "udp"},
			"udp": {}, "tcp": {},
		}
		main := mainExit(idx)
		if main.group != "" || !slices.Equal(quicCandidates(idx, main, 0), []string{"udp"}) {
			t.Fatal("invalid candidate for", item)
		}
	}
}

func TestSharedExitStaysInAutomaticGroup(t *testing.T) {
	idx := map[string]proxyEntry{
		model.MainGroupName: {Type: "Selector", Now: "auto", All: []string{"auto"}},
		"auto":              {Type: "Fallback", Now: "tcp", All: []string{"tcp", "dead", "dual", "other"}},
		"tcp":               {Type: "Shadowsocks"},
		"dead":              {Type: "Vless", Alive: model.BoolPtr(false)},
		"dual":              {Type: "Vless", Alive: model.BoolPtr(true)},
		"other":             {Type: "Vless"},
		model.UDPGroupName:  {Type: "Fallback", Now: "outside", All: []string{"outside", "dual", "dead", "other"}},
	}
	main := mainExit(idx)
	if main.group != "auto" || main.node != "tcp" || !slices.Equal(quicCandidates(idx, main, 0), []string{"dual", "other", "outside"}) {
		t.Fatal("prefer live members of the active automatic group before UDP fallback")
	}
	item := idx["auto"]
	item.Fixed = "tcp"
	idx["auto"] = item
	if mainExit(idx).group != "" {
		t.Fatal("manual selection must keep its TCP exit")
	}
}

func TestSiteDecisions(t *testing.T) {
	fast := siteSample{tcp: 200 * time.Millisecond, h3: 145 * time.Millisecond}
	slow := siteSample{tcp: 200 * time.Millisecond, h3: 310 * time.Millisecond}
	closePair := siteSample{tcp: 200 * time.Millisecond, h3: 220 * time.Millisecond}
	tcpOnly := siteSample{tcp: 200 * time.Millisecond}
	h3Only := siteSample{h3: 250 * time.Millisecond}
	for _, tc := range []struct {
		name               string
		samples            []siteSample
		previous, fallback bool
	}{
		{"Cloudflare", []siteSample{slow, slow, fast}, false, false},
		{"Google", []siteSample{slow, fast, fast}, false, false},
		{"YouTube", []siteSample{slow, slow, fast}, false, true},
		{"Google", []siteSample{closePair, closePair, fast}, false, false},
		{"Google", []siteSample{closePair, closePair, fast}, true, true},
		{"Google", []siteSample{fast, fast, slow}, true, false},
		{"Google", []siteSample{tcpOnly, tcpOnly, fast}, false, true},
		{"YouTube", []siteSample{h3Only, h3Only, slow}, true, false},
	} {
		got := siteDecision(tc.name, tc.samples, tc.previous)
		if got.Fallback != tc.fallback {
			t.Errorf("%+v: got %+v", tc, got)
		}
	}
}
