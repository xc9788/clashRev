package service

import (
	"context"
	"fmt"
	"net"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"clashrev/internal/builder"
	"clashrev/internal/model"
	"clashrev/internal/netgate"
)

const coreDebounce = 2 * time.Second

// kickCore asks the core worker to rebuild the local proxy profile. It never
// blocks the caller, which is important because many callers hold s.mu.
func (s *Service) kickCore() {
	if s.core == nil {
		return
	}
	select {
	case s.coreKick <- struct{}{}:
	default:
	}
}

func (s *Service) coreLoop(ctx context.Context) {
	s.kickCore()
	var debounce *time.Timer
	var debounceC <-chan time.Time
	geoInterval := s.cfg.GeoUpdateInterval
	if geoInterval <= 0 {
		geoInterval = 24 * time.Hour
	}
	geo := time.NewTicker(geoInterval)
	defer geo.Stop()
	defer func() {
		if debounce != nil {
			debounce.Stop()
		}
		s.core.Close()
	}()
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.coreKick:
			if debounce == nil {
				debounce = time.NewTimer(coreDebounce)
				debounceC = debounce.C
			}
		case <-debounceC:
			debounce = nil
			debounceC = nil
			s.rebuildCore(ctx)
		case <-geo.C:
			if s.cfg.GeoAutoUpdate {
				go s.autoUpdateGeo(ctx)
			}
		}
	}
}

func (s *Service) rebuildCore(ctx context.Context) {
	if s.core == nil {
		return
	}
	state, snapshots := s.snapshotState()
	profile, ok := s.coreProfile(state)
	if !ok {
		message := "没有启用的输出订阅，本地代理暂不可用"
		if s.cfg.CoreProfile != "" {
			message = fmt.Sprintf("找不到已启用的输出订阅 %q，请检查 CLASHREV_CORE_PROFILE", s.cfg.CoreProfile)
		}
		s.core.Clear(message)
		s.stopGateway()
		return
	}
	data := make([]builder.SourceData, 0, len(profile.SourceIDs))
	for _, id := range profile.SourceIDs {
		source, exists := sourceByID(state.Sources, id)
		if !exists || !source.Enabled {
			continue
		}
		snapshot := snapshots[id]
		if snapshot == nil {
			continue
		}
		data = append(data, builder.SourceData{Source: source, Proxies: snapshot.Proxies, ProxyGroups: snapshot.ProxyGroups})
	}
	collection, err := builder.Collect(profile, data)
	if err != nil {
		s.core.SetError(fmt.Errorf("构建本地代理配置失败: %w", err))
		return
	}
	builder.ApplyHealth(collection.Nodes, state.Health)
	// The local proxy should carry every configured node, including nodes whose
	// cached health is stale or currently failing: mihomo's own url-test groups
	// make the runtime decision. Output subscriptions still honor OnlyAlive.
	kernelProfile := profile
	kernelProfile.OnlyAlive = false
	result, err := builder.Build(kernelProfile, collection.Nodes, collection.SourceGroups)
	if err != nil {
		s.core.SetError(fmt.Errorf("生成本地代理配置失败: %w", err))
		return
	}
	activeNames := make(map[string]string, len(collection.Nodes))
	for _, node := range collection.Nodes {
		activeNames[node.Fingerprint] = node.Name
	}
	raw, names, err := s.buildKernelConfig(result.YAML, collection.Nodes, snapshots)
	if err != nil {
		s.core.SetError(fmt.Errorf("生成本地代理探测配置失败: %w", err))
		return
	}
	mode := normalizeProxyMode(state.Proxy.Mode)
	if mode == "" {
		mode = s.cfg.CoreMode
	}
	raw, ruleWarnings, err := injectLocalProxyRules(raw, mode, state.Proxy.Rules)
	if err != nil {
		s.core.SetError(fmt.Errorf("应用本地代理自定义规则失败: %w", err))
		return
	}
	for _, warning := range ruleWarnings {
		s.log.Warn("本地代理自定义规则未生效", "detail", warning)
	}
	// The simplified fallback config has the same active proxies and groups,
	// so keep the user's local rules there too if the probe-augmented config is
	// rejected by the kernel.
	if fallbackRaw, _, fallbackErr := injectLocalProxyRules(result.YAML, mode, state.Proxy.Rules); fallbackErr == nil {
		result.YAML = fallbackRaw
	} else {
		s.log.Warn("回退配置应用本地代理自定义规则失败", "error", fallbackErr)
	}
	applied := false
	if err := s.core.Apply(ctx, raw, profile, names); err != nil {
		s.log.Warn("完整内核配置加载失败，回退为仅当前输出配置", "error", err)
		if fallbackErr := s.core.Apply(ctx, result.YAML, profile, activeNames); fallbackErr != nil {
			s.core.SetError(fmt.Errorf("本地代理加载失败: %w", fallbackErr))
		} else {
			applied = true
		}
	} else {
		applied = true
	}
	s.gatewayCfgMu.Lock()
	if s.netgate != nil {
		settings := s.GatewaySettings().GatewaySettings
		if applied && settings.Enabled {
			opts := netgate.Options{
				Enabled:    true,
				Mode:       settings.Mode,
				IP:         settings.IP,
				Interface:  settings.Interface,
				TProxyPort: settings.TProxyPort,
				DNSPort:    settings.DNSPort,
				Firewall:   settings.Firewall,
				TUNDevice:  settings.TUNDevice,
				IPv6Block:  settings.IPv6Block,
				BlockQUIC:  settings.BlockQUICEnabled(),
			}
			var err error
			if !s.netgate.Status().Enabled {
				err = s.netgate.Update(ctx, opts)
			} else {
				err = s.netgate.Start(ctx)
			}
			if err != nil {
				s.log.Warn("透明网关规则未生效", "error", err)
			}
		} else {
			s.netgate.Stop()
		}
	}
	s.gatewayCfgMu.Unlock()
}

