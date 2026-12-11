// Package core embeds the mihomo proxy core. It is used in two places:
// as a real protocol prober for node health, and as an optional local mixed
// proxy on 127.0.0.1:18787 backed by the active output profile.
package core

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/metacubex/mihomo/component/geodata"
	C "github.com/metacubex/mihomo/constant"
	"github.com/metacubex/mihomo/hub"
	"github.com/metacubex/mihomo/hub/executor"
	"github.com/metacubex/mihomo/hub/route"
	mihomolog "github.com/metacubex/mihomo/log"
	"gopkg.in/yaml.v3"

	"clashrev/internal/model"
)

// Options controls the embedded core.
type Options struct {
	Enabled           bool
	MixedPort         int
	BindAddress       string
	AllowLAN          bool
	Auth              string
	Profile           string
	TestURL           string
	Concurrency       int
	TestTimeout       time.Duration
	GeoAutoUpdate     bool
	GeoUpdateInterval time.Duration
	GeoIPURL          string
	GeoSiteURL        string
	GeoMMDBURL        string
	GeoASNURL         string
	VersionCheck      bool
}

// Engine owns the process-wide mihomo hub. Mihomo keeps global state, so only
// one Engine should be active per process.
type Engine struct {
	opts Options
	log  *slog.Logger
	home string

	applyMu sync.Mutex
	mu      sync.RWMutex
	status  model.CoreStatus
	closed  bool
	hash    string

	controller string
	secret     string

	geoMu    sync.Mutex
	geoRunMu sync.Mutex
	geo      struct {
		updating bool
		err      string
		checked  *time.Time
		remote   map[string]int64
	}

	versionMu   sync.Mutex
	versionInfo versionCheck
}

// New prepares the embedded core. It does not start the proxy until Apply is
// called with a rendered profile.
func New(opts Options, dataDir string, logger *slog.Logger) (*Engine, error) {
	if logger == nil {
		logger = slog.Default()
	}
	e := &Engine{
		opts: opts,
		log:  logger,
		home: filepath.Join(dataDir, "mihomo"),
		status: model.CoreStatus{
			Enabled:     opts.Enabled,
			State:       "disabled",
			MixedPort:   opts.MixedPort,
			BindAddress: opts.BindAddress,
			AllowLAN:    opts.AllowLAN,
			Version:     moduleVersion(),
		},
	}
	if !opts.Enabled {
		return e, nil
	}
	if err := os.MkdirAll(e.home, 0o700); err != nil {
		return nil, fmt.Errorf("创建 mihomo 数据目录失败: %w", err)
	}
	// Mihomo resolves GeoSite/GeoIP/cache files relative to this directory.
	// Set it before any config parsing or geodata helper.
	C.SetHomeDir(e.home)
	mihomolog.SetLevel(mihomolog.WARNING)

	port, err := freePort()
	if err != nil {
		return nil, fmt.Errorf("分配 mihomo 控制器端口失败: %w", err)
	}
	e.controller = fmt.Sprintf("127.0.0.1:%d", port)
	e.secret = randomHex(24)
	e.status.State = "idle"
	e.status.LocalProxy = localProxyAddress(opts.BindAddress, opts.MixedPort)
	e.applyGeoOptions()
	return e, nil
}

// Status returns a copy of the current public core state.
func (e *Engine) Status() model.CoreStatus {
	e.mu.RLock()
	status := e.status
	e.mu.RUnlock()
	e.versionMu.Lock()
	if e.versionInfo.checked != nil {
		status.LatestVersion = e.versionInfo.latest
		status.UpdateAvailable = e.versionInfo.available
		status.VersionError = e.versionInfo.err
		status.ReleaseURL = e.versionInfo.url
		status.VersionCheckedAt = e.versionInfo.checked
	}
	e.versionMu.Unlock()
	e.geoMu.Lock()
	status.GeoUpdating = e.geo.updating
	if e.geo.err != "" {
		status.GeoError = e.geo.err
	}
	if e.geo.checked != nil {
		status.GeoCheckedAt = e.geo.checked
	}
	e.geoMu.Unlock()
	status.GeoAutoUpdate = e.opts.GeoAutoUpdate
	status.AuthRequired = e.opts.Auth != ""
	if e.opts.AllowLAN && bindAllowsLAN(e.opts.BindAddress) {
		status.LANAddresses = lanProxyAddresses(e.opts.MixedPort)
	}
	status.Geo = e.geoFiles()
	return status
}

