package service

import (
	"context"
	"fmt"
	"net"
	"strings"

	"clashrev/internal/core"
	"clashrev/internal/model"
	"clashrev/internal/netgate"
)

// GatewaySettingsView is the configured gateway plus its live status.
type GatewaySettingsView struct {
	model.GatewaySettings
	Status netgate.Status   `json:"status"`
	QUIC   *core.QUICStatus `json:"quic,omitempty"`
}

// GatewaySettingsInput is the partial update payload used by the console.
type GatewaySettingsInput struct {
	Enabled    *bool   `json:"enabled"`
	Mode       *string `json:"mode"`
	IP         *string `json:"ip"`
	Interface  *string `json:"interface"`
	TProxyPort *int    `json:"tproxy_port"`
	DNSPort    *int    `json:"dns_port"`
	Firewall   *string `json:"firewall"`
	TUNDevice  *string `json:"tun_device"`
	TUNStack   *string `json:"tun_stack"`
	IPv6Block  *bool   `json:"ipv6_block"`
	BlockQUIC  *bool   `json:"quic_block"`
}

// ensureGatewaySettings initializes the persisted gateway settings from
// CLASHREV_GATEWAY_* defaults on first boot and fills fields added by later
// releases. Persisted values win over environment defaults after that.
func (s *Service) ensureGatewaySettings() {
	s.mu.Lock()
	defer s.mu.Unlock()
	changed := false
	if s.state.Gateway == nil {
		s.state.Gateway = &model.GatewaySettings{
			Enabled:    s.cfg.GatewayEnabled,
			Mode:       s.cfg.GatewayMode,
			IP:         s.cfg.GatewayIP,
			Interface:  s.cfg.GatewayInterface,
			TProxyPort: s.cfg.GatewayTProxyPort,
			DNSPort:    s.cfg.GatewayDNSPort,
			Firewall:   s.cfg.GatewayFirewall,
			TUNDevice:  s.cfg.GatewayTUNDevice,
			TUNStack:   s.cfg.GatewayTUNStack,
			IPv6Block:  s.cfg.GatewayIPv6Block,
			BlockQUIC:  model.BoolPtr(s.cfg.GatewayBlockQUIC),
		}
		changed = true
	}
	gw := *s.state.Gateway
	if gw.TProxyPort == 0 {
		gw.TProxyPort = s.cfg.GatewayTProxyPort
	}
	if gw.DNSPort == 0 {
		gw.DNSPort = s.cfg.GatewayDNSPort
	}
	if strings.TrimSpace(gw.Firewall) == "" {
		gw.Firewall = s.cfg.GatewayFirewall
	}
	gw.Firewall = normalizeGatewayFirewall(gw.Firewall)
	if strings.TrimSpace(gw.Mode) == "" {
		gw.Mode = s.cfg.GatewayMode
	}
	gw.Mode = normalizeGatewayMode(gw.Mode)
	if strings.TrimSpace(gw.TUNDevice) == "" {
		gw.TUNDevice = s.cfg.GatewayTUNDevice
	}
	if strings.TrimSpace(gw.TUNStack) == "" {
		gw.TUNStack = s.cfg.GatewayTUNStack
	}
	gw.TUNStack = normalizeGatewayTUNStack(gw.TUNStack)
	// States persisted before QUIC blocking existed carry a nil pointer. Fill
	// it from the environment/derived default so existing deployments pick up
	// the safe behaviour without an extra migration step.
	if gw.BlockQUIC == nil {
		gw.BlockQUIC = model.BoolPtr(s.cfg.GatewayBlockQUIC)
	}
	if gw != *s.state.Gateway {
		s.state.Gateway = &gw
		changed = true
	}
	s.cfg.GatewayEnabled = gw.Enabled
	s.cfg.GatewayMode = gw.Mode
	s.cfg.GatewayIP = gw.IP
	s.cfg.GatewayInterface = gw.Interface
	s.cfg.GatewayTProxyPort = gw.TProxyPort
	s.cfg.GatewayDNSPort = gw.DNSPort
	s.cfg.GatewayFirewall = gw.Firewall
	s.cfg.GatewayTUNDevice = gw.TUNDevice
	s.cfg.GatewayTUNStack = gw.TUNStack
	s.cfg.GatewayIPv6Block = gw.IPv6Block
	s.cfg.GatewayBlockQUIC = gw.BlockQUICEnabled()
	if changed {
		s.persistLocked()
	}
}

