// Package core manages an external mihomo process. The kernel is deliberately
// not linked into ClashRev so a new release can be downloaded, verified and
// restarted without rebuilding the Go binary.
package core

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"

	"clashrev/internal/model"
)

// Options controls the external mihomo manager.
type Options struct {
	Enabled           bool
	DataDir           string
	BinaryPath        string
	DownloadBase      string
	AutoDownload      bool
	InternalPort      int
	Mode              string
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

	// Optional transparent gateway. The mihomo tproxy listener and DNS server
	// are enabled only when GatewayEnabled is true.
	GatewayEnabled    bool
	GatewayMode       string
	GatewayIP         string
	GatewayTProxyPort int
	GatewayDNSPort    int
	GatewayTUNDevice  string
	GatewayTUNStack   string
}

// Manager owns one external mihomo process and its controller API.
type Manager struct {
	opts Options
	log  *slog.Logger
	home string
	bin  string

	controller string
	secret     string
	configPath string

	applyMu   sync.Mutex
	upgradeMu sync.Mutex
	mu        sync.RWMutex
	status    model.CoreStatus
	cmd       *exec.Cmd
	done      chan struct{}
	stopping  bool
	closed    bool
	lastRaw   []byte
	lastName  model.Profile
	names     map[string]string
	mode      string
	modeMu    sync.RWMutex
	logs      logBuffer

	// appliedSig fingerprints the rendered config that the running process
	// actually loaded, and appliedGatewaySig fingerprints the gateway settings
	// baked into it. They let Apply reuse the running process (skip or hot
	// reload) instead of restarting mihomo on every subscription refresh.
	appliedSig        string
	appliedGatewaySig string
	quicPlan          *quicPlan
	quicGeneration    uint64
	quicBlocked       bool
	quicStatus        *QUICStatus // protected by mu

	gatewayMu         sync.RWMutex
	gatewayEnabled    bool
	gatewayMode       string
	gatewayIP         string
	gatewayTProxyPort int
	gatewayDNSPort    int
	gatewayTUNDevice  string
	gatewayTUNStack   string

	geoMu    sync.Mutex
	geoRunMu sync.Mutex
	geo      geoState

	versionMu   sync.Mutex
	versionInfo releaseCheck
}

type geoState struct {
	updating bool
	err      string
	checked  *time.Time
	remote   map[string]int64
}

// New prepares the manager. The mihomo binary is downloaded lazily on first
// Apply when no CLASHREV_MIHOMO_BIN is configured.
func New(opts Options, logger *slog.Logger) (*Manager, error) {
	if logger == nil {
		logger = slog.Default()
	}
	if opts.InternalPort < 1 || opts.InternalPort > 65535 {
		return nil, errors.New("内置 mihomo 端口无效")
	}
	if opts.DataDir == "" {
		return nil, errors.New("数据目录不能为空")
	}
	home := filepath.Join(opts.DataDir, "mihomo")
	binDir := filepath.Join(home, "bin")
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		return nil, fmt.Errorf("创建 mihomo 目录失败: %w", err)
	}
	bin := strings.TrimSpace(opts.BinaryPath)
	if bin == "" {
		bin = filepath.Join(binDir, "mihomo")
	}
	controllerPort, err := freePort()
	if err != nil {
		return nil, fmt.Errorf("分配 mihomo 控制器端口失败: %w", err)
	}
	mode := normalizeMode(opts.Mode)
	if mode == "" {
		mode = model.ProxyModeRule
	}
	m := &Manager{
		opts:       opts,
		log:        logger,
		home:       home,
		bin:        bin,
		configPath: filepath.Join(home, "config.yaml"),
		controller: fmt.Sprintf("127.0.0.1:%d", controllerPort),
		secret:     randomHex(24),
		names:      map[string]string{},
		mode:       mode,

		gatewayEnabled:    opts.GatewayEnabled,
		gatewayMode:       normalizeGatewayMode(opts.GatewayMode),
		gatewayIP:         strings.TrimSpace(opts.GatewayIP),
		gatewayTProxyPort: opts.GatewayTProxyPort,
		gatewayDNSPort:    opts.GatewayDNSPort,
		gatewayTUNDevice:  strings.TrimSpace(opts.GatewayTUNDevice),
		gatewayTUNStack:   normalizeTUNStack(opts.GatewayTUNStack),
		status: model.CoreStatus{
			Enabled:       opts.Enabled,
			State:         "disabled",
			InternalPort:  opts.InternalPort,
			GeoAutoUpdate: opts.GeoAutoUpdate,
		},
	}
	if !opts.Enabled {
		return m, nil
	}
	if version, err := binaryVersion(bin); err == nil {
		m.status.Version = version
	}
	m.status.State = "idle"
	return m, nil
}