// Apply renders a profile into the running core. It injects the local proxy
// settings and never writes the generated config to disk.
func (e *Engine) Apply(ctx context.Context, profileYAML []byte, profile model.Profile) error {
	if !e.opts.Enabled {
		return errors.New("mihomo 内核未启用")
	}
	e.applyMu.Lock()
	defer e.applyMu.Unlock()

	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return errors.New("mihomo 内核已关闭")
	}
	e.status.State = "starting"
	e.status.Error = ""
	e.mu.Unlock()

	cfg, err := decodeConfig(profileYAML)
	if err != nil {
		e.fail(fmt.Errorf("解析生成配置失败: %w", err))
		return err
	}
	e.inject(cfg)

	needGeoIP, needGeoSite, needASN := needsGeo(cfg)
	if needGeoIP || needGeoSite || needASN {
		if err := e.ensureGeo(ctx, needGeoSite, needASN); err != nil {
			e.fail(fmt.Errorf("geodata 不可用，可先在控制台更新 GEO 数据: %w", err))
			return err
		}
	}

	raw, err := yaml.Marshal(cfg)
	if err != nil {
		e.fail(fmt.Errorf("序列化内核配置失败: %w", err))
		return err
	}
	hash := fmt.Sprintf("%x", sha256.Sum256(raw))
	e.mu.RLock()
	same := e.hash == hash && e.status.Running
	e.mu.RUnlock()
	if same {
		e.mu.Lock()
		e.status.State = "running"
		e.status.Error = ""
		e.status.ProfileID = profile.ID
		e.status.ProfileName = profile.Name
		e.mu.Unlock()
		return nil
	}

	if err := hub.Parse(raw, hub.WithExternalController(e.controller), hub.WithSecret(e.secret)); err != nil {
		e.fail(fmt.Errorf("mihomo 加载配置失败: %w", err))
		return err
	}
	if err := e.waitReady(ctx); err != nil {
		e.fail(err)
		return err
	}

	now := time.Now()
	e.mu.Lock()
	e.hash = hash
	e.status.Running = true
	e.status.State = "running"
	e.status.Error = ""
	e.status.ProfileID = profile.ID
	e.status.ProfileName = profile.Name
	e.status.AppliedAt = &now
	e.mu.Unlock()
	e.log.Info("mihomo 内核已加载", "profile", profile.Name, "proxy", e.status.LocalProxy)
	return nil
}

// Clear marks the core idle and closes listeners, used when no enabled profile
// exists anymore.
func (e *Engine) Clear(reason string) {
	e.applyMu.Lock()
	defer e.applyMu.Unlock()
	e.stopLocked(false)
	e.mu.Lock()
	e.hash = ""
	e.status.Running = false
	e.status.State = "no_profile"
	e.status.Error = reason
	e.status.ProfileID = ""
	e.status.ProfileName = ""
	e.mu.Unlock()
}

// Close releases listeners and the controller server. The engine cannot be
// reused after Close.
func (e *Engine) Close() {
	e.applyMu.Lock()
	defer e.applyMu.Unlock()
	e.stopLocked(true)
}

func (e *Engine) stopLocked(permanent bool) {
	e.mu.Lock()
	if permanent {
		if e.closed {
			e.mu.Unlock()
			return
		}
		e.closed = true
	}
	running := e.status.Running
	e.status.Running = false
	e.mu.Unlock()
	if !running {
		return
	}
	executor.Shutdown()
	// An empty address closes the existing controller listener on the next
	// start pass without opening a new one.
	route.ReCreateServer(&route.Config{})
}

// SetError records a non-fatal configuration problem (for example an empty
// profile or an invalid profile filter) without stopping the last good config.
func (e *Engine) SetError(err error) {
	e.mu.Lock()
	e.status.State = "error"
	e.status.Error = err.Error()
	e.mu.Unlock()
}

func (e *Engine) fail(err error) {
	e.mu.Lock()
	e.status.Running = false
	e.status.State = "error"
	e.status.Error = err.Error()
	e.mu.Unlock()
	e.log.Error("mihomo 内核错误", "error", err)
}

func (e *Engine) waitReady(ctx context.Context) error {
	deadline := time.Now().Add(6 * time.Second)
	client := &http.Client{Timeout: time.Second}
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+e.controller+"/version", nil)
		req.Header.Set("Authorization", "Bearer "+e.secret)
		resp, err := client.Do(req)
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				if err := probeTCP(e.localHost(), e.opts.MixedPort); err != nil {
					return fmt.Errorf("mihomo 混合端口 %d 未监听: %w", e.opts.MixedPort, err)
				}
				return nil
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	return errors.New("mihomo 控制器未在 6 秒内就绪")
}

func (e *Engine) localHost() string {
	host := strings.TrimSpace(e.opts.BindAddress)
	if host == "" || host == "0.0.0.0" || host == "::" {
		return "127.0.0.1"
	}
	return host
}

