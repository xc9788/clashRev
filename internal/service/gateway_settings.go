package service

import (
	"context"
	"fmt"
	"net"
	"strings"

	"clashrev/internal/model"
	"clashrev/internal/netgate"
)

// GatewaySettingsView is the configured gateway plus its live status.
type GatewaySettingsView struct {
	model.GatewaySettings
	Status netgate.Status `json:"status"`
}

// GatewaySettingsInput is the partial update payload used by the console.
type GatewaySettingsInput struct {
	Enabled    *bool   `json:"enabled"`
	IP         *string `json:"ip"`
	Interface  *string `json:"interface"`
	TProxyPort *int    `json:"tproxy_port"`
	DNSPort    *int    `json:"dns_port"`
	Firewall   *string `json:"firewall"`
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
			IP:         s.cfg.GatewayIP,
			Interface:  s.cfg.GatewayInterface,
			TProxyPort: s.cfg.GatewayTProxyPort,
			DNSPort:    s.cfg.GatewayDNSPort,
			Firewall:   s.cfg.GatewayFirewall,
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
	if gw != *s.state.Gateway {
		s.state.Gateway = &gw
		changed = true
	}
	s.cfg.GatewayEnabled = gw.Enabled
	s.cfg.GatewayIP = gw.IP
	s.cfg.GatewayInterface = gw.Interface
	s.cfg.GatewayTProxyPort = gw.TProxyPort
	s.cfg.GatewayDNSPort = gw.DNSPort
	s.cfg.GatewayFirewall = gw.Firewall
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
		IP:         s.cfg.GatewayIP,
		Interface:  s.cfg.GatewayInterface,
		TProxyPort: s.cfg.GatewayTProxyPort,
		DNSPort:    s.cfg.GatewayDNSPort,
		Firewall:   s.cfg.GatewayFirewall,
	}
	if s.state.Gateway != nil {
		gw = *s.state.Gateway
	}
	s.mu.RUnlock()
	return GatewaySettingsView{GatewaySettings: gw, Status: s.GatewayStatus()}
}

// UpdateGatewaySettings validates and persists operator changes, then
// reconfigures mihomo and the host forwarding rules.
func (s *Service) UpdateGatewaySettings(ctx context.Context, input GatewaySettingsInput) (GatewaySettingsView, error) {
	current := s.GatewaySettings().GatewaySettings
	next := current
	if input.Enabled != nil {
		next.Enabled = *input.Enabled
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
	next.Firewall = normalizeGatewayFirewall(next.Firewall)
	if err := s.validateGatewaySettings(next); err != nil {
		return s.GatewaySettings(), err
	}
	if next.Enabled && s.core == nil {
		return s.GatewaySettings(), fmt.Errorf("透明网关需要启用 mihomo 内核")
	}

	s.gatewayCfgMu.Lock()
	defer s.gatewayCfgMu.Unlock()

	s.mu.Lock()
	old := current
	if s.state.Gateway != nil {
		old = *s.state.Gateway
	}
	s.state.Gateway = &next
	s.cfg.GatewayEnabled = next.Enabled
	s.cfg.GatewayIP = next.IP
	s.cfg.GatewayInterface = next.Interface
	s.cfg.GatewayTProxyPort = next.TProxyPort
	s.cfg.GatewayDNSPort = next.DNSPort
	s.cfg.GatewayFirewall = next.Firewall
	s.persistLocked()
	s.mu.Unlock()

	coreChanged := old.Enabled != next.Enabled || old.TProxyPort != next.TProxyPort || old.DNSPort != next.DNSPort
	if s.core != nil && coreChanged {
		if err := s.core.SetGateway(ctx, next.Enabled, next.IP, next.TProxyPort, next.DNSPort); err != nil {
			// Roll the persisted values back so a failed kernel reload does not
			// leave the console claiming a configuration that never applied.
			s.mu.Lock()
			s.state.Gateway = &old
			s.cfg.GatewayEnabled = old.Enabled
			s.cfg.GatewayIP = old.IP
			s.cfg.GatewayInterface = old.Interface
			s.cfg.GatewayTProxyPort = old.TProxyPort
			s.cfg.GatewayDNSPort = old.DNSPort
			s.cfg.GatewayFirewall = old.Firewall
			s.persistLocked()
			s.mu.Unlock()
			_ = s.core.SetGateway(ctx, old.Enabled, old.IP, old.TProxyPort, old.DNSPort)
			return s.GatewaySettings(), err
		}
	}
	if next.Enabled && (s.core == nil || !s.core.Status().Running) {
		if s.netgate != nil {
			s.netgate.Configure(netgate.Options{Enabled: true, IP: next.IP, Interface: next.Interface, TProxyPort: next.TProxyPort, DNSPort: next.DNSPort, Firewall: next.Firewall})
			s.netgate.Stop()
			s.netgate.SetError("本地代理内核未运行，请先创建并启用输出订阅")
		}
		return s.GatewaySettings(), fmt.Errorf("本地代理内核未运行，请先创建并启用输出订阅")
	}
	if s.netgate != nil {
		opts := netgate.Options{
			Enabled:    next.Enabled,
			IP:         next.IP,
			Interface:  next.Interface,
			TProxyPort: next.TProxyPort,
			DNSPort:    next.DNSPort,
			Firewall:   next.Firewall,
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
	return nil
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