// Status returns a snapshot for the UI/API.
func (m *Manager) Status() model.CoreStatus {
	m.mu.RLock()
	status := m.status
	m.mu.RUnlock()
	m.versionMu.Lock()
	if m.versionInfo.checked != nil {
		status.LatestVersion = m.versionInfo.latest
		status.UpdateAvailable = m.versionInfo.available
		status.VersionError = m.versionInfo.err
		status.ReleaseURL = m.versionInfo.url
		status.VersionCheckedAt = m.versionInfo.checked
	}
	m.versionMu.Unlock()
	m.geoMu.Lock()
	status.GeoAutoUpdate = m.opts.GeoAutoUpdate
	status.GeoUpdating = m.geo.updating
	if m.geo.err != "" {
		status.GeoError = m.geo.err
	}
	if m.geo.checked != nil {
		status.GeoCheckedAt = m.geo.checked
	}
	remote := make(map[string]int64, len(m.geo.remote))
	for key, size := range m.geo.remote {
		remote[key] = size
	}
	m.geoMu.Unlock()
	status.Geo = m.geoFiles(remote)
	return status
}

// Apply renders a profile into the external kernel. probeNames maps node
// fingerprints to proxy names in the generated config.
func (m *Manager) Apply(ctx context.Context, raw []byte, profile model.Profile, probeNames map[string]string) error {
	if !m.opts.Enabled {
		return errors.New("mihomo 内核未启用")
	}
	m.applyMu.Lock()
	defer m.applyMu.Unlock()

	needGeoIP, needGeoSite, needASN := needsGeo(raw)
	if needGeoIP || needGeoSite || needASN {
		if err := m.ensureGeo(ctx, needGeoSite, needASN); err != nil {
			m.setError(fmt.Errorf("geodata 不可用: %w", err))
			return err
		}
	}
	rendered, err := m.writeConfig(raw)
	if err != nil {
		m.setError(err)
		return err
	}
	configSig := configSignature(rendered)
	gatewaySig := m.gatewaySignature()
	m.mu.Lock()
	if configSig != m.appliedSig || !m.status.Running {
		m.quicGeneration++
		m.quicStatus = nil
	}
	m.lastRaw = append([]byte(nil), raw...)
	m.lastName = profile
	m.names = cloneNames(probeNames)
	m.status.State = "starting"
	m.status.Error = ""
	m.mu.Unlock()

	if m.isRunning() {
		switch applyAction(configSig, gatewaySig, m.appliedSig, m.appliedGatewaySig) {
		case applyActionSkip:
			// The rendered config is byte-for-byte identical (for example a
			// health check or a manual "rebuild" that changed nothing). Keep the
			// existing process and every live connection.
			m.setRunning(profile)
			return nil
		case applyActionReload:
			// Proxies and rules changed but the gateway listeners did not, so a
			// controller reload swaps them without tearing down listeners. This
			// avoids dropping every transparent connection on the 30 minute
			// subscription refresh.
			selectors := m.selectorSnapshot(ctx)
			if err := m.reloadConfig(ctx); err == nil {
				m.restoreSelectors(ctx, selectors)
				m.appliedSig = configSig
				m.appliedGatewaySig = gatewaySig
				m.setRunning(profile)
				m.log.Info("内核配置已热重载", "profile", profile.Name)
				return nil
			} else {
				m.log.Warn("内核热重载失败，回退为重启进程", "error", err)
			}
		}
		// A process restart is deterministic and keeps the public gateway
		// listener bound. It is required when the gateway listeners (TUN/DNS)
		// changed, because mihomo cannot rebind those safely in place.
		if err := m.stopLocked(); err != nil {
			m.log.Warn("停止旧 mihomo 进程失败", "error", err)
		}
	}
	if err := m.startLocked(ctx); err != nil {
		m.setError(err)
		return err
	}
	m.appliedSig = configSig
	m.appliedGatewaySig = gatewaySig
	m.setRunning(profile)
	return nil
}

// Clear stops the kernel, used when no enabled profile exists.
func (m *Manager) Clear(reason string) {
	m.applyMu.Lock()
	defer m.applyMu.Unlock()
	_ = m.stopLocked()
	m.mu.Lock()
	m.status.Running = false
	m.status.State = "no_profile"
	m.status.Error = reason
	m.status.ProfileID = ""
	m.status.ProfileName = ""
	m.mu.Unlock()
}

// Close stops the kernel permanently.
func (m *Manager) Close() {
	m.applyMu.Lock()
	defer m.applyMu.Unlock()
	m.mu.Lock()
	m.closed = true
	m.mu.Unlock()
	_ = m.stopLocked()
}

