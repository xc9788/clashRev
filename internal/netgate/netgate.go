// Package netgate turns a Linux host into a small transparent-proxy gateway.
//
// It only manages the pieces that are missing from the application layer:
// IPv4 forwarding, an nftables TPROXY/NAT table and the policy route that
// delivers marked packets to the local mihomo tproxy listener. It never
// installs a restrictive firewall: every nftables chain uses policy accept and
// the default configuration leaves the host untouched.
package netgate

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Firewall modes. "off" keeps the host untouched; "nftables" installs the
// TPROXY/NAT rules required by gateway mode.
const (
	FirewallOff      = "off"
	FirewallNFTables = "nftables"
)

// Options configures the gateway.
type Options struct {
	Enabled    bool
	Mode       string
	IP         string
	Interface  string
	TProxyPort int
	DNSPort    int
	Firewall   string
	TUNDevice  string
	// IPv6Block drops forwarded IPv6 so clients fall back to the IPv4
	// transparent proxy instead of bypassing it with AAAA-capable sites.
	IPv6Block bool
	// BlockQUIC rejects forwarded QUIC so browsers fall back to TCP instead of
	// waiting on a proxy path that cannot carry HTTP/3 reliably.
	BlockQUIC bool
	Logger    *slog.Logger
}

// Status is the gateway state exposed to the control panel.
type Status struct {
	Enabled    bool   `json:"enabled"`
	Running    bool   `json:"running"`
	Mode       string `json:"mode,omitempty"`
	IP         string `json:"ip,omitempty"`
	Interface  string `json:"interface,omitempty"`
	CIDR       string `json:"cidr,omitempty"`
	TProxyPort int    `json:"tproxy_port,omitempty"`
	DNSPort    int    `json:"dns_port,omitempty"`
	Firewall   string `json:"firewall,omitempty"`
	TUNDevice  string `json:"tun_device,omitempty"`
	IPv6Block  bool   `json:"ipv6_block,omitempty"`
	BlockQUIC  bool   `json:"quic_block,omitempty"`
	// IPv6 lists the global/ULA addresses found on the entry interface. A
	// non-empty list means the LAN has IPv6 available and some clients will
	// bypass the IPv4-only gateway unless IPv6 is blocked there.
	IPv6      []string  `json:"ipv6,omitempty"`
	Error     string    `json:"error,omitempty"`
	UpdatedAt time.Time `json:"updated_at,omitempty"`
}

// Manager owns the host-side gateway state. It is safe for concurrent use.
type Manager struct {
	opts Options
	log  *slog.Logger

	mu          sync.Mutex
	status      Status
	applied     bool
	prevForward string
}

// New builds a gateway manager. It does not touch the host until Start.
func New(opts Options, logger *slog.Logger) *Manager {
	if logger == nil {
		logger = slog.Default()
	}
	opts = normalizeOptions(opts)
	return &Manager{
		opts: opts,
		log:  logger,
		status: Status{
			Enabled:    opts.Enabled,
			Mode:       opts.Mode,
			TProxyPort: opts.TProxyPort,
			DNSPort:    opts.DNSPort,
			Firewall:   opts.Firewall,
			TUNDevice:  opts.TUNDevice,
			UpdatedAt:  time.Now(),
		},
	}
}

func normalizeOptions(opts Options) Options {
	opts.IP = strings.TrimSpace(opts.IP)
	opts.Interface = strings.TrimSpace(opts.Interface)
	opts.Mode = normalizeMode(opts.Mode)
	opts.TUNDevice = strings.TrimSpace(opts.TUNDevice)
	if opts.TUNDevice == "" {
		opts.TUNDevice = "clashrev0"
	}
	opts.Firewall = normalizeFirewall(opts.Firewall)
	if opts.TProxyPort < 1 || opts.TProxyPort > 65535 {
		opts.TProxyPort = 18785
	}
	if opts.DNSPort < 1 || opts.DNSPort > 65535 {
		opts.DNSPort = 1053
	}
	return opts
}

