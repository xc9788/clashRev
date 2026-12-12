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
	"clashrev/internal/traffic"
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

	response, raw = do(http.MethodGet, "/api/proxy/traffic?page=2&page_size=50", "")
	if response.StatusCode != http.StatusOK {
		t.Fatalf("GET traffic status=%d body=%s", response.StatusCode, raw)
	}
	var detail struct {
		Logs     []any `json:"logs"`
		Total    int   `json:"total"`
		Page     int   `json:"page"`
		PageSize int   `json:"page_size"`
	}
	if err := json.Unmarshal(raw, &detail); err != nil {
		t.Fatal(err)
	}
	if detail.Total != 0 || detail.Page != 2 || detail.PageSize != 50 || detail.Logs == nil {
		t.Fatalf("traffic page = %+v", detail)
	}

	response, raw = do(http.MethodGet, "/api/proxy/logs?page=1&page_size=20", "")
	if response.StatusCode != http.StatusOK {
		t.Fatalf("GET proxy logs status=%d body=%s", response.StatusCode, raw)
	}
	var proxyLogs struct {
		Logs     []any `json:"logs"`
		Total    int   `json:"total"`
		Page     int   `json:"page"`
		PageSize int   `json:"page_size"`
	}
	if err := json.Unmarshal(raw, &proxyLogs); err != nil {
		t.Fatal(err)
	}
	if proxyLogs.Page != 1 || proxyLogs.PageSize != 20 || proxyLogs.Logs == nil {
		t.Fatalf("proxy logs page = %+v", proxyLogs)
	}

	response, raw = do(http.MethodDelete, "/api/proxy/traffic", "")
	if response.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"ok":true`) {
		t.Fatalf("DELETE traffic status=%d body=%s", response.StatusCode, raw)
	}
}

func TestTrafficAPIPaginationAndRouteFields(t *testing.T) {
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
	recorder := svc.Traffic()
	if recorder == nil {
		t.Fatal("traffic recorder not enabled")
	}
	now := time.Now()
	for i := 0; i < 3; i++ {
		recorder.Record(traffic.Entry{
			TS:       now.Add(time.Duration(i) * time.Second),
			User:     "alice",
			ClientIP: "192.168.1.20",
			Host:     "www.douyin.com:443",
			Protocol: "HTTPS",
			Node:     "🇯🇵 日本 01",
			Chain:    "Proxy → 🇯🇵 日本 01",
			Status:   "ok",
			Up:       1,
			Down:     2,
		})
	}
	handler := New(cfg, svc, slog.New(slog.NewTextHandler(io.Discard, nil)), web.FS).Handler()
	server := httptest.NewServer(handler)
	defer server.Close()

	deadline := time.Now().Add(3 * time.Second)
	for {
		request, _ := http.NewRequest(http.MethodGet, server.URL+"/api/proxy/traffic?page=1&page_size=2", nil)
		request.Header.Set("X-Admin-Token", "top-secret")
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(response.Body)
		response.Body.Close()
		var detail struct {
			Logs []struct {
				Protocol string `json:"protocol"`
				Node     string `json:"node"`
				Chain    string `json:"chain"`
			} `json:"logs"`
			Total    int `json:"total"`
			Page     int `json:"page"`
			PageSize int `json:"page_size"`
		}
		if err := json.Unmarshal(raw, &detail); err != nil {
			t.Fatal(err)
		}
		if detail.Total == 3 {
			if len(detail.Logs) != 2 || detail.Page != 1 || detail.PageSize != 2 {
				t.Fatalf("pagination = %+v", detail)
			}
			if detail.Logs[0].Protocol != "HTTPS" || detail.Logs[0].Node != "🇯🇵 日本 01" || detail.Logs[0].Chain != "Proxy → 🇯🇵 日本 01" {
				t.Fatalf("route fields = %+v", detail.Logs[0])
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("traffic rows did not flush: %+v", detail)
		}
		time.Sleep(50 * time.Millisecond)
	}
}
