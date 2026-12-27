package core

import (
	"context"
	"encoding/json"
	"errors"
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
	assertStringList(t, cfg["rules"], []string{
		"DOMAIN,custom.test,DIRECT",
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
	if !slices.Equal(render(quicSample)["rules"].([]any), cfg["rules"].([]any)) || m.quicAddr != addr.String() {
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
	m.quicAddr = "127.0.0.1:1234"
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
		probe := func(ctx context.Context, addr string) (time.Duration, error) {
			mu.Lock()
			defer mu.Unlock()
			if index[model.QUICProbeGroup].Now != tc.available {
				return 0, errors.New("HTTP/3 unavailable")
			}
			return 45 * time.Millisecond, nil
		}
		if err := m.refreshQUIC(context.Background(), probe); err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		got := index[model.QUICRouteGroup].Now
		mu.Unlock()
		state := m.QUICStatus()
		if got != tc.want || state == nil || state.Attempts != tc.attempts || state.Node != tc.available {
			t.Fatalf("available %q: got %q, status %+v", tc.available, got, state)
		}
	}
	if err := m.refreshQUIC(context.Background(), func(context.Context, string) (time.Duration, error) {
		t.Fatal("successful result should be cached")
		return 0, nil
	}); err != nil {
		t.Fatal(err)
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
		if quicPrimary(idx) != "" || !slices.Equal(quicCandidates(idx, "", 0), []string{"udp"}) {
			t.Fatal("invalid candidate for", item)
		}
	}
}