// Configure updates the desired options without installing or removing rules.
// It is used when the kernel is not running yet: the console should still show
// the enabled state, while Apply/Start waits for a working kernel.
func (m *Manager) Configure(opts Options) {
	opts = normalizeOptions(opts)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.opts = opts
	m.status.Enabled = opts.Enabled
	m.status.Mode = opts.Mode
	m.status.TProxyPort = opts.TProxyPort
	m.status.DNSPort = opts.DNSPort
	m.status.Firewall = opts.Firewall
	m.status.TUNDevice = opts.TUNDevice
	m.status.IPv6Block = opts.IPv6Block
	m.status.BlockQUIC = opts.BlockQUIC
	m.status.UpdatedAt = time.Now()
}

// SetError records a configuration-level error (for example, "kernel not
// running") without changing the desired options.
func (m *Manager) SetError(message string) {
	m.mu.Lock()
	m.status.Error = strings.TrimSpace(message)
	m.status.UpdatedAt = time.Now()
	m.mu.Unlock()
}

// Update applies new options. It is used by the console when the operator
// changes the gateway toggle, address, ports or firewall mode at runtime.
func (m *Manager) Update(ctx context.Context, opts Options) error {
	opts = normalizeOptions(opts)
	m.Stop()
	m.mu.Lock()
	m.opts = opts
	m.status = Status{
		Enabled:    opts.Enabled,
		Mode:       opts.Mode,
		TProxyPort: opts.TProxyPort,
		DNSPort:    opts.DNSPort,
		Firewall:   opts.Firewall,
		TUNDevice:  opts.TUNDevice,
		IPv6Block:  opts.IPv6Block,
		BlockQUIC:  opts.BlockQUIC,
		UpdatedAt:  time.Now(),
	}
	m.applied = false
	m.mu.Unlock()
	if !opts.Enabled {
		m.cleanupIfPossible()
		return nil
	}
	return m.Start(ctx)
}

func normalizeMode(value string) string {
	if strings.EqualFold(strings.TrimSpace(value), "tun") {
		return "tun"
	}
	return "tproxy"
}

func normalizeFirewall(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", FirewallNFTables, "auto":
		return FirewallNFTables
	case FirewallOff, "none", "disabled":
		return FirewallOff
	default:
		return FirewallNFTables
	}
}

// Status returns a copy of the current state.
func (m *Manager) Status() Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.status
}

// Start resolves the gateway address and installs the forwarding rules. It is
// idempotent: calling it again keeps the existing rules.
func (m *Manager) Start(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.opts.Enabled {
		// Remove rules left by a previous run so disabling gateway mode cannot
		// silently blackhole LAN traffic.
		m.cleanupIfPossible()
		m.status = Status{Enabled: false, Firewall: m.opts.Firewall}
		return nil
	}
	if m.applied {
		return nil
	}
	m.status = Status{
		Enabled:    true,
		Mode:       m.opts.Mode,
		TProxyPort: m.opts.TProxyPort,
		DNSPort:    m.opts.DNSPort,
		Firewall:   m.opts.Firewall,
		TUNDevice:  m.opts.TUNDevice,
		IPv6Block:  m.opts.IPv6Block,
		BlockQUIC:  m.opts.BlockQUIC,
		UpdatedAt:  time.Now(),
	}
	if err := m.startLocked(ctx); err != nil {
		m.status.Running = false
		m.status.Error = err.Error()
		m.status.UpdatedAt = time.Now()
		return err
	}
	m.applied = true
	m.status.Running = m.opts.Firewall != FirewallOff
	m.status.Error = ""
	if m.opts.Firewall == FirewallOff {
		m.status.Error = "防火墙规则未启用（CLASHREV_GATEWAY_FIREWALL=off），请自行配置 DNS/转发"
	}
	m.status.UpdatedAt = time.Now()
	if m.status.Running {
		m.log.Info("透明网关已启用",
			"ip", m.status.IP,
			"interface", m.status.Interface,
			"cidr", m.status.CIDR,
			"tproxy_port", m.status.TProxyPort,
			"dns_port", m.status.DNSPort,
			"firewall", m.status.Firewall)
	} else {
		m.log.Warn("透明网关未安装规则", "error", m.status.Error, "firewall", m.status.Firewall)
	}
	return nil
}