func (m *Manager) writeConfig(raw []byte) ([]byte, error) {
	var cfg map[string]any
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		return nil, fmt.Errorf("解析生成配置失败: %w", err)
	}
	if cfg == nil {
		return nil, errors.New("生成配置为空")
	}
	cfg["port"] = 0
	cfg["socks-port"] = 0
	cfg["redir-port"] = 0
	cfg["external-controller"] = m.controller
	cfg["secret"] = m.secret
	gatewayEnabled, gatewayMode, tproxyPort, dnsPort, tunDevice, tunStack := m.gatewaySettings()
	if gatewayEnabled {
		// Both TPROXY and TUN need a non-loopback bind address. Keep the
		// explicit proxy listener on loopback via a dedicated listener so port
		// 18786 is never exposed to the LAN.
		cfg["mixed-port"] = 0
		cfg["allow-lan"] = true
		cfg["bind-address"] = "0.0.0.0"
		cfg["listeners"] = []map[string]any{{
			"name":   "clashrev-internal",
			"type":   "mixed",
			"port":   m.opts.InternalPort,
			"listen": "127.0.0.1",
		}}
		cfg["dns"] = gatewayDNSConfig(dnsPort)
		if gatewayMode == "tun" {
			cfg["tproxy-port"] = 0
			cfg["redir-port"] = 0
			cfg["tun"] = map[string]any{
				"enable":                true,
				"stack":                 tunStack,
				"device":                tunDevice,
				"auto-route":            true,
				"auto-detect-interface": true,
			}
		} else {
			cfg["tproxy-port"] = tproxyPort
			cfg["tun"] = map[string]any{"enable": false}
		}
	} else {
		cfg["mixed-port"] = m.opts.InternalPort
		cfg["tproxy-port"] = 0
		cfg["redir-port"] = 0
		cfg["allow-lan"] = false
		cfg["bind-address"] = "127.0.0.1"
		cfg["tun"] = map[string]any{"enable": false}
		delete(cfg, "listeners")
		delete(cfg, "dns")
	}
	m.modeMu.RLock()
	mode := m.mode
	m.modeMu.RUnlock()
	if mode == "" {
		mode = model.ProxyModeRule
	}
	cfg["mode"] = mode
	if gatewayEnabled && mode == model.ProxyModeRule {
		m.configureQUIC(cfg)
	}
	if cfg["tunnels"] == nil {
		m.quicPlan = nil
	}
	cfg["log-level"] = "warning"
	cfg["ipv6"] = false
	cfg["geodata-mode"] = false
	cfg["geodata-loader"] = "memconservative"
	cfg["geosite-matcher"] = "succinct"
	cfg["geo-auto-update"] = false
	cfg["geo-update-interval"] = int(m.opts.GeoUpdateInterval / time.Hour)
	cfg["geox-url"] = map[string]any{
		"geoip":   m.opts.GeoIPURL,
		"geosite": m.opts.GeoSiteURL,
		"mmdb":    m.opts.GeoMMDBURL,
		"asn":     m.opts.GeoASNURL,
	}
	cfg["sniffer"] = snifferConfig()
	// Selector choices are written to mihomo's cache.db and restored on the
	// next start. A subscription refresh usually hot reloads the config instead
	// of restarting the process, but gateway changes, upgrades and GEO updates
	// still restart it, and without this option each restart would silently
	// reset the main selector back to the first member (🏠 本地网络),
	// discarding the user's choice.
	// Downstream routers may keep DNS answers across a gateway restart.
	cfg["profile"] = map[string]any{"store-selected": true, "store-fake-ip": gatewayEnabled}
	delete(cfg, "authentication")
	rendered, err := yaml.Marshal(cfg)
	if err != nil {
		return nil, err
	}
	if err := writeFileAtomic(m.configPath, rendered, 0o600); err != nil {
		return nil, err
	}
	return rendered, nil
}

func (m *Manager) startLocked(ctx context.Context) error {
	m.quicGeneration++
	m.mu.Lock()
	m.quicStatus = nil
	m.mu.Unlock()
	if err := m.ensureBinary(ctx); err != nil {
		return err
	}
	if err := m.validateConfig(ctx); err != nil {
		return err
	}
	cmd := exec.Command(m.bin, "-d", m.home, "-f", m.configPath)
	cmd.Stdout = &m.logs
	cmd.Stderr = &m.logs
	cmd.Env = os.Environ()
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("启动 mihomo 失败: %w", err)
	}
	done := make(chan struct{})
	m.mu.Lock()
	m.cmd = cmd
	m.done = done
	m.stopping = false
	m.status.State = "starting"
	m.status.Error = ""
	m.mu.Unlock()
	go func(c *exec.Cmd, d chan struct{}) {
		err := c.Wait()
		close(d)
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.cmd != c {
			return
		}
		m.cmd = nil
		m.status.Running = false
		if !m.stopping {
			if err != nil {
				m.status.State = "error"
				m.status.Error = fmt.Sprintf("mihomo 进程退出: %v", err)
			} else {
				m.status.State = "error"
				m.status.Error = "mihomo 进程已退出"
			}
		}
	}(cmd, done)
	if err := m.waitReady(ctx); err != nil {
		_ = m.stopLocked()
		return err
	}
	version, _ := m.apiVersion(ctx)
	m.mu.Lock()
	m.status.Version = version
	m.status.Running = true
	m.status.State = "running"
	m.status.Error = ""
	m.mu.Unlock()
	m.log.Info("mihomo 内核已启动", "pid", cmd.Process.Pid, "version", version)
	return nil
}

