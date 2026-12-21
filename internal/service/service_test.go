package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"clashrev/internal/config"
	"clashrev/internal/fetch"
	"clashrev/internal/health"
	"clashrev/internal/model"
	"clashrev/internal/store"
)

type testEnv struct {
	svc     *Service
	cfg     config.Config
	dir     string
	logger  *slog.Logger
	server  *httptest.Server
	proxies []net.Listener
}

func newTestEnv(t *testing.T, upstream string) *testEnv {
	t.Helper()
	dir := t.TempDir()
	cfg := config.Config{
		Addr:              "127.0.0.1:0",
		DataDir:           dir,
		UserAgent:         "clashrev-test",
		FetchTimeout:      3 * time.Second,
		ProbeTimeout:      500 * time.Millisecond,
		ProbeConcurrency:  8,
		ProbeTTL:          time.Minute,
		ProbeWait:         3 * time.Second,
		HealthInterval:    time.Minute,
		SchedulerInterval: 15 * time.Second,
		MaxBodyBytes:      4 << 20,
		Timezone:          "Local",
		Location:          time.Local,
		ShutdownTimeout:   time.Second,
		OnDemandTimeout:   2 * time.Second,
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := New(cfg, st, logger, "test")
	if err != nil {
		t.Fatal(err)
	}
	env := &testEnv{svc: svc, cfg: cfg, dir: dir, logger: logger}
	if upstream != "" {
		env.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/yaml")
			w.Header().Set("Subscription-Userinfo", "upload=100; download=200; total=1000; expire=1893456000")
			_, _ = io.WriteString(w, upstream)
		}))
		t.Cleanup(env.server.Close)
	}
	t.Cleanup(func() {
		for _, listener := range env.proxies {
			_ = listener.Close()
		}
	})
	return env
}

func (e *testEnv) liveProxy(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	e.proxies = append(e.proxies, listener)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()
	return listener.Addr().(*net.TCPAddr).Port
}

func deadPort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	_ = listener.Close()
	return port
}

func (e *testEnv) waitSource(t *testing.T, id string) model.Source {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		source, err := e.svc.FindSource(id)
		if err == nil && source.LastSuccessAt != nil && source.ProxyCount > 0 {
			return source
		}
		time.Sleep(20 * time.Millisecond)
	}
	source, _ := e.svc.FindSource(id)
	t.Fatalf("source did not refresh: %#v", source)
	return model.Source{}
}

