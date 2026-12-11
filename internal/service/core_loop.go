package service

import (
	"context"
	"fmt"
	"time"

	"clashrev/internal/builder"
	"clashrev/internal/core"
	"clashrev/internal/model"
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
		data = append(data, builder.SourceData{Source: source, Proxies: snapshot.Proxies})
	}
	collection, err := builder.Collect(profile, data)
	if err != nil {
		s.core.SetError(fmt.Errorf("构建本地代理配置失败: %w", err))
		return
	}
	builder.ApplyHealth(collection.Nodes, state.Health)
	valid := collection.Nodes[:0]
	skipped := 0
	var firstSkip error
	for _, node := range collection.Nodes {
		if err := core.ValidateProxy(node.Proxy); err != nil {
			skipped++
			if firstSkip == nil {
				firstSkip = fmt.Errorf("%s: %w", node.Name, err)
			}
			continue
		}
		valid = append(valid, node)
	}
	collection.Nodes = valid
	if skipped > 0 {
		s.log.Warn("本地代理跳过无法解析的节点", "count", skipped, "first", firstSkip)
	}
	// The local proxy should carry every configured node, including nodes whose
	// cached health is stale or currently failing: mihomo's own url-test groups
	// make the runtime decision. Output subscriptions still honor OnlyAlive.
	kernelProfile := profile
	kernelProfile.OnlyAlive = false
	result, err := builder.Build(kernelProfile, collection.Nodes)
	if err != nil {
		s.core.SetError(fmt.Errorf("生成本地代理配置失败: %w", err))
		return
	}
	if err := s.core.Apply(ctx, result.YAML, profile); err != nil {
		s.log.Warn("本地代理加载失败", "profile", profile.Name, "error", err)
	}
}

func (s *Service) coreProfile(state model.State) (model.Profile, bool) {
	selector := s.cfg.CoreProfile
	if selector != "" {
		for _, profile := range state.Profiles {
			if (profile.ID == selector || profile.Name == selector) && profile.Enabled {
				return profile, true
			}
		}
		return model.Profile{}, false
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
	s.addEvent("info", "GEO 数据自动更新完成，正在重新加载本地代理")
	s.kickCore()
}

func (s *Service) addEvent(level, message string) {
	s.mu.Lock()
	s.eventLocked(level, message, "", "")
	s.persistLocked()
	s.mu.Unlock()
}

// CoreStatus returns the current embedded core state for the UI.
func (s *Service) CoreStatus() model.CoreStatus {
	if s.core == nil {
		return model.CoreStatus{Enabled: false, State: "disabled"}
	}
	return s.core.Status()
}

// CoreReload schedules a rebuild from the current state.
func (s *Service) CoreReload() {
	s.kickCore()
}

// CoreCheckVersion checks GitHub for a newer mihomo release.
func (s *Service) CoreCheckVersion(ctx context.Context) (model.CoreStatus, error) {
	if s.core == nil {
		return model.CoreStatus{Enabled: false, State: "disabled"}, fmt.Errorf("mihomo 内核未启用")
	}
	if err := s.core.CheckLatestVersion(ctx); err != nil {
		return s.core.Status(), err
	}
	return s.core.Status(), nil
}

// CoreCheckGeo compares local geodata with the configured mirrors.
func (s *Service) CoreCheckGeo(ctx context.Context) (model.CoreStatus, error) {
	if s.core == nil {
		return model.CoreStatus{Enabled: false, State: "disabled"}, fmt.Errorf("mihomo 内核未启用")
	}
	if err := s.core.CheckGeo(ctx); err != nil {
		return s.core.Status(), err
	}
	return s.core.Status(), nil
}

// CoreUpdateGeo starts an asynchronous geodata update. Progress is exposed
// through CoreStatus.GeoUpdating; the UI polls /api/bootstrap.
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
		s.addEvent("info", "GEO 数据更新完成，正在重新加载本地代理")
		s.kickCore()
	}()
	return nil
}
