package core

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestApplyActionKeepsRunningProcess(t *testing.T) {
	cases := []struct {
		name      string
		configSig string
		gateway   string
		applied   string
		appliedGW string
		want      string
	}{
		{"first apply restarts", "cfg-a", "gw-a", "", "", applyActionRestart},
		{"identical config skips", "cfg-a", "gw-a", "cfg-a", "gw-a", applyActionSkip},
		{"changed rules reload", "cfg-b", "gw-a", "cfg-a", "gw-a", applyActionReload},
		{"changed gateway restarts", "cfg-b", "gw-b", "cfg-a", "gw-a", applyActionRestart},
		{"gateway only restarts", "cfg-a", "gw-b", "cfg-a", "gw-a", applyActionRestart},
	}
	for _, tc := range cases {
		if got := applyAction(tc.configSig, tc.gateway, tc.applied, tc.appliedGW); got != tc.want {
			t.Fatalf("%s: applyAction = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestConfigSignatureDetectsChanges(t *testing.T) {
	base := configSignature([]byte("rules: []\n"))
	if base == "" {
		t.Fatal("empty signature")
	}
	if base != configSignature([]byte("rules: []\n")) {
		t.Fatal("signature must be stable for identical bytes")
	}
	if base == configSignature([]byte("rules: [MATCH,DIRECT]\n")) {
		t.Fatal("signature must change when the config changes")
	}
}

func TestSelectorSnapshotAndRestore(t *testing.T) {
	var mu sync.Mutex
	proxies := map[string]map[string]any{
		"GLOBAL": {"type": "Selector", "now": "DIRECT", "all": []string{"DIRECT", "PROXY"}},
		"PROXY":  {"type": "Selector", "now": "HK", "all": []string{"HK", "US"}},
		"AUTO":   {"type": "URLTest", "now": "HK", "all": []string{"HK", "US"}},
	}
	var restored []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/proxies":
			_ = json.NewEncoder(w).Encode(map[string]any{"proxies": proxies})
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/proxies/"):
			var body struct {
				Name string `json:"name"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			restored = append(restored, r.URL.Path[len("/proxies/"):]+"="+body.Name)
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	m := &Manager{
		controller: strings.TrimPrefix(srv.URL, "http://"),
		secret:     "test",
		log:        slog.New(slog.NewTextHandler(io.Discard, nil)),
	}

	snapshot := m.selectorSnapshot(context.Background())
	if snapshot["GLOBAL"] != "DIRECT" || snapshot["PROXY"] != "HK" {
		t.Fatalf("snapshot = %#v", snapshot)
	}
	if _, ok := snapshot["AUTO"]; ok {
		t.Fatalf("URLTest groups must not be restored: %#v", snapshot)
	}

	// Simulate a hot reload that reset the selector to its first member.
	mu.Lock()
	proxies["GLOBAL"] = map[string]any{"type": "Selector", "now": "PROXY", "all": []string{"DIRECT", "PROXY"}}
	mu.Unlock()
	m.restoreSelectors(context.Background(), snapshot)

	mu.Lock()
	defer mu.Unlock()
	// PROXY already points at HK, so only GLOBAL needs a PUT.
	if len(restored) != 1 || restored[0] != "GLOBAL=DIRECT" {
		t.Fatalf("restored = %v", restored)
	}
}
