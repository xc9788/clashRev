package server

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"clashrev/internal/config"
	"clashrev/internal/service"
	"clashrev/internal/store"
	"clashrev/web"
)

func TestTrafficAPI(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Config{
		Addr: "127.0.0.1:0", DataDir: dir, AdminToken: "top-secret",
		MaxBodyBytes: 2 << 20, Timezone: "UTC", Location: time.UTC,
		ShutdownTimeout: time.Second, OnDemandTimeout: 2 * time.Second,
		CoreEnabled: true, CoreMixedPort: 18787, CoreInternalPort: 18786,
		CoreMode: "rule", CoreBindAddress: "127.0.0.1",
		GeoUpdateInterval: 24 * time.Hour,
	}
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := service.New(cfg, st, slog.New(slog.NewTextHandler(io.Discard, nil)), "test")
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	handler := New(cfg, svc, slog.New(slog.NewTextHandler(io.Discard, nil)), web.FS).Handler()
	server := httptest.NewServer(handler)
	defer server.Close()

	do := func(method, path, body string) (*http.Response, []byte) {
		t.Helper()
		var reader io.Reader
		if body != "" {
			reader = strings.NewReader(body)
		}
		request, err := http.NewRequest(method, server.URL+path, reader)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("X-Admin-Token", "top-secret")
		if body != "" {
			request.Header.Set("Content-Type", "application/json")
		}
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		raw, _ := io.ReadAll(response.Body)
		return response, raw
	}

	response, raw := do(http.MethodGet, "/api/proxy/traffic/sites", "")
	if response.StatusCode != http.StatusOK {
		t.Fatalf("GET sites status=%d body=%s", response.StatusCode, raw)
	}
	var sites struct {
		Sites []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"sites"`
	}
	if err := json.Unmarshal(raw, &sites); err != nil {
		t.Fatal(err)
	}
	if len(sites.Sites) == 0 || sites.Sites[0].ID != "douyin" {
		t.Fatalf("sites = %+v", sites.Sites)
	}

	body := `{"version":1,"sites":[{"id":"custom","name":"自定义","domains":["custom.test"]}]}`
	response, raw = do(http.MethodPut, "/api/proxy/traffic/sites", body)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("PUT sites status=%d body=%s", response.StatusCode, raw)
	}

	response, raw = do(http.MethodGet, "/api/proxy/traffic/summary?days=7", "")
	if response.StatusCode != http.StatusOK {
		t.Fatalf("GET summary status=%d body=%s", response.StatusCode, raw)
	}
	var summary struct {
		Items []any `json:"items"`
	}
	if err := json.Unmarshal(raw, &summary); err != nil {
		t.Fatal(err)
	}
	if len(summary.Items) != 0 {
		t.Fatalf("summary items = %+v", summary.Items)
	}

	response, raw = do(http.MethodGet, "/api/proxy/traffic?limit=10", "")
	if response.StatusCode != http.StatusOK {
		t.Fatalf("GET traffic status=%d body=%s", response.StatusCode, raw)
	}
	if !strings.Contains(string(raw), `"logs"`) {
		t.Fatalf("traffic response = %s", raw)
	}

	response, raw = do(http.MethodDelete, "/api/proxy/traffic", "")
	if response.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"ok":true`) {
		t.Fatalf("DELETE traffic status=%d body=%s", response.StatusCode, raw)
	}
}
