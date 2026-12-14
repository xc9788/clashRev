package server

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"clashrev/internal/config"
	"clashrev/internal/fetch"
	"clashrev/internal/model"
	"clashrev/internal/service"
	"clashrev/internal/store"
	"clashrev/web"
)

func TestHTTPAuthStaticAndSubscription(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()
	alivePort := listener.Addr().(*net.TCPAddr).Port
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/yaml")
		w.Header().Set("Subscription-Userinfo", "upload=1; download=2; total=100; expire=1893456000")
		fmt.Fprintf(w, "proxies:\n  - name: \"🇭🇰 香港 01\"\n    type: socks5\n    server: 127.0.0.1\n    port: %d\n  - name: \"🇯🇵 日本 Dead\"\n    type: vmess\n    server: 127.0.0.1\n    port: 1\n    uuid: 11111111-1111-1111-1111-111111111111\n", alivePort)
	}))
	defer upstream.Close()

	dir := t.TempDir()
	cfg := config.Config{
		Addr: "127.0.0.1:0", DataDir: dir, AdminToken: "top-secret", UserAgent: "test",
		FetchTimeout: 3 * time.Second, ProbeTimeout: 400 * time.Millisecond, ProbeConcurrency: 4,
		ProbeTTL: time.Minute, ProbeWait: 3 * time.Second, HealthInterval: time.Minute,
		SchedulerInterval: 15 * time.Second, MaxBodyBytes: 2 << 20, Timezone: "Local",
		Location: time.Local, ShutdownTimeout: time.Second, OnDemandTimeout: 2 * time.Second,
	}
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := service.New(cfg, st, slog.New(slog.NewTextHandler(io.Discard, nil)), "test")
	if err != nil {
		t.Fatal(err)
	}
	handler := New(cfg, svc, slog.New(slog.NewTextHandler(io.Discard, nil)), web.FS).Handler()
	httpServer := httptest.NewServer(handler)
	defer httpServer.Close()

	// Static UI is public and carries hardening headers.
	response, err := http.Get(httpServer.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(response.Body)
	response.Body.Close()
	if response.StatusCode != 200 || !bytes.Contains(body, []byte("ClashRev")) {
		t.Fatalf("GET / status=%d body=%q", response.StatusCode, string(body[:min(len(body), 120)]))
	}
	if response.Header.Get("Content-Security-Policy") == "" || response.Header.Get("X-Frame-Options") != "DENY" {
		t.Fatalf("security headers missing: %#v", response.Header)
	}
	if response, err = http.Get(httpServer.URL + "/healthz"); err != nil || response.StatusCode != 200 {
		t.Fatalf("healthz: %v %v", err, response)
	} else {
		response.Body.Close()
	}
	if response, err = http.Get(httpServer.URL + "/worldCountries.json"); err != nil || response.StatusCode != 200 {
		t.Fatalf("world map: %v %v", err, response)
	} else {
		if !strings.HasPrefix(response.Header.Get("Content-Type"), "application/json") {
			t.Fatalf("world map content-type=%q", response.Header.Get("Content-Type"))
		}
		response.Body.Close()
	}

	// API requires the admin token.
	response, err = http.Get(httpServer.URL + "/api/bootstrap")
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthorized bootstrap status=%d", response.StatusCode)
	}

	// JSON endpoints reject form/text bodies, which also mitigates CSRF.
	request, _ := http.NewRequest(http.MethodPost, httpServer.URL+"/api/sources", strings.NewReader(`{"url":"https://example.com"}`))
	request.Header.Set("Content-Type", "text/plain")
	request.Header.Set("Authorization", "Bearer top-secret")
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusUnsupportedMediaType {
		t.Fatalf("text/plain create status=%d", response.StatusCode)
	}

	// Create a source with the bearer token.
	sourcePayload := fmt.Sprintf(`{"name":"test","url":%q,"refresh_policy":"interval","interval_minutes":60}`, upstream.URL)
	request, _ = http.NewRequest(http.MethodPost, httpServer.URL+"/api/sources", strings.NewReader(sourcePayload))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer top-secret")
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusCreated {
		data, _ := io.ReadAll(response.Body)
		t.Fatalf("create source status=%d body=%s", response.StatusCode, data)
	}
	var created struct {
		Source struct {
			ID string `json:"id"`
		} `json:"source"`
	}
	_ = json.NewDecoder(response.Body).Decode(&created)
	response.Body.Close()
	if created.Source.ID == "" {
		t.Fatal("source id empty")
	}

	// Wait for the background fetch and create a profile.
	var bootstrap struct {
		Sources []struct {
			ID         string `json:"id"`
			ProxyCount int    `json:"proxy_count"`
			AliveCount int    `json:"alive_count"`
		} `json:"sources"`
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		request, _ = http.NewRequest(http.MethodGet, httpServer.URL+"/api/bootstrap", nil)
		request.Header.Set("X-Admin-Token", "top-secret")
		response, err = http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		_ = json.NewDecoder(response.Body).Decode(&bootstrap)
		response.Body.Close()
		if len(bootstrap.Sources) == 1 && bootstrap.Sources[0].ProxyCount > 0 {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if len(bootstrap.Sources) != 1 || bootstrap.Sources[0].ProxyCount != 2 {
		t.Fatalf("source not fetched: %#v", bootstrap)
	}

	// Import a subscription file without any upstream URL.
	importBody, _ := json.Marshal(map[string]any{
		"name":     "文件源",
		"filename": "backup.yaml",
		"content":  "proxies:\n  - name: \"🇸🇬 新加坡 01\"\n    type: ss\n    server: 127.0.0.1\n    port: 443\n",
	})
	request, _ = http.NewRequest(http.MethodPost, httpServer.URL+"/api/sources/import", bytes.NewReader(importBody))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Admin-Token", "top-secret")
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusCreated {
		data, _ := io.ReadAll(response.Body)
		t.Fatalf("import source status=%d body=%s", response.StatusCode, data)
	}
	var imported struct {
		Source struct {
			ID         string `json:"id"`
			Kind       string `json:"kind"`
			FileName   string `json:"file_name"`
			URL        string `json:"url"`
			ProxyCount int    `json:"proxy_count"`
		} `json:"source"`
	}
	_ = json.NewDecoder(response.Body).Decode(&imported)
	response.Body.Close()
	if imported.Source.ID == "" || imported.Source.Kind != "file" || imported.Source.URL != "" || imported.Source.FileName != "backup.yaml" || imported.Source.ProxyCount != 1 {
		t.Fatalf("imported source=%#v", imported.Source)
	}

	// File sources reject online refresh with a validation error.
	request, _ = http.NewRequest(http.MethodPost, httpServer.URL+"/api/sources/"+imported.Source.ID+"/refresh", nil)
	request.Header.Set("X-Admin-Token", "top-secret")
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("file source refresh status=%d", response.StatusCode)
	}

	// Re-uploading replaces the file snapshot.
	replaceBody, _ := json.Marshal(map[string]any{
		"filename": "backup-2.yaml",
		"content":  "proxies:\n  - name: \"🇭🇰 香港 01\"\n    type: ss\n    server: 127.0.0.1\n    port: 443\n  - name: \"🇯🇵 日本 01\"\n    type: ss\n    server: 127.0.0.1\n    port: 8443\n",
	})
	request, _ = http.NewRequest(http.MethodPost, httpServer.URL+"/api/sources/"+imported.Source.ID+"/file", bytes.NewReader(replaceBody))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Admin-Token", "top-secret")
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK {
		data, _ := io.ReadAll(response.Body)
		t.Fatalf("replace source file status=%d body=%s", response.StatusCode, data)
	}
	var replaced struct {
		Source struct {
			FileName   string `json:"file_name"`
			ProxyCount int    `json:"proxy_count"`
		} `json:"source"`
	}
	_ = json.NewDecoder(response.Body).Decode(&replaced)
	response.Body.Close()
	if replaced.Source.FileName != "backup-2.yaml" || replaced.Source.ProxyCount != 2 {
		t.Fatalf("replaced source=%#v", replaced.Source)
	}

	// Export all sources as a downloadable JSON bundle.
	request, _ = http.NewRequest(http.MethodGet, httpServer.URL+"/api/sources/export", nil)
	request.Header.Set("X-Admin-Token", "top-secret")
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK || !strings.HasPrefix(response.Header.Get("Content-Disposition"), "attachment;") {
		t.Fatalf("export status=%d disposition=%q", response.StatusCode, response.Header.Get("Content-Disposition"))
	}
	var bundle service.SourceBundle
	if err := json.NewDecoder(response.Body).Decode(&bundle); err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if bundle.Format != service.SourceBundleFormat || bundle.Version != service.SourceBundleVersion || len(bundle.Sources) != 2 {
		t.Fatalf("exported bundle=%#v", bundle)
	}
	var kinds []string
	for _, source := range bundle.Sources {
		kinds = append(kinds, source.Kind)
	}
	if strings.Join(kinds, ",") != "url,file" {
		t.Fatalf("exported kinds=%v", kinds)
	}

	// Importing the same bundle into the same instance skips duplicates.
	bundleBody, _ := json.Marshal(bundle)
	request, _ = http.NewRequest(http.MethodPost, httpServer.URL+"/api/sources/import-bundle", bytes.NewReader(bundleBody))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Admin-Token", "top-secret")
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK {
		data, _ := io.ReadAll(response.Body)
		t.Fatalf("import bundle status=%d body=%s", response.StatusCode, data)
	}
	var importResult service.BundleImportResult
	_ = json.NewDecoder(response.Body).Decode(&importResult)
	response.Body.Close()
	if importResult.Imported != 0 || importResult.Skipped != 2 || importResult.Failed != 0 {
		t.Fatalf("import result=%#v", importResult)
	}

	profilePayload := fmt.Sprintf(`{"name":"输出","source_ids":[%q],"group_by":["region","source"],"group_type":"url-test","custom_groups":[{"name":"测试组","pattern":"香港"}],"only_alive":true,"client_update_hours":6,"rules":["DOMAIN-SUFFIX,example.com,测试组"]}`, created.Source.ID)
	request, _ = http.NewRequest(http.MethodPost, httpServer.URL+"/api/profiles", strings.NewReader(profilePayload))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Admin-Token", "top-secret")
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusCreated {
		data, _ := io.ReadAll(response.Body)
		t.Fatalf("create profile status=%d body=%s", response.StatusCode, data)
	}
	var createdProfile struct {
		Profile struct {
			ID        string   `json:"id"`
			Token     string   `json:"token"`
			GroupBy   []string `json:"group_by"`
			GroupType string   `json:"group_type"`
		} `json:"profile"`
	}
	_ = json.NewDecoder(response.Body).Decode(&createdProfile)
	response.Body.Close()
	if createdProfile.Profile.Token == "" {
		t.Fatal("profile token empty")
	}
	if strings.Join(createdProfile.Profile.GroupBy, ",") != "region,source" || createdProfile.Profile.GroupType != "url-test" {
		t.Fatalf("profile grouping was not normalized: %#v", createdProfile.Profile)
	}

	// The rule lab resolves a domain through the generated rule and group chain.
	simulateBody := `{"input":"https://example.com/path","port":443,"network":"tcp"}`
	request, _ = http.NewRequest(http.MethodPost, httpServer.URL+"/api/profiles/"+createdProfile.Profile.ID+"/simulate", strings.NewReader(simulateBody))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Admin-Token", "top-secret")
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK {
		data, _ := io.ReadAll(response.Body)
		t.Fatalf("simulate status=%d body=%s", response.StatusCode, data)
	}
	var simulation model.RuleSimulation
	if err := json.NewDecoder(response.Body).Decode(&simulation); err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if simulation.Query.Host != "example.com" || simulation.Matched == nil || simulation.Matched.Type != "DOMAIN-SUFFIX" {
		t.Fatalf("simulation query=%#v matched=%#v", simulation.Query, simulation.Matched)
	}
	if simulation.Result.Kind != "node" || simulation.Result.Name != "🇭🇰 香港 01" {
		t.Fatalf("simulation result=%#v path=%#v", simulation.Result, simulation.Path)
	}

	// Invalid rule-lab input is a 400, not a 500.
	request, _ = http.NewRequest(http.MethodPost, httpServer.URL+"/api/profiles/"+createdProfile.Profile.ID+"/simulate", strings.NewReader(`{"input":""}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Admin-Token", "top-secret")
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("empty simulate status=%d", response.StatusCode)
	}

	// Streaming health checks return NDJSON progress for the current filter.
	streamBody := `{"country":"HK"}`
	request, _ = http.NewRequest(http.MethodPost, httpServer.URL+"/api/health/check/stream", strings.NewReader(streamBody))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Admin-Token", "top-secret")
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK {
		data, _ := io.ReadAll(response.Body)
		response.Body.Close()
		t.Fatalf("stream status=%d body=%s", response.StatusCode, data)
	}
	if !strings.HasPrefix(response.Header.Get("Content-Type"), "application/x-ndjson") {
		t.Fatalf("stream content-type=%q", response.Header.Get("Content-Type"))
	}
	var streamEvents []service.CheckStreamEvent
	scanner := bufio.NewScanner(response.Body)
	for scanner.Scan() {
		var event service.CheckStreamEvent
		if err := json.Unmarshal(scanner.Bytes(), &event); err != nil {
			t.Fatalf("stream line=%q err=%v", scanner.Text(), err)
		}
		streamEvents = append(streamEvents, event)
	}
	response.Body.Close()
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	if len(streamEvents) < 3 || streamEvents[0].Type != "start" || streamEvents[len(streamEvents)-1].Type != "done" {
		t.Fatalf("stream events=%#v", streamEvents)
	}
	progressCount := 0
	for _, event := range streamEvents {
		if event.Type == "progress" {
			progressCount++
			if event.Node == nil || event.Node.Country.Code != "HK" {
				t.Fatalf("stream progress=%#v", event)
			}
		}
	}
	done := streamEvents[len(streamEvents)-1]
	if progressCount == 0 || done.Completed != done.Total || done.Total != 2 {
		t.Fatalf("stream progress-count=%d done=%#v", progressCount, done)
	}

	// Lucky-node API and the temporary public subscription.
	request, _ = http.NewRequest(http.MethodGet, httpServer.URL+"/api/profiles/"+createdProfile.Profile.ID+"/lucky", nil)
	request.Header.Set("X-Admin-Token", "top-secret")
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK {
		data, _ := io.ReadAll(response.Body)
		t.Fatalf("lucky status=%d body=%s", response.StatusCode, data)
	}
	var lucky service.LuckyNode
	if err := json.NewDecoder(response.Body).Decode(&lucky); err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if lucky.Node.Name == "" || lucky.Candidates == 0 || lucky.LuckyPath != "/sub/"+createdProfile.Profile.Token+"/lucky" {
		t.Fatalf("lucky=%#v", lucky)
	}
	response, err = http.Get(httpServer.URL + lucky.LuckyPath)
	if err != nil {
		t.Fatal(err)
	}
	luckyBody, _ := io.ReadAll(response.Body)
	response.Body.Close()
	if response.StatusCode != http.StatusOK || !bytes.Contains(luckyBody, []byte(lucky.Node.Name)) {
		t.Fatalf("lucky subscription status=%d body=%s", response.StatusCode, luckyBody)
	}
	if response.Header.Get("X-ClashRev-Lucky-Date") != lucky.Date {
		t.Fatalf("lucky date header=%q", response.Header.Get("X-ClashRev-Lucky-Date"))
	}

	// Public subscription needs no admin token.
	response, err = http.Get(httpServer.URL + "/sub/" + createdProfile.Profile.Token)
	if err != nil {
		t.Fatal(err)
	}
	subBody, _ := io.ReadAll(response.Body)
	response.Body.Close()
	if response.StatusCode != 200 {
		t.Fatalf("subscription status=%d body=%s", response.StatusCode, subBody)
	}
	if !strings.Contains(string(subBody), "香港 01") || strings.Contains(string(subBody), "日本 Dead") {
		t.Fatalf("unexpected subscription:\n%s", subBody)
	}
	for _, needle := range []string{"测试组", "📦", "url-test"} {
		if !strings.Contains(string(subBody), needle) {
			t.Fatalf("subscription missing %q:\n%s", needle, subBody)
		}
	}
	if response.Header.Get("Profile-Update-Interval") != "6" {
		t.Fatalf("profile update header=%q", response.Header.Get("Profile-Update-Interval"))
	}
	if !strings.Contains(response.Header.Get("Subscription-Userinfo"), "total=100") {
		t.Fatalf("userinfo header=%q", response.Header.Get("Subscription-Userinfo"))
	}
	if response.Header.Get("X-ClashRev-Nodes") != "1" {
		t.Fatalf("node header=%q", response.Header.Get("X-ClashRev-Nodes"))
	}

	// Invalid token is a 404, not an auth challenge.
	response, err = http.Get(httpServer.URL + "/sub/not-a-token")
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusNotFound {
		t.Fatalf("invalid token status=%d", response.StatusCode)
	}

	// Admin config download uses a filename* header with the Chinese name.
	request, _ = http.NewRequest(http.MethodGet, httpServer.URL+"/api/profiles/"+createdProfile.Profile.ID+"/config", nil)
	request.Header.Set("Authorization", "Bearer top-secret")
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	disposition := response.Header.Get("Content-Disposition")
	if response.StatusCode != 200 || !strings.Contains(disposition, "filename*=UTF-8''") || !strings.Contains(disposition, `filename="clashrev.yaml"`) {
		t.Fatalf("config download status=%d disposition=%q", response.StatusCode, disposition)
	}

	// The report endpoint is authenticated and summarizes sources.
	request, _ = http.NewRequest(http.MethodGet, httpServer.URL+"/api/report", nil)
	request.Header.Set("Authorization", "Bearer top-secret")
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK {
		data, _ := io.ReadAll(response.Body)
		t.Fatalf("report status=%d body=%s", response.StatusCode, data)
	}
	var report service.Report
	if err := json.NewDecoder(response.Body).Decode(&report); err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if len(report.Sources) != 2 || report.GeneratedAt.IsZero() || report.Grade == "" {
		t.Fatalf("report=%#v", report)
	}

	// Unknown API route remains JSON.
	request, _ = http.NewRequest(http.MethodGet, httpServer.URL+"/api/missing", nil)
	request.Header.Set("Authorization", "Bearer top-secret")
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusNotFound || !strings.HasPrefix(response.Header.Get("Content-Type"), "application/json") {
		t.Fatalf("unknown api status=%d type=%q", response.StatusCode, response.Header.Get("Content-Type"))
	}
}

func TestRedactPath(t *testing.T) {
	if got := redactPath("/sub/secret-token"); got != "/sub/[redacted]" {
		t.Fatalf("redact=%q", got)
	}
	if got := redactPath("/sub/secret-token/meta"); got != "/sub/[redacted]/meta" {
		t.Fatalf("redact=%q", got)
	}
	if got := redactPath("/api/bootstrap"); got != "/api/bootstrap" {
		t.Fatalf("redact=%q", got)
	}
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func TestWriteServiceErrorReportsUpstreamStatusAndBody(t *testing.T) {
	server := &Server{log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	recorder := httptest.NewRecorder()
	server.writeServiceError(recorder, &fetch.UpstreamError{
		Status:      http.StatusForbidden,
		ContentType: "text/html",
		Body:        "403 禁止访问 抱歉，您的访问被拒绝了。",
	})
	if recorder.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", recorder.Code)
	}
	var payload struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if payload.Error.Code != "upstream_error" {
		t.Fatalf("code = %q", payload.Error.Code)
	}
	if !strings.Contains(payload.Error.Message, "HTTP 403") || !strings.Contains(payload.Error.Message, "禁止访问") {
		t.Fatalf("message = %q", payload.Error.Message)
	}
	if strings.Contains(payload.Error.Message, "服务器内部错误") {
		t.Fatalf("upstream failure was reported as internal error: %q", payload.Error.Message)
	}
}

func TestRefreshEndpointReturnsUpstreamStatusAndBody(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, "<html><body><h1>403 禁止访问</h1><p>抱歉，您的访问被拒绝了。</p><p>使用了代理或VPN</p><script>alert(1)</script></body></html>")
	}))
	defer upstream.Close()

	dir := t.TempDir()
	cfg := config.Config{
		Addr: "127.0.0.1:0", DataDir: dir, AdminToken: "top-secret", UserAgent: "test",
		FetchTimeout: 3 * time.Second, ProbeTimeout: 400 * time.Millisecond, ProbeConcurrency: 4,
		ProbeTTL: time.Minute, ProbeWait: 3 * time.Second, HealthInterval: time.Minute,
		SchedulerInterval: 15 * time.Second, MaxBodyBytes: 2 << 20, Timezone: "Local",
		Location: time.Local, ShutdownTimeout: time.Second, OnDemandTimeout: 2 * time.Second,
	}
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := service.New(cfg, st, slog.New(slog.NewTextHandler(io.Discard, nil)), "test")
	if err != nil {
		t.Fatal(err)
	}
	handler := New(cfg, svc, slog.New(slog.NewTextHandler(io.Discard, nil)), web.FS).Handler()
	httpServer := httptest.NewServer(handler)
	defer httpServer.Close()

	payload := fmt.Sprintf(`{"name":"blocked","url":%q,"refresh_policy":"manual"}`, upstream.URL)
	request, _ := http.NewRequest(http.MethodPost, httpServer.URL+"/api/sources", strings.NewReader(payload))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer top-secret")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusCreated {
		body, _ := io.ReadAll(response.Body)
		t.Fatalf("create status=%d body=%s", response.StatusCode, body)
	}
	var created struct {
		Source struct {
			ID string `json:"id"`
		} `json:"source"`
	}
	_ = json.NewDecoder(response.Body).Decode(&created)
	response.Body.Close()

	// Creating a source starts a background fetch. The manual refresh now
	// answers 409 while that fetch is in flight instead of silently queueing,
	// so wait for the initial attempt to finish first.
	deadline := time.Now().Add(5 * time.Second)
	for {
		refreshing := false
		for _, source := range svc.BootstrapData().Sources {
			if source.ID == created.Source.ID && source.Refreshing {
				refreshing = true
			}
		}
		if !refreshing {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("initial background refresh did not finish")
		}
		time.Sleep(20 * time.Millisecond)
	}

	request, _ = http.NewRequest(http.MethodPost, httpServer.URL+"/api/sources/"+created.Source.ID+"/refresh", nil)
	request.Header.Set("Authorization", "Bearer top-secret")
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusBadGateway {
		body, _ := io.ReadAll(response.Body)
		t.Fatalf("refresh status=%d body=%s", response.StatusCode, body)
	}
	var failure struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.NewDecoder(response.Body).Decode(&failure); err != nil {
		t.Fatal(err)
	}
	if failure.Error.Code != "upstream_error" {
		t.Fatalf("code = %q", failure.Error.Code)
	}
	for _, want := range []string{"HTTP 403", "禁止访问", "使用了代理或VPN"} {
		if !strings.Contains(failure.Error.Message, want) {
			t.Fatalf("message %q missing %q", failure.Error.Message, want)
		}
	}
	if strings.Contains(failure.Error.Message, "alert(1)") || strings.Contains(failure.Error.Message, "<html") {
		t.Fatalf("message leaked markup: %q", failure.Error.Message)
	}
}