// buildKernelConfig appends every snapshot node that is not part of the active
// profile as an unreferenced proxy with a stable alias. Health checks address
// these aliases through the mihomo controller delay API, so all sources can be
// tested by one kernel even though the local proxy only routes the active
// profile.
func (s *Service) buildKernelConfig(raw []byte, active []model.Node, snapshots map[string]*model.Snapshot) ([]byte, map[string]string, error) {
	var cfg map[string]any
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		return nil, nil, err
	}
	proxies, _ := cfg["proxies"].([]any)
	names := make(map[string]string, len(active))
	used := make(map[string]struct{}, len(proxies))
	for _, proxy := range proxies {
		mapping, _ := proxy.(map[string]any)
		if name, _ := mapping["name"].(string); name != "" {
			used[name] = struct{}{}
		}
	}
	for _, node := range active {
		names[node.Fingerprint] = node.Name
	}
	for _, snapshot := range snapshots {
		for _, proxy := range snapshot.Proxies {
			fingerprint := builder.Fingerprint(proxy)
			if _, exists := names[fingerprint]; exists {
				continue
			}
			alias := "__probe_" + fingerprint
			if len(alias) > 60 {
				alias = alias[:60]
			}
			for {
				if _, exists := used[alias]; !exists {
					break
				}
				alias += "_"
			}
			clone := make(map[string]any, len(proxy)+1)
			for key, value := range proxy {
				clone[key] = value
			}
			clone["name"] = alias
			used[alias] = struct{}{}
			names[fingerprint] = alias
			proxies = append(proxies, clone)
		}
	}
	cfg["proxies"] = proxies
	rendered, err := yaml.Marshal(cfg)
	if err != nil {
		return nil, nil, err
	}
	return rendered, names, nil
}

func (s *Service) coreProfile(state model.State) (model.Profile, bool) {
	selector := state.Proxy.ProfileID
	if selector == "" {
		selector = s.cfg.CoreProfile
	}
	if selector != "" {
		for _, profile := range state.Profiles {
			if (profile.ID == selector || profile.Name == selector) && profile.Enabled {
				return profile, true
			}
		}
	}
	for _, profile := range state.Profiles {
		if profile.Enabled {
			return profile, true
		}
	}
	return model.Profile{}, false
}

func sourceByID(sources []model.Source, id string) (model.Source, bool) {
	for _, source := range sources {
		if source.ID == id {
			return source, true
		}
	}
	return model.Source{}, false
}

