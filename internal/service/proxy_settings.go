package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"clashrev/internal/gateway"
	"clashrev/internal/model"
)

// ProxySettingsView is the runtime-editable public proxy configuration.
type ProxySettingsView struct {
	ProfileID   string            `json:"profile_id"`
	ProfileName string            `json:"profile_name,omitempty"`
	Mode        string            `json:"mode"`
	Port        int               `json:"port"`
	MinPort     int               `json:"min_port"`
	MaxPort     int               `json:"max_port"`
	Rules       []model.ProxyRule `json:"rules"`
}

// ProxySettingsInput is the partial update payload. Nil fields are unchanged.
type ProxySettingsInput struct {
	ProfileID *string            `json:"profile_id"`
	Mode      *string            `json:"mode"`
	Port      *int               `json:"port"`
	Rules     *[]model.ProxyRule `json:"rules"`
}

// ProxySettings returns the current effective proxy configuration.
func (s *Service) ProxySettings() ProxySettingsView {
	s.mu.RLock()
	settings := s.state.Proxy
	profiles := append([]model.Profile(nil), s.state.Profiles...)
	s.mu.RUnlock()
	if mode := normalizeProxyMode(settings.Mode); mode != "" {
		settings.Mode = mode
	} else {
		settings.Mode = s.cfg.CoreMode
	}
	if settings.Port == 0 {
		settings.Port = s.cfg.CoreMixedPort
	}
	view := ProxySettingsView{
		ProfileID: settings.ProfileID,
		Mode:      settings.Mode,
		Port:      settings.Port,
		MinPort:   model.ProxyPortMin,
		MaxPort:   model.ProxyPortMax,
		Rules:     append([]model.ProxyRule{}, settings.Rules...),
	}
	matched := false
	if view.ProfileID != "" {
		for _, profile := range profiles {
			if profile.ID == view.ProfileID && profile.Enabled {
				view.ProfileName = profile.Name
				matched = true
				break
			}
		}
	}
	if !matched {
		view.ProfileID = ""
		for _, profile := range profiles {
			if profile.Enabled {
				view.ProfileID = profile.ID
				view.ProfileName = profile.Name
				break
			}
		}
	}
	return view
}

// UpdateProxySettings applies profile/mode/port changes. Port changes bind the
// new gateway before closing the old one, so a failed change keeps the previous
// listener alive.
func (s *Service) UpdateProxySettings(input ProxySettingsInput) (ProxySettingsView, error) {
	s.proxyMu.Lock()
	defer s.proxyMu.Unlock()
	s.gatewayMu.RLock()
	gatewayReady := s.gateway != nil
	s.gatewayMu.RUnlock()
	if s.core == nil || !gatewayReady {
		return s.ProxySettings(), errors.New("本地代理未启用")
	}
	current := s.ProxySettings()
	s.mu.RLock()
	profileID := s.state.Proxy.ProfileID
	storedMode := s.state.Proxy.Mode
	s.mu.RUnlock()
	mode := current.Mode
	port := current.Port
	rules := current.Rules
	coreChanged := storedMode != "" && storedMode != current.Mode

	if input.Mode != nil {
		mode = normalizeProxyMode(*input.Mode)
		if mode == "" {
			return current, invalid("代理模式必须是 rule、global 或 direct")
		}
		coreChanged = coreChanged || mode != current.Mode
	}
	if input.ProfileID != nil {
		profileID = *input.ProfileID
		if profileID != "" {
			profile, err := s.FindProfile(profileID)
			if err != nil {
				return current, invalid("输出订阅不存在")
			}
			if !profile.Enabled {
				return current, invalid("输出订阅未启用")
			}
		}
		coreChanged = true
	}
	if input.Port != nil {
		port = *input.Port
		if port < model.ProxyPortMin || port > model.ProxyPortMax {
			return current, invalid("代理端口必须在 %d-%d 之间", model.ProxyPortMin, model.ProxyPortMax)
		}
		if port == s.cfg.CoreInternalPort {
			return current, invalid("代理端口 %d 与 mihomo 内部端口冲突，请选择其他端口", port)
		}
	}
	if input.Rules != nil {
		normalized, err := normalizeProxyRuleList(*input.Rules)
		if err != nil {
			return current, invalid("%s", err.Error())
		}
		rules = normalized
		if !slices.Equal(current.Rules, rules) {
			coreChanged = true
		}
	}

	if port != current.Port {
		if err := s.rebindGateway(port); err != nil {
			return s.ProxySettings(), err
		}
	}
	if mode != current.Mode {
		if err := s.core.SetMode(mode); err != nil {
			return s.ProxySettings(), invalid("%s", err.Error())
		}
	}

	s.mu.Lock()
	s.state.Proxy.ProfileID = profileID
	s.state.Proxy.Mode = mode
	s.state.Proxy.Port = port
	s.state.Proxy.Rules = append([]model.ProxyRule(nil), rules...)
	s.persistLocked()
	s.mu.Unlock()

	if coreChanged {
		s.kickCore()
	}
	return s.ProxySettings(), nil
}

func (s *Service) rebindGateway(port int) error {
	cfg := s.cfg
	s.gatewayMu.RLock()
	old := s.gateway
	ctx := s.startCtx
	s.gatewayMu.RUnlock()
	if old == nil {
		return errors.New("代理网关未初始化")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	replacement := gateway.New(gateway.Options{
		ListenAddr:   proxyListenAddrFor(cfg, port),
		UpstreamAddr: fmt.Sprintf("127.0.0.1:%d", s.cfg.CoreInternalPort),
		Auth:         s.gwAuth,
		OnLog:        s.recordTraffic,
	}, s.log)
	go func() {
		if err := replacement.Start(ctx); err != nil {
			s.log.Error("新代理端口启动失败", "port", port, "error", err)
		}
	}()
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		status := replacement.Status()
		if status.Running {
			break
		}
		if status.Error != "" {
			_ = replacement.Close()
			return fmt.Errorf("代理端口 %d 启动失败: %s", port, status.Error)
		}
		time.Sleep(30 * time.Millisecond)
	}
	if !replacement.Status().Running {
		_ = replacement.Close()
		return fmt.Errorf("代理端口 %d 未能在 4 秒内启动", port)
	}
	s.gatewayMu.Lock()
	s.gateway = replacement
	s.cfg.CoreMixedPort = port
	s.gatewayMu.Unlock()
	_ = old.Close()
	return nil
}

func normalizeProxyMode(mode string) string {
	switch mode {
	case model.ProxyModeRule, model.ProxyModeGlobal, model.ProxyModeDirect:
		return mode
	default:
		return ""
	}
}

func (s *Service) proxyMode() string {
	settings := s.ProxySettings()
	return settings.Mode
}

func (s *Service) proxyPort() int {
	settings := s.ProxySettings()
	return settings.Port
}