func TestEndToEndSubscriptionAndPersistence(t *testing.T) {
	env := newTestEnv(t, "")
	hk := env.liveProxy(t)
	jp := env.liveProxy(t)
	dead := deadPort(t)
	upstream := fmt.Sprintf(`
proxies:
  - name: "🇭🇰 香港 01"
    type: socks5
    server: 127.0.0.1
    port: %d
  - name: "🇯🇵 日本 01"
    type: socks5
    server: 127.0.0.1
    port: %d
  - name: "🇺🇸 美国 Dead"
    type: vmess
    server: 127.0.0.1
    port: %d
    uuid: 11111111-1111-1111-1111-111111111111
  - name: "🇸🇬 新加坡 UDP"
    type: hysteria2
    server: 127.0.0.1
    port: 443
    password: test
`, hk, jp, dead)
	env.svc = mustNewService(t, env.cfg, env.dir, env.logger)
	upstreamServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/yaml")
		w.Header().Set("Subscription-Userinfo", "upload=100; download=200; total=1000; expire=1893456000")
		_, _ = io.WriteString(w, upstream)
	}))
	defer upstreamServer.Close()

	source, err := env.svc.CreateSource(SourceInput{
		Name: "main", URL: upstreamServer.URL, RefreshPolicy: model.RefreshInterval, IntervalMinutes: 60,
	})
	if err != nil {
		t.Fatal(err)
	}
	env.waitSource(t, source.ID)

	profile, err := env.svc.CreateProfile(ProfileInput{
		Name: "daily", SourceIDs: []string{source.ID}, GroupMode: model.GroupRegion,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	sub, err := env.svc.SubscriptionByToken(ctx, profile.Token)
	if err != nil {
		t.Fatal(err)
	}
	if sub.Result.NodeCount != 4 {
		t.Fatalf("NodeCount=%d", sub.Result.NodeCount)
	}
	if len(sub.Result.Nodes) != 2 {
		t.Fatalf("alive output=%d, want 2\n%s", len(sub.Result.Nodes), sub.Body)
	}
	if sub.Result.Regions != 2 {
		t.Fatalf("regions=%d", sub.Result.Regions)
	}
	if sub.UserInfo == nil || sub.UserInfo.Total != 1000 || sub.UserInfo.Expire == 0 {
		t.Fatalf("userinfo=%#v", sub.UserInfo)
	}
	for _, needle := range []string{"🇭🇰 香港", "🇯🇵 日本", "香港 01", "日本 01"} {
		if !strings.Contains(string(sub.Body), needle) {
			t.Fatalf("subscription missing %q\n%s", needle, sub.Body)
		}
	}
	for _, needle := range []string{"美国 Dead", "新加坡 UDP"} {
		if strings.Contains(string(sub.Body), needle) {
			t.Fatalf("subscription should not contain %q", needle)
		}
	}
	var doc struct {
		Proxies     []map[string]any `yaml:"proxies"`
		ProxyGroups []struct {
			Name    string   `yaml:"name"`
			Type    string   `yaml:"type"`
			Proxies []string `yaml:"proxies"`
		} `yaml:"proxy-groups"`
		Rules []string `yaml:"rules"`
	}
	if err := yaml.Unmarshal(sub.Body, &doc); err != nil {
		t.Fatalf("invalid YAML: %v", err)
	}
	if len(doc.Proxies) != 2 || len(doc.ProxyGroups) < 6 {
		t.Fatalf("yaml proxies=%d groups=%d", len(doc.Proxies), len(doc.ProxyGroups))
	}

	bootstrap := env.svc.BootstrapData()
	if bootstrap.Overview.Alive != 2 || bootstrap.Overview.Dead != 1 || bootstrap.Overview.Unverified != 1 {
		t.Fatalf("overview=%#v", bootstrap.Overview)
	}
	if len(bootstrap.Profiles) != 1 || bootstrap.Profiles[0].IncludedCount != 2 || bootstrap.Profiles[0].RegionCount != 2 {
		t.Fatalf("profile view=%#v", bootstrap.Profiles)
	}
	if bootstrap.Overview.Regions != 2 {
		t.Fatalf("overview regions=%d, want 2 alive regions", bootstrap.Overview.Regions)
	}

	// A fresh service must load state and snapshots from disk.
	reloaded := mustNewService(t, env.cfg, env.dir, env.logger)
	loaded, err := reloaded.FindSource(source.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.ProxyCount != 4 || loaded.LastSuccessAt == nil {
		t.Fatalf("reloaded source=%#v", loaded)
	}
	sub2, err := reloaded.SubscriptionByToken(context.Background(), profile.Token)
	if err != nil {
		t.Fatal(err)
	}
	if len(sub2.Result.Nodes) != 2 {
		t.Fatalf("reloaded subscription nodes=%d", len(sub2.Result.Nodes))
	}

	rotated, err := reloaded.RotateToken(profile.ID)
	if err != nil {
		t.Fatal(err)
	}
	if rotated.Token == profile.Token {
		t.Fatal("token did not change")
	}
	if _, err := reloaded.SubscriptionByToken(context.Background(), profile.Token); !errors.Is(err, ErrNotFound) {
		t.Fatalf("old token error=%v", err)
	}
	if _, err := reloaded.SubscriptionByToken(context.Background(), rotated.Token); err != nil {
		t.Fatalf("new token: %v", err)
	}
}

func TestImportSubscriptionFile(t *testing.T) {
	env := newTestEnv(t, "")
	content := `proxies:
  - name: "🇸🇬 新加坡 01"
    type: socks5
    server: 127.0.0.1
    port: 1080
  - name: "🇭🇰 香港 01"
    type: vmess
    server: 127.0.0.1
    port: 443
    uuid: 11111111-1111-1111-1111-111111111111
`
	source, err := env.svc.ImportSource(FileSourceInput{FileName: "机场备份.yaml", Content: content})
	if err != nil {
		t.Fatal(err)
	}
	if !source.IsFile() || source.Kind != model.SourceKindFile {
		t.Fatalf("imported source kind=%q", source.Kind)
	}
	if source.URL != "" || source.FileName != "机场备份.yaml" || source.Name != "机场备份" {
		t.Fatalf("imported source=%#v", source)
	}
	if source.ProxyCount != 2 || source.RefreshPolicy != model.RefreshManual || source.NextRefreshAt != nil {
		t.Fatalf("imported source state=%#v", source)
	}
	if source.LastSuccessAt == nil {
		t.Fatal("import should count as a successful snapshot")
	}
	if _, err := os.Stat(filepath.Join(env.dir, "snapshots", source.ID+".json")); err != nil {
		t.Fatalf("snapshot not persisted: %v", err)
	}

	profile, err := env.svc.CreateProfile(ProfileInput{
		Name: "p", SourceIDs: []string{source.ID}, OnlyAlive: boolPtr(false),
	})
	if err != nil {
		t.Fatal(err)
	}
	preview, err := env.svc.PreviewProfile(context.Background(), profile.ID)
	if err != nil {
		t.Fatal(err)
	}
	if preview.Total != 2 {
		t.Fatalf("preview total=%d", preview.Total)
	}

	// File sources have no upstream URL and must not be refreshed online.
	if _, err := env.svc.RefreshSource(context.Background(), source.ID, true); !errors.Is(err, ErrInvalid) {
		t.Fatalf("file refresh error=%v", err)
	}
	unchanged, err := env.svc.FindSource(source.ID)
	if err != nil {
		t.Fatal(err)
	}
	if unchanged.LastError != "" || unchanged.ProxyCount != 2 {
		t.Fatalf("failed file refresh mutated source=%#v", unchanged)
	}

	// Re-uploading replaces the snapshot and keeps the source identity.
	updated, err := env.svc.ReplaceSourceFile(source.ID, FileSourceInput{
		FileName: "机场备份-新.yaml",
		Content: `proxies:
  - name: "🇯🇵 日本 01"
    type: trojan
    server: 127.0.0.1
    port: 8443
    password: secret
`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if updated.ProxyCount != 1 || updated.FileName != "机场备份-新.yaml" || updated.Name != "机场备份" {
		t.Fatalf("replaced source=%#v", updated)
	}
	if updated.LastError != "" || updated.NextRefreshAt != nil {
		t.Fatalf("replaced source state=%#v", updated)
	}

	// Metadata edits are allowed; adding a URL is not.
	if _, err := env.svc.UpdateSource(source.ID, SourceInput{Name: "重命名", Enabled: boolPtr(false)}); err != nil {
		t.Fatal(err)
	}
	renamed, err := env.svc.FindSource(source.ID)
	if err != nil {
		t.Fatal(err)
	}
	if renamed.Name != "重命名" || renamed.Enabled || renamed.ProxyCount != 1 {
		t.Fatalf("renamed source=%#v", renamed)
	}
	if _, err := env.svc.UpdateSource(source.ID, SourceInput{Name: "x", URL: "https://example.com/a"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("file source URL update error=%v", err)
	}

	if _, err := env.svc.ImportSource(FileSourceInput{Content: "   "}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty content error=%v", err)
	}
	if _, err := env.svc.ImportSource(FileSourceInput{Content: "not a clash config"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid content error=%v", err)
	}

	// Reload from disk preserves the file source and its snapshot.
	reloaded := mustNewService(t, env.cfg, env.dir, env.logger)
	loaded, err := reloaded.FindSource(source.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !loaded.IsFile() || loaded.FileName != "机场备份-新.yaml" || loaded.ProxyCount != 1 {
		t.Fatalf("reloaded source=%#v", loaded)
	}
	if _, err := reloaded.PreviewProfile(context.Background(), profile.ID); err != nil {
		t.Fatalf("reloaded preview: %v", err)
	}
}

func TestSourceBundleExportImport(t *testing.T) {
	env := newTestEnv(t, "")
	fileSource, err := env.svc.ImportSource(FileSourceInput{
		Name:     "本地备份",
		FileName: "backup.yaml",
		Content: `proxies:
  - name: "🇭🇰 香港 01"
    type: ss
    server: 127.0.0.1
    port: 443
    cipher: aes-128-gcm
    password: secret
`,
	})
	if err != nil {
		t.Fatal(err)
	}
	urlSource, err := env.svc.CreateSource(SourceInput{
		Name:            "在线机场",
		URL:             "https://example.com/api/v1/client/subscribe?token=private",
		RefreshPolicy:   model.RefreshManual,
		IntervalMinutes: 90,
		Enabled:         boolPtr(false),
		Proxy:           "socks5://127.0.0.1:1080",
	})
	if err != nil {
		t.Fatal(err)
	}

	bundle := env.svc.ExportSources()
	if bundle.Format != SourceBundleFormat || bundle.Version != SourceBundleVersion || len(bundle.Sources) != 2 {
		t.Fatalf("bundle header=%#v", bundle)
	}
	if bundle.Sources[0].Kind != "file" || bundle.Sources[1].Kind != "url" {
		t.Fatalf("bundle kinds=%q,%q", bundle.Sources[0].Kind, bundle.Sources[1].Kind)
	}
	if len(bundle.Sources[0].Proxies) != 1 || bundle.Sources[1].URL != urlSource.URL || bundle.Sources[1].Proxy != urlSource.Proxy {
		t.Fatalf("bundle contents=%#v", bundle.Sources)
	}

	// Import the backup into a brand-new instance.
	freshDir := t.TempDir()
	fresh := mustNewService(t, env.cfg, freshDir, env.logger)
	result, err := fresh.ImportSources(bundle)
	if err != nil {
		t.Fatal(err)
	}
	if result.Imported != 2 || result.Skipped != 0 || result.Failed != 0 {
		t.Fatalf("import result=%#v", result)
	}
	restored, err := fresh.FindSource(fileSource.ID)
	if err == nil {
		t.Fatalf("source IDs must not be reused: %#v", restored)
	}
	sources := fresh.Sources()
	if len(sources) != 2 {
		t.Fatalf("restored sources=%#v", sources)
	}
	var restoredFile, restoredURL model.Source
	for _, source := range sources {
		if source.IsFile() {
			restoredFile = source
		} else {
			restoredURL = source
		}
	}
	if !restoredFile.IsFile() || restoredFile.FileName != "backup.yaml" || restoredFile.ProxyCount != 1 || restoredFile.Name != "本地备份" {
		t.Fatalf("restored file source=%#v", restoredFile)
	}
	if restoredURL.URL != urlSource.URL || restoredURL.RefreshPolicy != model.RefreshManual || restoredURL.Enabled || restoredURL.Proxy != urlSource.Proxy {
		t.Fatalf("restored url source=%#v", restoredURL)
	}
	profile, err := fresh.CreateProfile(ProfileInput{Name: "p", SourceIDs: []string{restoredFile.ID}, OnlyAlive: boolPtr(false)})
	if err != nil {
		t.Fatal(err)
	}
	preview, err := fresh.PreviewProfile(context.Background(), profile.ID)
	if err != nil {
		t.Fatal(err)
	}
	if preview.Total != 1 {
		t.Fatalf("restored file preview total=%d", preview.Total)
	}

	// Importing the same backup again only skips duplicates.
	again, err := fresh.ImportSources(bundle)
	if err != nil {
		t.Fatal(err)
	}
	if again.Imported != 0 || again.Skipped != 2 || again.Failed != 0 {
		t.Fatalf("duplicate import result=%#v", again)
	}

	if _, err := fresh.ImportSources(SourceBundle{Format: "other", Version: 1}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad format error=%v", err)
	}
	if _, err := fresh.ImportSources(SourceBundle{Format: SourceBundleFormat, Version: 99}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad version error=%v", err)
	}

	bad := SourceBundle{
		Format:  SourceBundleFormat,
		Version: SourceBundleVersion,
		Sources: []BundleSource{{Name: "坏文件", Kind: "file", Proxies: []map[string]any{{"name": "x"}}}},
	}
	badResult, err := fresh.ImportSources(bad)
	if err != nil {
		t.Fatal(err)
	}
	if badResult.Imported != 0 || badResult.Failed != 1 || len(badResult.Errors) != 1 {
		t.Fatalf("bad file import result=%#v", badResult)
	}
}

func TestSourceValidationAndConflict(t *testing.T) {
	env := newTestEnv(t, "proxies:\n  - name: n\n    type: ss\n    server: 1.1.1.1\n    port: 443\n")
	env.svc = mustNewService(t, env.cfg, env.dir, env.logger)
	if _, err := env.svc.CreateSource(SourceInput{URL: "ftp://example.com", RefreshPolicy: model.RefreshManual}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unsupported scheme error=%v", err)
	}
	if _, err := env.svc.CreateSource(SourceInput{URL: "https://example.com/a", RefreshPolicy: "weird"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad policy error=%v", err)
	}
	if _, err := env.svc.CreateSource(SourceInput{URL: "https://example.com/a", RefreshPolicy: model.RefreshDaily, DailyAt: "25:00"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad daily error=%v", err)
	}
	if _, err := env.svc.CreateSource(SourceInput{URL: "https://example.com/a", RefreshPolicy: model.RefreshManual, Proxy: "ftp://127.0.0.1:21"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad proxy error=%v", err)
	}
	source, err := env.svc.CreateSource(SourceInput{Name: "s", URL: "https://example.com/a", RefreshPolicy: model.RefreshManual, Enabled: boolPtr(false)})
	if err != nil {
		t.Fatal(err)
	}
	if source.NextRefreshAt != nil {
		t.Fatal("disabled source should not have next refresh")
	}
	profile, err := env.svc.CreateProfile(ProfileInput{Name: "p", SourceIDs: []string{source.ID}})
	if err != nil {
		t.Fatal(err)
	}
	if err := env.svc.DeleteSource(source.ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("delete in-use source error=%v", err)
	}
	if err := env.svc.DeleteProfile(profile.ID); err != nil {
		t.Fatal(err)
	}
	if err := env.svc.DeleteSource(source.ID); err != nil {
		t.Fatal(err)
	}
}

func TestSourceRefreshThroughProxy(t *testing.T) {
	env := newTestEnv(t, "")
	env.svc = mustNewService(t, env.cfg, env.dir, env.logger)
	var hits atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Host != "upstream.invalid" {
			t.Errorf("proxy received unexpected URL: %s", r.URL.String())
		}
		w.Header().Set("Content-Type", "text/yaml")
		_, _ = io.WriteString(w, "proxies:\n  - name: \"🇭🇰 香港 01\"\n    type: ss\n    server: 1.1.1.1\n    port: 443\n")
	}))
	defer proxy.Close()

	source, err := env.svc.CreateSource(SourceInput{
		Name:          "proxied",
		URL:           "http://upstream.invalid/sub",
		RefreshPolicy: model.RefreshManual,
		Proxy:         proxy.URL,
	})
	if err != nil {
		t.Fatal(err)
	}
	updated := env.waitSource(t, source.ID)
	if updated.Proxy != proxy.URL || updated.ProxyCount != 1 {
		t.Fatalf("source after proxied refresh=%#v", updated)
	}
	if hits.Load() == 0 {
		t.Fatal("subscription was not fetched through the configured proxy")
	}
}

func TestComputeNextAndDaily(t *testing.T) {
	env := newTestEnv(t, "")
	env.svc.cfg.Location = time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 1, 2, 10, 30, 0, 0, env.svc.cfg.Location)
	source := model.Source{Enabled: true, RefreshPolicy: model.RefreshInterval, IntervalMinutes: 30}
	next := env.svc.computeNext(source, now, true)
	if next == nil || !next.Equal(now.Add(30*time.Minute)) {
		t.Fatalf("interval next=%v", next)
	}
	daily := model.Source{Enabled: true, RefreshPolicy: model.RefreshDaily, DailyAt: "04:00"}
	next = env.svc.computeNext(daily, now, true)
	want := time.Date(2026, 1, 3, 4, 0, 0, 0, env.svc.cfg.Location)
	if next == nil || !next.Equal(want) {
		t.Fatalf("daily next=%v, want %v", next, want)
	}
}

func TestProfileStructuredGroupingPersists(t *testing.T) {
	env := newTestEnv(t, "")
	source, err := env.svc.ImportSource(FileSourceInput{
		FileName: "group.yaml",
		Content: `proxies:
  - name: "🇭🇰 香港 01"
    type: ss
    server: 127.0.0.1
    port: 443
    cipher: aes-128-gcm
    password: test
`,
	})
	if err != nil {
		t.Fatal(err)
	}

	profile, err := env.svc.CreateProfile(ProfileInput{
		Name:              "grouped",
		SourceIDs:         []string{source.ID},
		OnlyAlive:         boolPtr(false),
		GroupBy:           []string{model.GroupByRegion, model.GroupBySource},
		GroupType:         model.GroupTypeURLTest,
		CustomGroups:      []model.CustomGroup{{Name: "流媒体", Pattern: "(?i)netflix"}},
		ClientUpdateHours: 6,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(profile.GroupBy, []string{model.GroupByRegion, model.GroupBySource}) {
		t.Fatalf("group_by=%v", profile.GroupBy)
	}
	if profile.GroupType != model.GroupTypeURLTest {
		t.Fatalf("group_type=%q", profile.GroupType)
	}
	if profile.GroupMode != model.GroupCustom {
		t.Fatalf("group_mode=%q, want derived custom", profile.GroupMode)
	}
	if len(profile.CustomGroups) != 1 || profile.CustomGroups[0].Name != "流媒体" {
		t.Fatalf("custom_groups=%#v", profile.CustomGroups)
	}

	env.svc = mustNewService(t, env.cfg, env.dir, env.logger)
	reloaded, err := env.svc.FindProfile(profile.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(reloaded.GroupBy, []string{model.GroupByRegion, model.GroupBySource}) ||
		reloaded.GroupType != model.GroupTypeURLTest ||
		len(reloaded.CustomGroups) != 1 {
		t.Fatalf("reloaded grouping=%#v", reloaded)
	}
}

func TestProfileManualGroupsSurviveUnrelatedUpdates(t *testing.T) {
	env := newTestEnv(t, "")
	source, err := env.svc.ImportSource(FileSourceInput{FileName: "manual.yaml", Content: `proxies:
  - name: "🇭🇰 香港 AI 01"
    type: ss
    server: 127.0.0.1
    port: 443
    cipher: aes-128-gcm
    password: test
`})
	if err != nil {
		t.Fatal(err)
	}
	profile, err := env.svc.CreateProfile(ProfileInput{
		Name:      "manual",
		SourceIDs: []string{source.ID},
		OnlyAlive: boolPtr(false),
		ManualGroups: []model.ManualGroup{
			{Name: "AI 服务", Type: "URL-TEST", Keywords: []string{"AI", "ai", " "}, Regions: []string{"hk", "HK"}, Exclude: []string{"实验"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(profile.ManualGroups) != 1 || profile.ManualGroups[0].Name != "AI 服务" ||
		profile.ManualGroups[0].Type != model.GroupTypeURLTest ||
		!slices.Equal(profile.ManualGroups[0].Keywords, []string{"AI"}) ||
		!slices.Equal(profile.ManualGroups[0].Regions, []string{"HK"}) {
		t.Fatalf("manual_groups=%#v", profile.ManualGroups)
	}

	env.svc = mustNewService(t, env.cfg, env.dir, env.logger)
	persisted, err := env.svc.FindProfile(profile.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(persisted.ManualGroups) != 1 || persisted.ManualGroups[0].Name != "AI 服务" {
		t.Fatalf("manual groups lost after reload: %#v", persisted.ManualGroups)
	}

	// An update that predates the feature (nil manual_groups) must preserve the
	// curated groups instead of dropping them.
	if _, err := env.svc.UpdateProfile(profile.ID, ProfileInput{
		Name:      "manual renamed",
		SourceIDs: []string{source.ID},
		OnlyAlive: boolPtr(false),
	}); err != nil {
		t.Fatal(err)
	}
	reloaded, err := env.svc.FindProfile(profile.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(reloaded.ManualGroups) != 1 || reloaded.ManualGroups[0].Name != "AI 服务" {
		t.Fatalf("manual groups lost after unrelated update: %#v", reloaded.ManualGroups)
	}

	// An explicit empty array clears them.
	if _, err := env.svc.UpdateProfile(profile.ID, ProfileInput{
		Name:         "manual cleared",
		SourceIDs:    []string{source.ID},
		OnlyAlive:    boolPtr(false),
		ManualGroups: []model.ManualGroup{},
	}); err != nil {
		t.Fatal(err)
	}
	cleared, err := env.svc.FindProfile(profile.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(cleared.ManualGroups) != 0 {
		t.Fatalf("manual groups not cleared: %#v", cleared.ManualGroups)
	}
}

func TestProfileManualGroupRefreshesAfterSourceUpdate(t *testing.T) {
	env := newTestEnv(t, "")
	source, err := env.svc.ImportSource(FileSourceInput{FileName: "manual.yaml", Content: `proxies:
  - name: "🇯🇵 日本 AI 01"
    type: ss
    server: jp1.example.com
    port: 443
    cipher: aes-128-gcm
    password: test
`})
	if err != nil {
		t.Fatal(err)
	}
	profile, err := env.svc.CreateProfile(ProfileInput{
		Name:      "manual refresh",
		SourceIDs: []string{source.ID},
		OnlyAlive: boolPtr(false),
		ManualGroups: []model.ManualGroup{
			{Name: "AI 服务", Keywords: []string{"AI"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	manualGroupNodes := func() []string {
		preview, err := env.svc.PreviewProfile(context.Background(), profile.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, group := range preview.Groups {
			if group.Name == "AI 服务" {
				return group.Nodes
			}
		}
		return nil
	}
	if got := manualGroupNodes(); len(got) != 1 || got[0] != "🇯🇵 日本 AI 01" {
		t.Fatalf("initial manual nodes=%v", got)
	}
	if _, err := env.svc.ReplaceSourceFile(source.ID, FileSourceInput{FileName: "manual.yaml", Content: `proxies:
  - name: "🇯🇵 日本 AI 01"
    type: ss
    server: jp1.example.com
    port: 443
    cipher: aes-128-gcm
    password: test
  - name: "🇺🇸 美国 AI 02"
    type: ss
    server: us2.example.com
    port: 443
    cipher: aes-128-gcm
    password: test
`}); err != nil {
		t.Fatal(err)
	}
	got := manualGroupNodes()
	if len(got) != 2 || !slices.Contains(got, "🇺🇸 美国 AI 02") {
		t.Fatalf("manual group did not refresh with source update: %v", got)
	}
}

func TestProfileLegacyGroupModeStillAccepted(t *testing.T) {
	env := newTestEnv(t, "")
	source, err := env.svc.ImportSource(FileSourceInput{FileName: "legacy.yaml", Content: `proxies:
  - name: "🇯🇵 日本 01"
    type: ss
    server: 127.0.0.1
    port: 443
    cipher: aes-128-gcm
    password: test
`})
	if err != nil {
		t.Fatal(err)
	}
	profile, err := env.svc.CreateProfile(ProfileInput{
		Name:      "legacy",
		SourceIDs: []string{source.ID},
		GroupMode: model.GroupRegionAuto,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(profile.GroupBy, []string{model.GroupByRegion}) {
		t.Fatalf("legacy group_by=%v", profile.GroupBy)
	}
	if profile.GroupType != model.GroupTypeURLTest || profile.GroupMode != model.GroupRegionAuto {
		t.Fatalf("legacy grouping=%#v", profile)
	}

	single, err := env.svc.CreateProfile(ProfileInput{
		Name:      "single",
		SourceIDs: []string{source.ID},
		GroupMode: model.GroupGlobal,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(single.GroupBy) != 0 || single.GroupBy == nil {
		t.Fatalf("global group_by=%v (want explicit empty)", single.GroupBy)
	}
}

func TestLoadMigratesLegacyGroupMode(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	state := model.State{
		Version: model.StateVersion,
		Sources: []model.Source{{
			ID: "src-legacy", Name: "legacy", Enabled: true,
			Kind: model.SourceKindFile, RefreshPolicy: model.RefreshManual,
		}},
		Profiles: []model.Profile{{
			ID: "prof-legacy", Name: "legacy", Enabled: true, SourceIDs: []string{"src-legacy"},
			GroupMode: model.GroupRegionAuto, OnlyAlive: true,
			ClientUpdateHours: 6, Sort: model.SortLatency,
		}},
		Health: map[string]model.Health{},
	}
	if err := st.SaveState(state); err != nil {
		t.Fatal(err)
	}

	cfg := config.Config{
		Addr: "127.0.0.1:0", DataDir: dir, UserAgent: "clashrev-test",
		FetchTimeout: time.Second, ProbeTimeout: 200 * time.Millisecond, ProbeConcurrency: 2,
		ProbeTTL: time.Minute, ProbeWait: time.Second, HealthInterval: time.Minute,
		SchedulerInterval: time.Minute, MaxBodyBytes: 1 << 20, Timezone: "Local",
		Location: time.Local, ShutdownTimeout: time.Second, OnDemandTimeout: time.Second,
	}
	svc, err := New(cfg, st, slog.New(slog.NewTextHandler(io.Discard, nil)), "test")
	if err != nil {
		t.Fatal(err)
	}
	profile, err := svc.FindProfile("prof-legacy")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(profile.GroupBy, []string{model.GroupByRegion}) ||
		profile.GroupType != model.GroupTypeURLTest ||
		profile.GroupMode != model.GroupRegionAuto {
		t.Fatalf("migrated profile=%#v", profile)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"group_by"`) || !strings.Contains(string(raw), `"group_type": "url-test"`) {
		t.Fatalf("migrated grouping was not persisted:\n%s", raw)
	}
}

func mustNewService(t *testing.T, cfg config.Config, dir string, logger *slog.Logger) *Service {
	t.Helper()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := New(cfg, st, logger, "test")
	if err != nil {
		t.Fatal(err)
	}
	return svc
}

func boolPtr(value bool) *bool { return &value }

func TestFailedRefreshKeepsLastKnownGood(t *testing.T) {
	env := newTestEnv(t, "")
	alive := env.liveProxy(t)
	var fail atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fail.Load() {
			http.Error(w, "provider down", http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "text/yaml")
		fmt.Fprintf(w, "proxies:\n  - name: \"🇭🇰 香港 01\"\n    type: socks5\n    server: 127.0.0.1\n    port: %d\n", alive)
	}))
	defer upstream.Close()
	env.svc = mustNewService(t, env.cfg, env.dir, env.logger)

	source, err := env.svc.CreateSource(SourceInput{Name: "flaky", URL: upstream.URL, RefreshPolicy: model.RefreshManual})
	if err != nil {
		t.Fatal(err)
	}
	env.waitSource(t, source.ID)
	profile, err := env.svc.CreateProfile(ProfileInput{Name: "p", SourceIDs: []string{source.ID}})
	if err != nil {
		t.Fatal(err)
	}
	first, err := env.svc.SubscriptionByToken(context.Background(), profile.Token)
	if err != nil || len(first.Result.Nodes) != 1 {
		t.Fatalf("first subscription: n=%d err=%v", len(first.Result.Nodes), err)
	}

	fail.Store(true)
	if _, err := env.svc.RefreshSource(context.Background(), source.ID, true); err == nil {
		t.Fatal("expected refresh error")
	}
	updated, err := env.svc.FindSource(source.ID)
	if err != nil {
		t.Fatal(err)
	}
	if updated.LastError == "" || updated.ProxyCount != 1 || updated.LastSuccessAt == nil {
		t.Fatalf("source after failure=%#v", updated)
	}
	second, err := env.svc.SubscriptionByToken(context.Background(), profile.Token)
	if err != nil {
		t.Fatal(err)
	}
	if len(second.Result.Nodes) != 1 {
		t.Fatalf("last known good was lost: %d nodes", len(second.Result.Nodes))
	}
}

func TestExpiredSourcePausesAutomaticRefresh(t *testing.T) {
	env := newTestEnv(t, "")
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Subscription-Userinfo", "upload=0; download=0; total=0; expire=1")
		w.Header().Set("Content-Type", "text/yaml")
		_, _ = io.WriteString(w, "proxies:\n  - name: \"🇭🇰 香港 01\"\n    type: ss\n    server: 1.1.1.1\n    port: 443\n")
	}))
	defer upstream.Close()
	env.svc = mustNewService(t, env.cfg, env.dir, env.logger)
	source, err := env.svc.CreateSource(SourceInput{Name: "expired", URL: upstream.URL, RefreshPolicy: model.RefreshInterval, IntervalMinutes: 60})
	if err != nil {
		t.Fatal(err)
	}
	updated := env.waitSource(t, source.ID)
	if updated.ExpiresAt == nil || !updated.Expired(time.Now()) {
		t.Fatalf("expiry not parsed: %#v", updated.ExpiresAt)
	}
	if updated.NextRefreshAt != nil {
		t.Fatalf("expired source should have no next refresh: %v", updated.NextRefreshAt)
	}
	if _, err := env.svc.RefreshSource(context.Background(), source.ID, false); !errors.Is(err, ErrInvalid) {
		t.Fatalf("automatic refresh of expired source error=%v", err)
	}
	if _, err := env.svc.RefreshSource(context.Background(), source.ID, true); err != nil {
		t.Fatalf("forced refresh error=%v", err)
	}
}

func TestSimulateProfile(t *testing.T) {
	env := newTestEnv(t, "")
	hk := env.liveProxy(t)
	jp := env.liveProxy(t)
	content := fmt.Sprintf(`
proxies:
  - name: "🇭🇰 香港 01"
    type: socks5
    server: 127.0.0.1
    port: %d
  - name: "🇯🇵 日本 01"
    type: socks5
    server: 127.0.0.1
    port: %d
`, hk, jp)
	source, err := env.svc.ImportSource(FileSourceInput{Name: "main", FileName: "sim.yaml", Content: content})
	if err != nil {
		t.Fatal(err)
	}
	profile, err := env.svc.CreateProfile(ProfileInput{
		Name:      "simulation",
		SourceIDs: []string{source.ID},
		GroupBy:   []string{model.GroupByRegion},
		Rules:     []string{"DOMAIN-SUFFIX,example.com,🇭🇰 香港"},
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	simulation, err := env.svc.SimulateProfile(ctx, profile.ID, model.RuleQuery{Input: "https://example.com/"})
	if err != nil {
		t.Fatal(err)
	}
	if simulation.Matched == nil || simulation.Matched.Type != "DOMAIN-SUFFIX" {
		t.Fatalf("matched=%#v", simulation.Matched)
	}
	if simulation.Result.Kind != "node" || simulation.Result.Name != "🇭🇰 香港 01" {
		t.Fatalf("result=%#v path=%#v", simulation.Result, simulation.Path)
	}
	if _, err := env.svc.SimulateProfile(ctx, profile.ID, model.RuleQuery{Input: ""}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty input error=%v", err)
	}
	if _, err := env.svc.SimulateProfile(ctx, "missing", model.RuleQuery{Input: "example.com"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing profile error=%v", err)
	}
}

func TestNodeHistoryTracksDisappearingNodes(t *testing.T) {
	env := newTestEnv(t, "")
	first := `proxies:
  - name: "🇭🇰 香港 01"
    type: socks5
    server: 127.0.0.1
    port: 443
  - name: "🇯🇵 日本 01"
    type: socks5
    server: 127.0.0.1
    port: 8443
`
	source, err := env.svc.ImportSource(FileSourceInput{Name: "main", FileName: "nodes.yaml", Content: first})
	if err != nil {
		t.Fatal(err)
	}
	history := func() map[string]model.NodeRecord {
		env.svc.mu.RLock()
		defer env.svc.mu.RUnlock()
		out := make(map[string]model.NodeRecord, len(env.svc.state.NodeHistory))
		for fingerprint, record := range env.svc.state.NodeHistory {
			out[fingerprint] = record
		}
		return out
	}
	records := history()
	if len(records) != 2 {
		t.Fatalf("history size=%d", len(records))
	}
	for _, record := range records {
		if record.DisappearedAt != nil || record.Country.Code == "" || record.SourceName != "main" {
			t.Fatalf("record=%#v", record)
		}
	}

	second := `proxies:
  - name: "🇭🇰 香港 01"
    type: socks5
    server: 127.0.0.1
    port: 443
`
	if _, err := env.svc.ReplaceSourceFile(source.ID, FileSourceInput{Content: second}); err != nil {
		t.Fatal(err)
	}
	records = history()
	if len(records) != 2 {
		t.Fatalf("history size after replace=%d", len(records))
	}
	disappeared := 0
	for _, record := range records {
		if record.DisappearedAt != nil {
			disappeared++
			if record.Name != "🇯🇵 日本 01" {
				t.Fatalf("disappeared record=%#v", record)
			}
		}
	}
	if disappeared != 1 {
		t.Fatalf("disappeared=%d records=%#v", disappeared, records)
	}

	if err := env.svc.DeleteSource(source.ID); err != nil {
		t.Fatal(err)
	}
	records = history()
	disappeared = 0
	for _, record := range records {
		if record.DisappearedAt != nil {
			disappeared++
		}
	}
	if disappeared != 2 {
		t.Fatalf("after delete disappeared=%d records=%#v", disappeared, records)
	}
}

func TestHealthHistoryIsRecorded(t *testing.T) {
	env := newTestEnv(t, "")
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
	port := listener.Addr().(*net.TCPAddr).Port
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	candidate := health.Candidate{Fingerprint: "test-node", Type: "socks5", Server: "127.0.0.1", Port: port}
	env.svc.probeAndStore(ctx, []health.Candidate{candidate}, false)
	env.svc.probeAndStore(ctx, []health.Candidate{candidate}, false)

	env.svc.mu.RLock()
	record := env.svc.state.Health["test-node"]
	env.svc.mu.RUnlock()
	if record.Checks != 2 || record.Successes != 2 || len(record.Samples) != 2 {
		t.Fatalf("health=%#v", record)
	}
	if record.SuccessRate() != 1 || record.P50LatencyMS() <= 0 {
		t.Fatalf("quality health=%#v", record)
	}
}

type fixedHealthProber struct {
	result model.Health
}

func (p fixedHealthProber) Check(_ context.Context, candidates []health.Candidate) map[string]model.Health {
	results := make(map[string]model.Health, len(candidates))
	for _, candidate := range candidates {
		results[candidate.Fingerprint] = p.result
	}
	return results
}

func (p fixedHealthProber) CheckEach(_ context.Context, candidates []health.Candidate, onResult func(health.Candidate, model.Health)) map[string]model.Health {
	results := make(map[string]model.Health, len(candidates))
	for _, candidate := range candidates {
		results[candidate.Fingerprint] = p.result
		if onResult != nil {
			onResult(candidate, p.result)
		}
	}
	return results
}

func TestHealthProbeStoresAttemptAndTLSMetrics(t *testing.T) {
	env := newTestEnv(t, "")
	now := time.Now()
	env.svc.checker = fixedHealthProber{result: model.Health{
		Alive:       true,
		CheckedAt:   &now,
		Method:      "mihomo",
		LatencyMS:   50,
		Attempts:    3,
		Failures:    1,
		TLSProbe:    true,
		TLSFailures: 1,
	}}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	candidate := health.Candidate{Fingerprint: "tls-node"}
	env.svc.probeAndStore(ctx, []health.Candidate{candidate}, false)
	env.svc.probeAndStore(ctx, []health.Candidate{candidate}, false)

	env.svc.mu.RLock()
	record := env.svc.state.Health["tls-node"]
	env.svc.mu.RUnlock()
	if record.Checks != 2 || record.Successes != 2 {
		t.Fatalf("round counters=%#v", record)
	}
	if record.ProbeAttempts != 6 || record.ProbeFailures != 2 ||
		record.TLSProbeAttempts != 6 || record.TLSHandshakeFailures != 2 {
		t.Fatalf("cumulative attempt counters=%#v", record)
	}
	if len(record.Samples) != 2 {
		t.Fatalf("samples=%d", len(record.Samples))
	}
	for _, sample := range record.Samples {
		if sample.Attempts != 3 || sample.Failures != 1 ||
			!sample.TLSProbe || sample.TLSFailures != 1 {
			t.Fatalf("sample=%#v", sample)
		}
	}
}

func TestReportIncludesLeaderboardAndCemetery(t *testing.T) {
	env := newTestEnv(t, "")
	content := `proxies:
  - name: "🇭🇰 香港 01"
    type: socks5
    server: 127.0.0.1
    port: 443
  - name: "🇯🇵 日本 01"
    type: socks5
    server: 127.0.0.1
    port: 8443
`
	source, err := env.svc.ImportSource(FileSourceInput{Name: "main", FileName: "report.yaml", Content: content})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.svc.CreateProfile(ProfileInput{Name: "daily", SourceIDs: []string{source.ID}}); err != nil {
		t.Fatal(err)
	}
	if _, err := env.svc.ReplaceSourceFile(source.ID, FileSourceInput{Content: `proxies:
  - name: "🇭🇰 香港 01"
    type: socks5
    server: 127.0.0.1
    port: 443
`}); err != nil {
		t.Fatal(err)
	}
	report := env.svc.Report()
	if len(report.Sources) != 1 || report.Sources[0].Rank != 1 {
		t.Fatalf("sources=%#v", report.Sources)
	}
	if report.Sources[0].Removed7d != 1 || report.Sources[0].Nodes != 1 {
		t.Fatalf("source report=%#v", report.Sources[0])
	}
	if report.Cemetery.Total != 1 || report.Cemetery.Recent7d != 1 || len(report.Cemetery.Records) != 1 {
		t.Fatalf("cemetery=%#v", report.Cemetery)
	}
	if report.Cemetery.Records[0].Name != "🇯🇵 日本 01" || report.Cemetery.Records[0].AliveDays < 0 {
		t.Fatalf("cemetery record=%#v", report.Cemetery.Records[0])
	}
	if report.Score < 0 || report.Score > 100 || report.Grade == "" {
		t.Fatalf("score=%d grade=%q", report.Score, report.Grade)
	}
	if len(report.Profiles) != 1 || report.Profiles[0].Name != "daily" {
		t.Fatalf("profiles=%#v", report.Profiles)
	}
}

func TestLuckyNodeIsStablePerDay(t *testing.T) {
	env := newTestEnv(t, "")
	hk := env.liveProxy(t)
	jp := env.liveProxy(t)
	content := fmt.Sprintf(`proxies:
  - name: "🇭🇰 香港 01"
    type: socks5
    server: 127.0.0.1
    port: %d
  - name: "🇯🇵 日本 01"
    type: socks5
    server: 127.0.0.1
    port: %d
`, hk, jp)
	source, err := env.svc.ImportSource(FileSourceInput{Name: "lucky", FileName: "lucky.yaml", Content: content})
	if err != nil {
		t.Fatal(err)
	}
	profile, err := env.svc.CreateProfile(ProfileInput{Name: "lucky", SourceIDs: []string{source.ID}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	first, err := env.svc.LuckyNodeForProfile(ctx, profile.ID)
	if err != nil {
		t.Fatal(err)
	}
	second, err := env.svc.LuckyNodeForProfile(ctx, profile.ID)
	if err != nil {
		t.Fatal(err)
	}
	if first.Node.Name != second.Node.Name || first.Date != second.Date {
		t.Fatalf("lucky node changed within a day: %#v / %#v", first, second)
	}
	if first.Candidates != 2 || first.LuckyPath != "/sub/"+profile.Token+"/lucky" {
		t.Fatalf("lucky metadata=%#v", first)
	}
	subscription, meta, err := env.svc.LuckySubscriptionByToken(ctx, profile.Token)
	if err != nil {
		t.Fatal(err)
	}
	if meta.Node.Name != first.Node.Name {
		t.Fatalf("subscription node=%q, want %q", meta.Node.Name, first.Node.Name)
	}
	if !strings.Contains(string(subscription.Body), first.Node.Name) {
		t.Fatalf("lucky YAML missing node %q:\n%s", first.Node.Name, subscription.Body)
	}
}

func TestProfileSmartOptionsPersist(t *testing.T) {
	env := newTestEnv(t, "")
	source, err := env.svc.ImportSource(FileSourceInput{Name: "smart", FileName: "smart.yaml", Content: `proxies:
  - name: "🇭🇰 香港 01"
    type: socks5
    server: 127.0.0.1
    port: 443
`})
	if err != nil {
		t.Fatal(err)
	}
	profile, err := env.svc.CreateProfile(ProfileInput{
		Name:      "smart",
		SourceIDs: []string{source.ID},
		GroupType: model.GroupTypeSmart,
		Sort:      model.SortSmart,
	})
	if err != nil {
		t.Fatal(err)
	}
	if profile.GroupType != model.GroupTypeSmart || profile.Sort != model.SortSmart {
		t.Fatalf("profile=%#v", profile)
	}
}

func TestCheckFilterStreamEmitsProgressAndPersists(t *testing.T) {
	env := newTestEnv(t, "")
	port := env.liveProxy(t)
	content := fmt.Sprintf(`proxies:
  - name: "🇭🇰 香港 01"
    type: socks5
    server: 127.0.0.1
    port: %d
  - name: "🇯🇵 日本 01"
    type: socks5
    server: 127.0.0.1
    port: %d
`, port, port)
	if _, err := env.svc.ImportSource(FileSourceInput{Name: "stream", FileName: "stream.yaml", Content: content}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var events []CheckStreamEvent
	count, err := env.svc.CheckFilterStream(ctx, NodeFilter{Country: "HK"}, func(event CheckStreamEvent) {
		events = append(events, event)
	})
	if err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("count=%d events=%#v", count, events)
	}
	if len(events) != 3 || events[0].Type != "start" || events[1].Type != "progress" || events[2].Type != "done" {
		t.Fatalf("events=%#v", events)
	}
	progress := events[1]
	if progress.Node == nil || progress.Node.Country.Code != "HK" || progress.Node.Status != "alive" {
		t.Fatalf("progress=%#v", progress)
	}
	if events[2].Alive != 1 || events[2].Completed != 1 {
		t.Fatalf("done=%#v", events[2])
	}
	env.svc.mu.RLock()
	record := env.svc.state.Health[progress.Node.Fingerprint]
	env.svc.mu.RUnlock()
	if !record.Alive || record.LatencyMS <= 0 {
		t.Fatalf("health=%#v", record)
	}
}

func TestWrapUpstreamKeepsProviderDetail(t *testing.T) {
	cause := &fetch.UpstreamError{Status: http.StatusForbidden, Body: "403 禁止访问"}
	err := wrapUpstream(cause)
	if !errors.Is(err, ErrUpstream) {
		t.Fatalf("wrapped error does not match ErrUpstream: %v", err)
	}
	if err.Error() != cause.Error() {
		t.Fatalf("message = %q, want %q", err.Error(), cause.Error())
	}
	var upstream *fetch.UpstreamError
	if !errors.As(err, &upstream) || upstream.Status != http.StatusForbidden {
		t.Fatalf("provider detail lost: %#v", upstream)
	}
	if !strings.Contains(err.Error(), "HTTP 403") || !strings.Contains(err.Error(), "禁止访问") {
		t.Fatalf("provider status/body missing from message: %q", err.Error())
	}
}

func TestRefreshSourceRejectsConcurrentFetch(t *testing.T) {
	env := newTestEnv(t, "")
	started := make(chan struct{})
	release := make(chan struct{})
	var once atomic.Bool
	env.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if once.CompareAndSwap(false, true) {
			close(started)
		}
		<-release
		w.Header().Set("Content-Type", "text/yaml")
		_, _ = io.WriteString(w, "proxies:\n  - name: n\n    type: ss\n    server: 1.1.1.1\n    port: 443\n")
	}))
	defer env.server.Close()

	source, err := env.svc.CreateSource(SourceInput{
		Name:          "slow",
		URL:           env.server.URL,
		RefreshPolicy: model.RefreshManual,
		Enabled:       boolPtr(true),
	})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("background refresh did not start")
	}

	if _, err := env.svc.RefreshSource(context.Background(), source.ID, true); !errors.Is(err, ErrConflict) {
		t.Fatalf("concurrent refresh error = %v, want ErrConflict", err)
	}
	refreshing := false
	for _, view := range env.svc.BootstrapData().Sources {
		if view.ID == source.ID {
			refreshing = view.Refreshing
		}
	}
	if !refreshing {
		t.Fatal("bootstrap did not expose the in-flight refresh")
	}

	close(release)
	deadline := time.Now().Add(3 * time.Second)
	for {
		view, err := env.svc.FindSource(source.ID)
		if err == nil && view.LastSuccessAt != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("background refresh did not finish")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, err := env.svc.RefreshSource(context.Background(), source.ID, true); err != nil {
		t.Fatalf("refresh after the first fetch finished: %v", err)
	}
}