func (m *Manager) startLocked(ctx context.Context) error {
	ip, iface, cidr, err := Resolve(m.opts.IP, m.opts.Interface)
	if err != nil {
		return err
	}
	m.status.IP = ip
	m.status.Interface = iface
	m.status.CIDR = cidr
	m.status.IPv6 = interfaceIPv6(iface)

	if m.opts.Firewall == FirewallOff {
		// The user explicitly asked to manage the firewall themselves. We still
		// expose the resolved address so the console can show what to point a
		// router at, but transparent traffic will not be intercepted.
		m.status.Error = "防火墙规则未启用（CLASHREV_GATEWAY_FIREWALL=off），请自行配置 TPROXY"
		return nil
	}
	if runtime.GOOS != "linux" {
		return errors.New("透明网关模式仅支持 Linux")
	}
	if m.opts.Mode == "tun" {
		if _, err := os.Stat("/dev/net/tun"); err != nil {
			return fmt.Errorf("TUN 模式需要 /dev/net/tun（Docker 请加 devices: /dev/net/tun）：%w", err)
		}
	}
	if err := ensureNetAdmin(); err != nil {
		return err
	}
	nft, err := commandPath("nft")
	if err != nil {
		return errors.New("未找到 nft 命令，请安装 nftables")
	}
	ipCmd, err := commandPath("ip")
	if err != nil {
		return errors.New("未找到 ip 命令，请安装 iproute2")
	}

	forward, err := ensureForwarding()
	if err != nil {
		return err
	}
	m.prevForward = forward

	if m.opts.Mode == "tun" {
		// TUN handles TCP/UDP/QUIC itself via auto-route. We only keep DNS
		// redirection and the source NAT for the host's own upstream dials;
		// forwarded client traffic keeps its real source address. No TPROXY
		// mark/policy route is needed.
		_, _ = run(ctx, ipCmd, "-4", "rule", "del", "pref", "1000")
		_, _ = run(ctx, ipCmd, "-4", "route", "flush", "table", "100")
		_, _ = run(ctx, nft, "delete", "table", "ip", "clashrev")
		_, _ = run(ctx, nft, "delete", "table", "ip6", "clashrev")
		if m.opts.Firewall != FirewallOff {
			if _, err := runInput(ctx, nft, RenderNFT(RuleConfig{
				Mode:       "tun",
				Interface:  iface,
				IP:         ip,
				TProxyPort: m.opts.TProxyPort,
				DNSPort:    m.opts.DNSPort,
				TUNDevice:  m.opts.TUNDevice,
				BlockQUIC:  m.opts.BlockQUIC,
			}), "-f", "-"); err != nil {
				m.restoreForwarding()
				return fmt.Errorf("安装 TUN 模式 nftables 规则失败: %w", err)
			}
			m.installIPv6Guard(ctx, nft, iface)
		}
		return nil
	}

	// Recreate our own tables only. Other firewall tables are never touched.
	_, _ = run(ctx, nft, "delete", "table", "ip", "clashrev")
	_, _ = run(ctx, nft, "delete", "table", "ip6", "clashrev")
	if _, err := runInput(ctx, nft, RenderNFT(RuleConfig{
		Interface:  iface,
		IP:         ip,
		CIDR:       cidr,
		TProxyPort: m.opts.TProxyPort,
		DNSPort:    m.opts.DNSPort,
		BlockQUIC:  m.opts.BlockQUIC,
	}), "-f", "-"); err != nil {
		m.restoreForwarding()
		return fmt.Errorf("安装 nftables 规则失败: %w", err)
	}
	m.installIPv6Guard(ctx, nft, iface)
	if err := applyPolicyRouting(ctx, ipCmd); err != nil {
		m.cleanupLocked(context.Background(), nft, ipCmd)
		return fmt.Errorf("配置策略路由失败: %w", err)
	}
	m.log.Debug("网关规则已安装", "nft", nft, "ip", ipCmd)
	return nil
}