func (m *Manager) validateConfig(ctx context.Context) error {
	checkCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(checkCtx, m.bin, "-t", "-d", m.home, "-f", m.configPath)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("mihomo 配置校验失败: %s", clipLog(string(out), 400))
	}
	return nil
}

func clipLog(value string, max int) string {
	value = strings.TrimSpace(value)
	if len(value) <= max {
		return value
	}
	return value[len(value)-max:]
}

func (m *Manager) reload(ctx context.Context) error {
	body, _ := json.Marshal(map[string]string{"path": m.configPath})
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, "http://"+m.controller+"/configs?force=true", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+m.secret)
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusOK {
		return fmt.Errorf("mihomo 配置重载返回 HTTP %d", resp.StatusCode)
	}
	return nil
}

func (m *Manager) stopLocked() error {
	m.mu.Lock()
	cmd := m.cmd
	done := m.done
	if cmd == nil || done == nil {
		m.mu.Unlock()
		return nil
	}
	m.stopping = true
	m.mu.Unlock()

	_ = cmd.Process.Signal(os.Interrupt)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		_ = cmd.Process.Kill()
		<-done
	}
	m.mu.Lock()
	if m.cmd == cmd {
		m.cmd = nil
	}
	m.status.Running = false
	m.status.State = "idle"
	m.stopping = false
	m.mu.Unlock()
	return nil
}

func (m *Manager) waitReady(ctx context.Context) error {
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if _, err := m.apiVersion(ctx); err == nil {
			return nil
		}
		m.mu.RLock()
		cmd := m.cmd
		m.mu.RUnlock()
		if cmd == nil {
			return errors.New("mihomo 未就绪即退出，请检查日志")
		}
		time.Sleep(150 * time.Millisecond)
	}
	return errors.New("mihomo 控制器未在 10 秒内就绪")
}

func (m *Manager) apiVersion(ctx context.Context) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+m.controller+"/version", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+m.secret)
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var payload struct {
		Version string `json:"version"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return "", err
	}
	return normalizeVersion(payload.Version), nil
}

func (m *Manager) isRunning() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.status.Running
}

func (m *Manager) setRunning(profile model.Profile) {
	now := time.Now()
	m.mu.Lock()
	m.status.Running = true
	m.status.State = "running"
	m.status.Error = ""
	m.status.ProfileID = profile.ID
	m.status.ProfileName = profile.Name
	m.status.AppliedAt = &now
	m.mu.Unlock()
}

func (m *Manager) setError(err error) {
	m.mu.Lock()
	m.status.Running = false
	m.status.State = "error"
	m.status.Error = err.Error()
	m.mu.Unlock()
	m.log.Error("mihomo 内核错误", "error", err)
}

// SetError records a non-fatal build/validation error.
func (m *Manager) SetError(err error) { m.setError(err) }

// SetMode changes the Clash routing mode (rule/global/direct). The caller is
// responsible for reapplying the config to the running kernel.
func (m *Manager) SetMode(mode string) error {
	mode = normalizeMode(mode)
	if mode == "" {
		return errors.New("代理模式必须是 rule、global 或 direct")
	}
	m.modeMu.Lock()
	m.mode = mode
	m.modeMu.Unlock()
	return nil
}

func normalizeMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "rule", "global", "direct":
		return strings.ToLower(strings.TrimSpace(mode))
	default:
		return ""
	}
}

func (m *Manager) ProbeName(fingerprint string) string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.names[fingerprint]
}

func (m *Manager) BinaryPath() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.bin
}

func (m *Manager) Logs() string { return m.logs.String() }

func cloneNames(input map[string]string) map[string]string {
	out := make(map[string]string, len(input))
	for key, value := range input {
		out[key] = value
	}
	return out
}

func freePort() (int, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer listener.Close()
	return listener.Addr().(*net.TCPAddr).Port, nil
}

func randomHex(size int) string {
	buf := make([]byte, size)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(buf)
}

func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

type logBuffer struct {
	mu  sync.Mutex
	buf []byte
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf = append(b.buf, p...)
	if len(b.buf) > 64<<10 {
		b.buf = append([]byte(nil), b.buf[len(b.buf)-(64<<10):]...)
	}
	return len(p), nil
}

func (b *logBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.buf)
}