// GatewaySettings returns the persisted settings and the current gateway
// status. It is safe to call before the gateway has been applied.
func (s *Service) GatewaySettings() GatewaySettingsView {
	s.mu.RLock()
	gw := model.GatewaySettings{
		Enabled:    s.cfg.GatewayEnabled,
		Mode:       s.cfg.GatewayMode,
		IP:         s.cfg.GatewayIP,
		Interface:  s.cfg.GatewayInterface,
		TProxyPort: s.cfg.GatewayTProxyPort,
		DNSPort:    s.cfg.GatewayDNSPort,
		Firewall:   s.cfg.GatewayFirewall,
		TUNDevice:  s.cfg.GatewayTUNDevice,
		TUNStack:   s.cfg.GatewayTUNStack,
		IPv6Block:  s.cfg.GatewayIPv6Block,
		BlockQUIC:  model.BoolPtr(s.cfg.GatewayBlockQUIC),
	}
	if s.state.Gateway != nil {
		gw = *s.state.Gateway
	}
	s.mu.RUnlock()
	view := GatewaySettingsView{GatewaySettings: gw, Status: s.GatewayStatus()}
	if s.core != nil && view.Status.Running && !gw.BlockQUICEnabled() {
		view.QUIC = s.core.QUICStatus()
	}
	return view
}

// UpdateGatewaySettings validates and persists operator changes, then
// reconfigures mihomo and the host forwarding rules.
func (s *Service) UpdateGatewaySettings(ctx context.Context, input GatewaySettingsInput) (GatewaySettingsView, error) {
	s.gatewayCfgMu.Lock()
	defer s.gatewayCfgMu.Unlock()
	old := s.GatewaySettings().GatewaySettings
	next := old
	if input.Enabled != nil {
		next.Enabled = *input.Enabled
	}
	if input.Mode != nil {
		next.Mode = strings.TrimSpace(*input.Mode)
	}
	if input.IP != nil {
		next.IP = strings.TrimSpace(*input.IP)
	}
	if input.Interface != nil {
		next.Interface = strings.TrimSpace(*input.Interface)
	}
	if input.TProxyPort != nil {
		next.TProxyPort = *input.TProxyPort
	}
	if input.DNSPort != nil {
		next.DNSPort = *input.DNSPort
	}
	if input.Firewall != nil {
		next.Firewall = strings.TrimSpace(*input.Firewall)
	}
	if input.TUNDevice != nil {
		next.TUNDevice = strings.TrimSpace(*input.TUNDevice)
	}
	if input.TUNStack != nil {
		next.TUNStack = strings.TrimSpace(*input.TUNStack)
	}
	if input.IPv6Block != nil {
		next.IPv6Block = *input.IPv6Block
	}
	if input.BlockQUIC != nil {
		next.BlockQUIC = model.BoolPtr(*input.BlockQUIC)
	}
	next.Mode = normalizeGatewayMode(next.Mode)
	next.Firewall = normalizeGatewayFirewall(next.Firewall)
	next.TUNStack = normalizeGatewayTUNStack(next.TUNStack)
	if err := s.validateGatewaySettings(next); err != nil {
		return s.GatewaySettings(), err
	}
	if next.Enabled && s.core == nil {
		return s.GatewaySettings(), fmt.Errorf("透明网关需要启用 mihomo 内核")
	}

	if s.core != nil && old.BlockQUICEnabled() != next.BlockQUICEnabled() {
		if err := s.core.SetQUICBlocked(ctx, next.BlockQUICEnabled()); err != nil {
			return s.GatewaySettings(), fmt.Errorf("恢复默认站点选路失败: %w", err)
		}
	}
	s.mu.Lock()
	s.state.Gateway = &next
	s.cfg.GatewayEnabled = next.Enabled
	s.cfg.GatewayMode = next.Mode
	s.cfg.GatewayIP = next.IP
	s.cfg.GatewayInterface = next.Interface
	s.cfg.GatewayTProxyPort = next.TProxyPort
	s.cfg.GatewayDNSPort = next.DNSPort
	s.cfg.GatewayFirewall = next.Firewall
	s.cfg.GatewayTUNDevice = next.TUNDevice
	s.cfg.GatewayTUNStack = next.TUNStack
	s.cfg.GatewayIPv6Block = next.IPv6Block
	s.cfg.GatewayBlockQUIC = next.BlockQUICEnabled()
	s.persistLocked()
	s.mu.Unlock()

	coreChanged := old.Enabled != next.Enabled || old.Mode != next.Mode || old.TProxyPort != next.TProxyPort || old.DNSPort != next.DNSPort || old.TUNDevice != next.TUNDevice || old.TUNStack != next.TUNStack
	if s.core != nil && coreChanged {
		if err := s.core.SetGateway(ctx, next.Enabled, next.Mode, next.IP, next.TProxyPort, next.DNSPort, next.TUNDevice, next.TUNStack); err != nil {
			// Roll the persisted values back so a failed kernel reload does not
			// leave the console claiming a configuration that never applied.
			s.mu.Lock()
			s.state.Gateway = &old
			s.cfg.GatewayEnabled = old.Enabled
			s.cfg.GatewayMode = old.Mode
			s.cfg.GatewayIP = old.IP
			s.cfg.GatewayInterface = old.Interface
			s.cfg.GatewayTProxyPort = old.TProxyPort
			s.cfg.GatewayDNSPort = old.DNSPort
			s.cfg.GatewayFirewall = old.Firewall
			s.cfg.GatewayTUNDevice = old.TUNDevice
			s.cfg.GatewayTUNStack = old.TUNStack
			s.cfg.GatewayIPv6Block = old.IPv6Block
			s.cfg.GatewayBlockQUIC = old.BlockQUICEnabled()
			s.persistLocked()
			s.mu.Unlock()
			_ = s.core.SetQUICBlocked(ctx, old.BlockQUICEnabled())
			_ = s.core.SetGateway(ctx, old.Enabled, old.Mode, old.IP, old.TProxyPort, old.DNSPort, old.TUNDevice, old.TUNStack)
			return s.GatewaySettings(), err
		}
	}
	if next.Enabled && (s.core == nil || !s.core.Status().Running) {
		if s.netgate != nil {
			s.netgate.Configure(netgate.Options{Enabled: true, Mode: next.Mode, IP: next.IP, Interface: next.Interface, TProxyPort: next.TProxyPort, DNSPort: next.DNSPort, Firewall: next.Firewall, TUNDevice: next.TUNDevice, IPv6Block: next.IPv6Block, BlockQUIC: next.BlockQUICEnabled()})
			s.netgate.Stop()
			s.netgate.SetError("本地代理内核未运行，请先创建并启用输出订阅")
		}
		return s.GatewaySettings(), fmt.Errorf("本地代理内核未运行，请先创建并启用输出订阅")
	}
	if s.netgate != nil {
		opts := netgate.Options{
			Enabled:    next.Enabled,
			Mode:       next.Mode,
			IP:         next.IP,
			Interface:  next.Interface,
			TProxyPort: next.TProxyPort,
			DNSPort:    next.DNSPort,
			Firewall:   next.Firewall,
			TUNDevice:  next.TUNDevice,
			IPv6Block:  next.IPv6Block,
			BlockQUIC:  next.BlockQUICEnabled(),
		}
		if err := s.netgate.Update(ctx, opts); err != nil {
			// Keep the saved settings: the operator can fix privileges and press
			// "apply" without retyping the form.
			return s.GatewaySettings(), err
		}
	}
	return s.GatewaySettings(), nil
}