// installIPv6Guard is best-effort. An unsupported ip6 family must not roll back
// the IPv4 redirect rules, so a failure downgrades status.IPv6Block to false
// (the console keeps warning that IPv6 still bypasses the gateway) and is only
// logged.
func (m *Manager) installIPv6Guard(ctx context.Context, nft, iface string) {
	if !m.opts.IPv6Block {
		return
	}
	if _, err := runInput(ctx, nft, RenderIPv6Guard(RuleConfig{Interface: iface, BlockIPv6: true}), "-f", "-"); err != nil {
		m.status.IPv6Block = false
		m.log.Warn("IPv6 阻断规则安装失败，已保留 IPv4 转发规则", "interface", iface, "error", err)
	}
}

// Stop removes the rules installed by Start and restores ip_forward.
func (m *Manager) Stop() {
	m.mu.Lock()
	defer m.mu.Unlock()
	// Always try to remove our own table/rule, even when the current config has
	// gateway mode disabled: a previous run may have left them behind.
	m.stopLocked()
}

func (m *Manager) stopLocked() {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	nft, nftErr := commandPath("nft")
	ipCmd, ipErr := commandPath("ip")
	if nftErr == nil && ipErr == nil {
		m.cleanupLocked(ctx, nft, ipCmd)
	} else {
		if nftErr == nil {
			_, _ = run(ctx, nft, "delete", "table", "ip", "clashrev")
			_, _ = run(ctx, nft, "delete", "table", "ip6", "clashrev")
		}
		if ipErr == nil {
			_, _ = run(ctx, ipCmd, "-4", "rule", "del", "pref", "1000")
			_, _ = run(ctx, ipCmd, "-4", "route", "flush", "table", "100")
		}
		m.restoreForwarding()
	}
	m.applied = false
	m.status.Running = false
	m.status.UpdatedAt = time.Now()
	m.log.Info("透明网关已停止")
}

func (m *Manager) cleanupLocked(ctx context.Context, nft, ipCmd string) {
	_, _ = run(ctx, nft, "delete", "table", "ip", "clashrev")
	_, _ = run(ctx, nft, "delete", "table", "ip6", "clashrev")
	_, _ = run(ctx, ipCmd, "-4", "rule", "del", "pref", "1000")
	_, _ = run(ctx, ipCmd, "-4", "route", "flush", "table", "100")
	m.restoreForwarding()
}

