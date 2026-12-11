package core

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"clashrev/internal/model"
)

func TestGroupsAndSelection(t *testing.T) {
	var selected string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/proxies" && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"proxies": map[string]any{
					"🚀 节点选择": map[string]any{
						"type": "Selector", "now": "香港", "all": []string{"香港", "日本"},
					},
					"香港": map[string]any{
						"type": "Shadowsocks", "alive": true,
						"history": []map[string]any{{"delay": 42}},
					},
					"日本": map[string]any{"type": "Shadowsocks", "alive": true},
				},
			})
		case strings.HasSuffix(r.URL.Path, "/delay") && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]int64{"香港": 42, "日本": 0})
		case strings.HasPrefix(r.URL.Path, "/proxies/") && r.Method == http.MethodPut:
			var payload struct {
				Name string `json:"name"`
			}
			_ = json.NewDecoder(r.Body).Decode(&payload)
			selected = payload.Name
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	manager := &Manager{
		controller: strings.TrimPrefix(server.URL, "http://"),
		secret:     "secret",
		status:     model.CoreStatus{Running: true},
	}
	groups, err := manager.Groups(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) != 1 || groups[0].Now != "香港" || len(groups[0].Nodes) != 2 || groups[0].Nodes[0].Delay != 42 {
		t.Fatalf("unexpected groups: %+v", groups)
	}
	if err := manager.SelectNode(context.Background(), "🚀 节点选择", "日本"); err != nil {
		t.Fatal(err)
	}
	if selected != "日本" {
		t.Fatalf("selected = %q", selected)
	}
	delays, err := manager.TestGroup(context.Background(), "🚀 节点选择", "http://test/204", 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if delays["香港"] != 42 || delays["日本"] != 0 {
		t.Fatalf("unexpected delays: %+v", delays)
	}
}