func (s *Service) validateGatewaySettings(gw model.GatewaySettings) error {
	if gw.IP != "" {
		ip := net.ParseIP(gw.IP)
		if ip == nil || ip.To4() == nil {
			return fmt.Errorf("网关 IP 必须是 IPv4 地址")
		}
	}
	if gw.Interface != "" {
		if _, err := net.InterfaceByName(gw.Interface); err != nil {
			return fmt.Errorf("网卡 %s 不存在", gw.Interface)
		}
	}
	if gw.TProxyPort < 1 || gw.TProxyPort > 65535 {
		return fmt.Errorf("TPROXY 端口必须在 1-65535 之间")
	}
	if gw.DNSPort < 1 || gw.DNSPort > 65535 {
		return fmt.Errorf("DNS 端口必须在 1-65535 之间")
	}
	if gw.TProxyPort == gw.DNSPort {
		return fmt.Errorf("TPROXY 端口不能与 DNS 端口相同")
	}
	if gw.TProxyPort == s.cfg.CoreInternalPort || gw.TProxyPort == s.cfg.CoreMixedPort {
		return fmt.Errorf("TPROXY 端口与本地代理端口冲突")
	}
	if gw.DNSPort == s.cfg.CoreInternalPort || gw.DNSPort == s.cfg.CoreMixedPort {
		return fmt.Errorf("DNS 端口与本地代理端口冲突")
	}
	switch gw.Firewall {
	case netgate.FirewallNFTables, netgate.FirewallOff:
	default:
		return fmt.Errorf("防火墙模式必须是 nftables 或 off")
	}
	switch gw.Mode {
	case "tproxy", "tun":
	default:
		return fmt.Errorf("网关模式必须是 tproxy 或 tun")
	}
	if gw.Mode == "tun" {
		if strings.TrimSpace(gw.TUNDevice) == "" {
			return fmt.Errorf("TUN 模式必须填写 TUN 设备名")
		}
		switch gw.TUNStack {
		case "mixed", "gvisor", "system":
		default:
			return fmt.Errorf("TUN 栈必须是 mixed、gvisor 或 system")
		}
	}
	return nil
}

func normalizeGatewayMode(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "tun":
		return "tun"
	default:
		return "tproxy"
	}
}

func normalizeGatewayTUNStack(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "gvisor", "system":
		return strings.ToLower(strings.TrimSpace(value))
	default:
		return "mixed"
	}
}

func normalizeGatewayFirewall(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", "auto", netgate.FirewallNFTables:
		return netgate.FirewallNFTables
	case netgate.FirewallOff, "none", "disabled":
		return netgate.FirewallOff
	default:
		return netgate.FirewallNFTables
	}
}