// Resolve picks the IPv4 address and interface used as the LAN gateway.
// preferredIP is validated against the host's interfaces. preferredInterface
// narrows the search; otherwise the interface that owns the default route is
// used. This makes a DHCP-assigned address work without a static config as long
// as the lease does not change.
func Resolve(preferredIP, preferredInterface string) (string, string, string, error) {
	preferredIP = strings.TrimSpace(preferredIP)
	preferredInterface = strings.TrimSpace(preferredInterface)
	ifaces, err := net.Interfaces()
	if err != nil {
		return "", "", "", fmt.Errorf("读取网卡失败: %w", err)
	}
	type candidate struct {
		iface string
		ip    net.IP
		net   *net.IPNet
	}
	var candidates []candidate
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			ipNet, ok := addr.(*net.IPNet)
			if !ok {
				continue
			}
			ip4 := ipNet.IP.To4()
			if ip4 == nil || ip4.IsLoopback() {
				continue
			}
			candidates = append(candidates, candidate{iface: iface.Name, ip: ip4, net: ipNet})
		}
	}
	if len(candidates) == 0 {
		return "", "", "", errors.New("没有找到可用的 IPv4 网卡地址")
	}
	routeIP := defaultRouteIP()
	routeIface := ""
	if routeIP != nil {
		for _, item := range candidates {
			if item.ip.Equal(routeIP) {
				routeIface = item.iface
				break
			}
		}
	}
	pick := func(list []candidate) (candidate, bool) {
		best := candidate{}
		bestScore := -1 << 30
		for _, item := range list {
			score := 0
			if item.ip.IsPrivate() {
				score += 100
			}
			if routeIface != "" && item.iface == routeIface {
				score += 20
			}
			if isVirtualInterface(item.iface) {
				score -= 200
			}
			if score > bestScore {
				best = item
				bestScore = score
			}
		}
		return best, bestScore != -1<<30
	}
	var filtered []candidate
	if preferredInterface != "" {
		for _, item := range candidates {
			if item.iface == preferredInterface {
				filtered = append(filtered, item)
			}
		}
		if len(filtered) == 0 {
			return "", "", "", fmt.Errorf("网卡 %s 没有可用 IPv4 地址", preferredInterface)
		}
	} else if preferredIP != "" {
		for _, item := range candidates {
			if item.ip.Equal(net.ParseIP(preferredIP)) {
				filtered = append(filtered, item)
			}
		}
		if len(filtered) == 0 {
			return "", "", "", fmt.Errorf("IP %s 不属于本机任何网卡", preferredIP)
		}
	} else {
		// Score all interfaces instead of trusting the default route: a VPN
		// TUN can own the default route while the LAN lives on a physical NIC.
		filtered = candidates
	}
	chosen, ok := pick(filtered)
	if !ok {
		return "", "", "", errors.New("没有找到可用的 IPv4 网卡地址")
	}
	if preferredIP != "" {
		want := net.ParseIP(preferredIP)
		found := false
		for _, item := range filtered {
			if item.ip.Equal(want) {
				chosen = item
				found = true
				break
			}
		}
		if !found {
			return "", "", "", fmt.Errorf("IP %s 不属于网卡 %s", preferredIP, chosen.iface)
		}
	}
	ip := chosen.ip
	cidr := (&net.IPNet{IP: ip.Mask(chosen.net.Mask), Mask: chosen.net.Mask}).String()
	return ip.String(), chosen.iface, cidr, nil
}

func isVirtualInterface(name string) bool {
	lower := strings.ToLower(name)
	for _, prefix := range []string{"docker", "veth", "virbr", "tun", "tap", "wg", "tailscale", "zt", "cni", "flannel", "kube", "podman", "lxc", "meta", "mihomo", "clash", "utun"} {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	return false
}

func defaultRouteIP() net.IP {
	conn, err := net.Dial("udp4", "1.1.1.1:80")
	if err != nil {
		return nil
	}
	defer conn.Close()
	if addr, ok := conn.LocalAddr().(*net.UDPAddr); ok {
		return addr.IP.To4()
	}
	return nil
}

func (m *Manager) cleanupIfPossible() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if nft, err := commandPath("nft"); err == nil {
		_, _ = run(ctx, nft, "delete", "table", "ip", "clashrev")
	}
	if ipCmd, err := commandPath("ip"); err == nil {
		_, _ = run(ctx, ipCmd, "-4", "rule", "del", "pref", "1000")
		_, _ = run(ctx, ipCmd, "-4", "route", "flush", "table", "100")
	}
}

// commandPath finds a command even when the caller's PATH omits /usr/sbin or
// /sbin (common for non-login shells and service managers).
func commandPath(name string) (string, error) {
	if path, err := exec.LookPath(name); err == nil {
		return path, nil
	}
	for _, dir := range []string{"/usr/sbin", "/sbin", "/usr/bin", "/bin", "/usr/local/sbin", "/usr/local/bin"} {
		path := filepath.Join(dir, name)
		info, err := os.Stat(path)
		if err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return path, nil
		}
	}
	return "", exec.ErrNotFound
}