func (e *Engine) inject(cfg map[string]any) {
	cfg["mixed-port"] = e.opts.MixedPort
	cfg["port"] = 0
	cfg["socks-port"] = 0
	cfg["redir-port"] = 0
	cfg["tproxy-port"] = 0
	cfg["allow-lan"] = e.opts.AllowLAN
	cfg["bind-address"] = e.opts.BindAddress
	cfg["mode"] = "rule"
	cfg["log-level"] = "warning"
	cfg["ipv6"] = false
	cfg["geodata-mode"] = false
	cfg["geodata-loader"] = "memconservative"
	cfg["geosite-matcher"] = "succinct"
	cfg["geo-auto-update"] = e.opts.GeoAutoUpdate
	cfg["geo-update-interval"] = int(e.opts.GeoUpdateInterval / time.Hour)
	cfg["geox-url"] = map[string]any{
		"geoip":   e.opts.GeoIPURL,
		"geosite": e.opts.GeoSiteURL,
		"mmdb":    e.opts.GeoMMDBURL,
		"asn":     e.opts.GeoASNURL,
	}
	cfg["tun"] = map[string]any{"enable": false}
	cfg["sniffer"] = map[string]any{"enable": false}
	cfg["profile"] = map[string]any{"store-selected": false, "store-fake-ip": false}
	if auth := splitAuth(e.opts.Auth); len(auth) > 0 {
		cfg["authentication"] = auth
	}
	promoteAutoGroup(cfg)
}

// promoteAutoGroup makes the local proxy useful out of the box. Output
// profiles deliberately default the main selector to the local-network DIRECT
// group so importing them into a client does not silently proxy all traffic.
// The embedded kernel is already an explicit opt-in proxy, so its main
// selector starts on the automatic group instead.
func promoteAutoGroup(cfg map[string]any) {
	groups, _ := cfg["proxy-groups"].([]any)
	for _, item := range groups {
		group, _ := item.(map[string]any)
		name, _ := group["name"].(string)
		if name != "🚀 节点选择" {
			continue
		}
		proxies, _ := group["proxies"].([]any)
		for i, proxy := range proxies {
			if proxy == "♻️ 自动选择" {
				copy(proxies[1:i+1], proxies[0:i])
				proxies[0] = "♻️ 自动选择"
				group["proxies"] = proxies
				return
			}
		}
	}
}

func decodeConfig(raw []byte) (map[string]any, error) {
	var cfg map[string]any
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		return nil, err
	}
	if cfg == nil {
		return nil, errors.New("配置为空")
	}
	return cfg, nil
}

func needsGeo(cfg map[string]any) (geoIP, geoSite, asn bool) {
	rules, _ := cfg["rules"].([]any)
	for _, item := range rules {
		rule, _ := item.(string)
		upper := strings.ToUpper(strings.TrimSpace(rule))
		if strings.HasPrefix(upper, "GEOIP,") {
			geoIP = true
		}
		if strings.HasPrefix(upper, "IP-ASN,") {
			asn = true
		}
		if strings.HasPrefix(upper, "GEOSITE,") {
			geoSite = true
		}
	}
	return geoIP, geoSite, asn
}

func (e *Engine) applyGeoOptions() {
	geodata.SetGeodataMode(false)
	geodata.SetLoader("memconservative")
	geodata.SetSiteMatcher("succinct")
	if e.opts.GeoIPURL != "" {
		geodata.SetGeoIpUrl(e.opts.GeoIPURL)
	}
	if e.opts.GeoSiteURL != "" {
		geodata.SetGeoSiteUrl(e.opts.GeoSiteURL)
	}
	if e.opts.GeoMMDBURL != "" {
		geodata.SetMmdbUrl(e.opts.GeoMMDBURL)
	}
	if e.opts.GeoASNURL != "" {
		geodata.SetASNUrl(e.opts.GeoASNURL)
	}
}

func freePort() (int, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer listener.Close()
	return listener.Addr().(*net.TCPAddr).Port, nil
}

func probeTCP(host string, port int) error {
	conn, err := net.DialTimeout("tcp", net.JoinHostPort(host, fmt.Sprint(port)), 800*time.Millisecond)
	if err != nil {
		return err
	}
	return conn.Close()
}

func bindAllowsLAN(bind string) bool {
	host := strings.TrimSpace(bind)
	if host == "" || host == "0.0.0.0" || host == "::" {
		return true
	}
	if ip := net.ParseIP(host); ip != nil {
		return !ip.IsLoopback()
	}
	return !strings.EqualFold(host, "localhost")
}

func lanProxyAddresses(port int) []string {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil
	}
	seen := make(map[string]struct{})
	out := make([]string, 0, 2)
	for _, addr := range addrs {
		ipNet, ok := addr.(*net.IPNet)
		if !ok || ipNet.IP.IsLoopback() || ipNet.IP.IsLinkLocalUnicast() {
			continue
		}
		ip := ipNet.IP.To4()
		if ip == nil {
			continue
		}
		value := net.JoinHostPort(ip.String(), strconv.Itoa(port))
		if _, exists := seen[value]; exists {
			continue
		}
		seen[value] = struct{}{}
		out = append(out, value)
	}
	sort.Strings(out)
	return out
}

func localProxyAddress(bind string, port int) string {
	host := strings.TrimSpace(bind)
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
		host = "[" + host + "]"
	}
	return fmt.Sprintf("%s:%d", host, port)
}

func randomHex(bytes int) string {
	buf := make([]byte, bytes)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(buf)
}

func splitAuth(raw string) []string {
	var out []string
	for _, line := range strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == '\n' || r == ';' }) {
		line = strings.TrimSpace(line)
		if line != "" {
			out = append(out, line)
		}
	}
	return out
}