// CoreStatus returns the external kernel and public gateway state.
func (s *Service) CoreStatus() model.CoreStatus {
	if s.core == nil {
		return model.CoreStatus{Enabled: false, State: "disabled"}
	}
	status := s.core.Status()
	port := s.proxyPort()
	status.Enabled = true
	status.MixedPort = port
	status.Mode = s.proxyMode()
	status.BindAddress = s.cfg.CoreBindAddress
	status.AllowLAN = s.cfg.CoreAllowLAN
	status.LocalProxy = fmt.Sprintf("127.0.0.1:%d", port)
	status.InternalPort = s.cfg.CoreInternalPort
	status.AuthRequired = s.ProxyAuthRequired()
	status.AuthUsers = s.ProxyUserCount()
	if s.cfg.CoreAllowLAN && bindAllowsLAN(s.cfg.CoreBindAddress) {
		status.LANAddresses = lanProxyAddresses(port)
	}
	s.gatewayMu.RLock()
	gatewayServer := s.gateway
	s.gatewayMu.RUnlock()
	if gatewayServer != nil {
		gw := gatewayServer.Status()
		status.GatewayRunning = gw.Running
		status.GatewayAddr = gw.Addr
		status.GatewayError = gw.Error
		status.GatewayConns = gw.Connections
		if gw.Addr != "" {
			status.LocalProxy = "127.0.0.1:" + portOf(gw.Addr, port)
		}
	}
	return status
}

// CoreReload schedules a rebuild from the current state.
func (s *Service) CoreReload() { s.kickCore() }

// CoreCheckVersion checks GitHub for a newer mihomo release.
func (s *Service) CoreCheckVersion(ctx context.Context) (model.CoreStatus, error) {
	if s.core == nil {
		return model.CoreStatus{Enabled: false, State: "disabled"}, fmt.Errorf("mihomo 内核未启用")
	}
	if err := s.core.CheckLatestVersion(ctx); err != nil {
		return s.CoreStatus(), err
	}
	return s.CoreStatus(), nil
}

// CoreCheckGeo compares local geodata with the configured mirrors.
func (s *Service) CoreCheckGeo(ctx context.Context) (model.CoreStatus, error) {
	if s.core == nil {
		return model.CoreStatus{Enabled: false, State: "disabled"}, fmt.Errorf("mihomo 内核未启用")
	}
	if err := s.core.CheckGeo(ctx); err != nil {
		return s.CoreStatus(), err
	}
	return s.CoreStatus(), nil
}

// CoreUpdateGeo starts an asynchronous geodata update.
func (s *Service) CoreUpdateGeo() error {
	if s.core == nil {
		return fmt.Errorf("mihomo 内核未启用")
	}
	go func() {
		updateCtx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
		defer cancel()
		if err := s.core.UpdateGeo(updateCtx); err != nil {
			s.addEvent("warn", fmt.Sprintf("GEO 数据更新失败：%s", err.Error()))
			return
		}
		if s.traffic != nil {
			s.traffic.ReloadSites()
		}
		s.addEvent("info", "GEO 数据更新完成，内核已热重启")
	}()
	return nil
}

// CoreUpgrade downloads and installs the requested mihomo version. An empty
// target means the latest release. The public gateway listener stays bound
// while the kernel process is restarted.
func (s *Service) CoreUpgrade(target string) error {
	if s.core == nil {
		return fmt.Errorf("mihomo 内核未启用")
	}
	if s.core.Status().Upgrading {
		return fmt.Errorf("mihomo 正在升级")
	}
	go func() {
		upgradeCtx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
		defer cancel()
		label := target
		if label == "" {
			label = "最新版本"
		}
		if err := s.core.Upgrade(upgradeCtx, target); err != nil {
			s.addEvent("warn", fmt.Sprintf("mihomo 升级失败：%s", err.Error()))
			return
		}
		s.addEvent("info", fmt.Sprintf("mihomo 已升级到 %s", label))
	}()
	return nil
}

func (s *Service) autoUpdateGeo(ctx context.Context) {
	if s.core == nil {
		return
	}
	updateCtx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	if err := s.core.UpdateGeo(updateCtx); err != nil {
		s.addEvent("warn", fmt.Sprintf("GEO 数据自动更新失败：%s", err.Error()))
		return
	}
	if s.traffic != nil {
		s.traffic.ReloadSites()
	}
	s.addEvent("info", "GEO 数据自动更新完成，内核已热重启")
}

func (s *Service) addEvent(level, message string) {
	s.mu.Lock()
	s.eventLocked(level, message, "", "")
	s.persistLocked()
	s.mu.Unlock()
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

func portOf(address string, fallback int) string {
	_, port, err := net.SplitHostPort(address)
	if err != nil || port == "" {
		return strconv.Itoa(fallback)
	}
	return port
}