func ensureNetAdmin() error {
	if os.Geteuid() == 0 {
		return nil
	}
	data, err := os.ReadFile("/proc/self/status")
	if err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			if !strings.HasPrefix(line, "CapEff:") {
				continue
			}
			fields := strings.Fields(line)
			if len(fields) < 2 {
				break
			}
			value, err := strconv.ParseUint(fields[1], 16, 64)
			if err == nil && value&(1<<12) != 0 {
				return nil
			}
			break
		}
	}
	return errors.New("透明网关需要 root 或 CAP_NET_ADMIN（Docker 需 host network 与 NET_ADMIN）")
}

func ensureForwarding() (string, error) {
	const path = "/proc/sys/net/ipv4/ip_forward"
	previous, _ := os.ReadFile(path)
	prev := strings.TrimSpace(string(previous))
	if prev == "1" {
		return prev, nil
	}
	if err := os.WriteFile(path, []byte("1\n"), 0o644); err == nil {
		return prev, nil
	}
	if sysctl, err := commandPath("sysctl"); err == nil {
		if _, err := run(context.Background(), sysctl, "-w", "net.ipv4.ip_forward=1"); err != nil {
			return prev, fmt.Errorf("开启 IPv4 转发失败: %w", err)
		}
	} else {
		return prev, fmt.Errorf("开启 IPv4 转发失败: %w", err)
	}
	return prev, nil
}

func (m *Manager) restoreForwarding() {
	if m.prevForward == "" || m.prevForward == "1" {
		return
	}
	if err := os.WriteFile("/proc/sys/net/ipv4/ip_forward", []byte(m.prevForward+"\n"), 0o644); err != nil {
		if sysctl, lookupErr := commandPath("sysctl"); lookupErr == nil {
			_, _ = run(context.Background(), sysctl, "-w", "net.ipv4.ip_forward="+m.prevForward)
		}
	}
	m.prevForward = ""
}

func applyPolicyRouting(ctx context.Context, ipCmd string) error {
	// Remove stale copies first so a previous crash does not accumulate rules.
	_, _ = run(ctx, ipCmd, "-4", "rule", "del", "pref", "1000")
	_, _ = run(ctx, ipCmd, "-4", "route", "flush", "table", "100")
	if _, err := run(ctx, ipCmd, "-4", "rule", "add", "pref", "1000", "fwmark", "0x1/0x1", "table", "100"); err != nil {
		return err
	}
	if _, err := run(ctx, ipCmd, "-4", "route", "add", "local", "0.0.0.0/0", "dev", "lo", "table", "100"); err != nil {
		_, _ = run(ctx, ipCmd, "-4", "rule", "del", "pref", "1000")
		return err
	}
	return nil
}

func run(ctx context.Context, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	out, err := cmd.CombinedOutput()
	text := strings.TrimSpace(string(out))
	if err != nil {
		if text == "" {
			return "", fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
		}
		return text, fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, text)
	}
	return text, nil
}

func runInput(ctx context.Context, name, input string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdin = strings.NewReader(input)
	out, err := cmd.CombinedOutput()
	text := strings.TrimSpace(string(out))
	if err != nil {
		if text == "" {
			return "", fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
		}
		return text, fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, text)
	}
	return text, nil
}

// interfaceIPv6 returns the global/ULA IPv6 addresses assigned to the entry
// interface. Link-local addresses are ignored because every Linux NIC has one
// and they do not mean the LAN can reach the IPv6 internet.
func interfaceIPv6(name string) []string {
	iface, err := net.InterfaceByName(name)
	if err != nil {
		return nil
	}
	addrs, err := iface.Addrs()
	if err != nil {
		return nil
	}
	var out []string
	for _, addr := range addrs {
		ipNet, ok := addr.(*net.IPNet)
		if !ok {
			continue
		}
		ip := ipNet.IP
		if ip.To4() != nil || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsMulticast() {
			continue
		}
		out = append(out, ip.String())
	}
	sort.Strings(out)
	return out
}
