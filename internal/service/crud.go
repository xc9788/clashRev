package service

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"

	"clashrev/internal/builder"
	"clashrev/internal/fetch"
	"clashrev/internal/model"
)

var dailyPattern = regexp.MustCompile(`^([01]?\d|2[0-3]):([0-5]\d)$`)

// SourceInput is the editable source projection accepted by the API.
type SourceInput struct {
	Name            string            `json:"name"`
	URL             string            `json:"url"`
	Enabled         *bool             `json:"enabled,omitempty"`
	RefreshPolicy   string            `json:"refresh_policy"`
	IntervalMinutes int               `json:"interval_minutes"`
	DailyAt         string            `json:"daily_at"`
	Headers         map[string]string `json:"headers,omitempty"`
	Proxy           string            `json:"proxy,omitempty"`
}

// CreateSource validates and persists a new subscription source, then starts a
// first fetch in the background.
func (s *Service) CreateSource(input SourceInput) (model.Source, error) {
	source, err := s.normalizeSource(model.Source{}, input, true)
	if err != nil {
		return model.Source{}, err
	}
	now := s.now()
	source.ID = randomID(8)
	source.Kind = model.SourceKindURL
	source.CreatedAt = now
	source.UpdatedAt = now
	source.NextRefreshAt = s.initialNext(source, now)

	s.mu.Lock()
	s.state.Sources = append(s.state.Sources, source)
	s.eventLocked("info", fmt.Sprintf("已添加订阅源「%s」", source.Name), source.ID, "")
	s.persistLocked()
	s.mu.Unlock()

	go s.refreshBackground(source.ID)
	return source, nil
}

// UpdateSource replaces the editable fields of an existing source.
func (s *Service) UpdateSource(id string, input SourceInput) (model.Source, error) {
	s.mu.Lock()
	existing := s.findSourceLocked(id)
	if existing == nil {
		s.mu.Unlock()
		return model.Source{}, notFound("订阅源不存在")
	}
	if existing.IsFile() {
		updated, err := s.updateFileSourceLocked(existing, input)
		s.mu.Unlock()
		if err == nil {
			s.kickCore()
		}
		return updated, err
	}
	old := *existing
	source, err := s.normalizeSource(old, input, false)
	if err != nil {
		s.mu.Unlock()
		return model.Source{}, err
	}
	urlChanged := source.URL != old.URL
	proxyChanged := source.Proxy != old.Proxy
	if urlChanged || proxyChanged {
		source.ETag = ""
		source.LastModified = ""
		source.Failures = 0
	}
	if urlChanged {
		source.ExpiresAt = nil
		source.UserInfo = nil
		source.ExpiryNotified = false
	}
	if urlChanged || proxyChanged || source.Enabled != old.Enabled || source.RefreshPolicy != old.RefreshPolicy || source.DailyAt != old.DailyAt || source.IntervalMinutes != old.IntervalMinutes {
		source.NextRefreshAt = s.initialNext(source, s.now())
	}
	source.UpdatedAt = s.now()
	*existing = source
	s.eventLocked("info", fmt.Sprintf("已更新订阅源「%s」", source.Name), source.ID, "")
	s.persistLocked()
	s.mu.Unlock()

	if urlChanged || proxyChanged || s.snapshot(id) == nil {
		go s.refreshBackground(id)
	}
	s.kickCore()
	return source, nil
}

// DeleteSource removes a source if no profile references it.
func (s *Service) DeleteSource(id string) error {
	s.mu.Lock()
	source := s.findSourceLocked(id)
	if source == nil {
		s.mu.Unlock()
		return notFound("订阅源不存在")
	}
	if names := s.isSourceUsedLocked(id); len(names) > 0 {
		s.mu.Unlock()
		return conflict("订阅源仍被输出配置使用：%s", strings.Join(names, "、"))
	}
	name := source.Name
	idx := -1
	for i := range s.state.Sources {
		if s.state.Sources[i].ID == id {
			idx = i
			break
		}
	}
	s.state.Sources = append(s.state.Sources[:idx], s.state.Sources[idx+1:]...)
	delete(s.snapshots, id)
	s.markSourceNodesGoneLocked(id, s.now())
	s.eventLocked("info", fmt.Sprintf("已删除订阅源「%s」", name), "", "")
	s.persistLocked()
	s.mu.Unlock()
	if err := s.store.DeleteSnapshot(id); err != nil {
		s.log.Warn("删除订阅快照失败", "source_id", id, "error", err)
	}
	s.sourceLocks.Delete(id)
	return nil
}

func (s *Service) normalizeSource(base model.Source, input SourceInput, create bool) (model.Source, error) {
	source := base
	if source.Kind == "" {
		source.Kind = model.SourceKindURL
	}
	source.Name = strings.TrimSpace(input.Name)
	source.URL = strings.TrimSpace(input.URL)
	if source.Name == "" {
		if parsed, err := url.Parse(source.URL); err == nil && parsed.Hostname() != "" {
			source.Name = parsed.Hostname()
		} else {
			source.Name = "我的订阅源"
		}
	}
	if len([]rune(source.Name)) > 80 {
		return model.Source{}, invalid("订阅源名称不能超过 80 个字符")
	}
	parsed, err := url.Parse(source.URL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return model.Source{}, invalid("订阅地址必须是有效的 http/https URL")
	}
	if len(source.URL) > 4096 {
		return model.Source{}, invalid("订阅地址过长")
	}
	if input.Enabled != nil {
		source.Enabled = *input.Enabled
	} else if create {
		source.Enabled = true
	}
	source.RefreshPolicy = strings.TrimSpace(input.RefreshPolicy)
	if source.RefreshPolicy == "" {
		source.RefreshPolicy = model.RefreshInterval
	}
	switch source.RefreshPolicy {
	case model.RefreshInterval, model.RefreshDaily, model.RefreshOnDemand, model.RefreshManual:
	default:
		return model.Source{}, invalid("刷新策略必须是 interval、daily、on_demand 或 manual")
	}
	source.IntervalMinutes = input.IntervalMinutes
	if source.IntervalMinutes <= 0 {
		source.IntervalMinutes = 60
	}
	if source.IntervalMinutes > 7*24*60 {
		return model.Source{}, invalid("刷新间隔不能超过 7 天")
	}
	source.DailyAt = strings.TrimSpace(input.DailyAt)
	if source.RefreshPolicy == model.RefreshDaily {
		if !dailyPattern.MatchString(source.DailyAt) {
			return model.Source{}, invalid("每日刷新时间格式应为 HH:MM")
		}
	} else if source.DailyAt == "" {
		source.DailyAt = "04:00"
	}
	if len(input.Headers) > 20 {
		return model.Source{}, invalid("自定义请求头不能超过 20 个")
	}
	source.Headers = make(map[string]string, len(input.Headers))
	for key, value := range input.Headers {
		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		if key == "" || len(key) > 64 || len(value) > 2048 {
			return model.Source{}, invalid("自定义请求头包含非法字段")
		}
		if strings.ContainsAny(key, "\r\n:") || strings.ContainsAny(value, "\r\n") {
			return model.Source{}, invalid("自定义请求头包含换行或非法字符")
		}
		source.Headers[key] = value
	}
	source.Proxy = strings.TrimSpace(input.Proxy)
	if err := fetch.ValidateProxy(source.Proxy); err != nil {
		return model.Source{}, invalid("%s", err.Error())
	}
	source.Name = strings.TrimSpace(source.Name)
	return source, nil
}

func (s *Service) initialNext(source model.Source, now time.Time) *time.Time {
	source.Failures = 0
	return s.computeNext(source, now, true)
}

func (s *Service) computeNext(source model.Source, now time.Time, success bool) *time.Time {
	if !source.Enabled || source.Expired(now) {
		return nil
	}
	switch source.RefreshPolicy {
	case model.RefreshInterval:
		if !success && source.Failures > 0 {
			delay := 2 * time.Minute
			for i := 1; i < source.Failures && delay < 30*time.Minute; i++ {
				delay *= 2
			}
			if delay > 30*time.Minute {
				delay = 30 * time.Minute
			}
			next := now.Add(delay)
			return &next
		}
		interval := time.Duration(source.IntervalMinutes) * time.Minute
		if interval <= 0 {
			interval = time.Hour
		}
		next := now.Add(interval)
		return &next
	case model.RefreshDaily:
		if !success {
			next := now.Add(10 * time.Minute)
			return &next
		}
		return s.nextDaily(now, source.DailyAt)
	default:
		return nil
	}
}

func (s *Service) nextDaily(now time.Time, at string) *time.Time {
	matches := dailyPattern.FindStringSubmatch(at)
	if len(matches) != 3 {
		return nil
	}
	var hour, minute int
	_, _ = fmt.Sscanf(matches[1], "%d", &hour)
	_, _ = fmt.Sscanf(matches[2], "%d", &minute)
	local := now.In(s.cfg.Location)
	next := time.Date(local.Year(), local.Month(), local.Day(), hour, minute, 0, 0, s.cfg.Location)
	if !next.After(local.Add(time.Minute)) {
		next = next.Add(24 * time.Hour)
	}
	return &next
}

func (s *Service) snapshot(id string) *model.Snapshot {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.snapshots[id]
}

func (s *Service) refreshBackground(id string) {
	ctx, cancel := context.WithTimeout(context.Background(), s.cfg.FetchTimeout+5*time.Second)
	defer cancel()
	_, _ = s.RefreshSource(ctx, id, true)
}

// ProfileInput is the editable profile projection accepted by the API.
type ProfileInput struct {
	Name              string              `json:"name"`
	Enabled           *bool               `json:"enabled,omitempty"`
	SourceIDs         []string            `json:"source_ids"`
	Include           string              `json:"include"`
	Exclude           string              `json:"exclude"`
	GroupMode         string              `json:"group_mode"`
	GroupBy           []string            `json:"group_by"`
	GroupType         string              `json:"group_type"`
	CustomGroups      []model.CustomGroup `json:"custom_groups"`
	ManualGroups      []model.ManualGroup `json:"manual_groups"`
	OnlyAlive         *bool               `json:"only_alive,omitempty"`
	AllowUnverified   bool                `json:"allow_unverified"`
	Sort              string              `json:"sort"`
	ClientUpdateHours int                 `json:"client_update_hours"`
	Rules             []string            `json:"rules"`
}

// CreateProfile creates a stable, token-addressed subscription profile.
func (s *Service) CreateProfile(input ProfileInput) (model.Profile, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	profile, err := s.normalizeProfile(model.Profile{}, input, true)
	if err != nil {
		return model.Profile{}, err
	}
	now := s.now()
	profile.ID = randomID(8)
	profile.Token = randomToken()
	profile.CreatedAt = now
	profile.UpdatedAt = now

	s.state.Profiles = append(s.state.Profiles, profile)
	s.eventLocked("info", fmt.Sprintf("已创建输出配置「%s」", profile.Name), "", profile.ID)
	s.persistLocked()
	s.kickCore()
	return profile, nil
}

// UpdateProfile replaces the editable fields of a profile.
func (s *Service) UpdateProfile(id string, input ProfileInput) (model.Profile, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	existing := s.findProfileLocked(id)
	if existing == nil {
		return model.Profile{}, notFound("输出配置不存在")
	}
	profile, err := s.normalizeProfile(*existing, input, false)
	if err != nil {
		return model.Profile{}, err
	}
	profile.ID = existing.ID
	profile.Token = existing.Token
	profile.CreatedAt = existing.CreatedAt
	profile.UpdatedAt = s.now()
	*existing = profile
	s.eventLocked("info", fmt.Sprintf("已更新输出配置「%s」", profile.Name), "", profile.ID)
	s.persistLocked()
	s.kickCore()
	return profile, nil
}

func (s *Service) normalizeProfile(base model.Profile, input ProfileInput, create bool) (model.Profile, error) {
	profile := base
	profile.Name = strings.TrimSpace(input.Name)
	if profile.Name == "" {
		profile.Name = "我的 Clash 订阅"
	}
	if len([]rune(profile.Name)) > 80 {
		return model.Profile{}, invalid("输出配置名称不能超过 80 个字符")
	}
	if input.Enabled != nil {
		profile.Enabled = *input.Enabled
	} else if create {
		profile.Enabled = true
	}
	seen := make(map[string]struct{}, len(input.SourceIDs))
	profile.SourceIDs = make([]string, 0, len(input.SourceIDs))
	for _, id := range input.SourceIDs {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		profile.SourceIDs = append(profile.SourceIDs, id)
	}
	if len(profile.SourceIDs) == 0 {
		return model.Profile{}, invalid("输出配置至少需要选择一个订阅源")
	}
	for _, id := range profile.SourceIDs {
		if s.findSourceLocked(id) == nil {
			return model.Profile{}, invalid("选择的订阅源不存在")
		}
	}
	profile.Include = strings.TrimSpace(input.Include)
	profile.Exclude = strings.TrimSpace(input.Exclude)

	// group_by is the structured input. group_mode is kept for older API
	// clients and state files; when both are present group_by wins.
	groupMode := strings.TrimSpace(input.GroupMode)
	switch {
	case input.GroupBy != nil:
		profile.GroupBy = append([]string(nil), input.GroupBy...)
		profile.GroupMode = ""
		profile.GroupType = ""
	case groupMode != "":
		switch groupMode {
		case model.GroupRegion, model.GroupRegionAuto, model.GroupGlobal:
		default:
			return model.Profile{}, invalid("分组方式必须是 region、region_auto 或 global")
		}
		profile.GroupBy = nil
		profile.GroupMode = groupMode
		profile.GroupType = ""
	case create:
		profile.GroupBy = nil
		profile.GroupMode = model.GroupRegion
	default:
		// Update without any grouping field: keep the existing grouping so
		// clients that only edit other settings do not reset it.
	}
	if value := strings.TrimSpace(input.GroupType); value != "" {
		profile.GroupType = value
	}

	profile.CustomGroups = make([]model.CustomGroup, 0, len(input.CustomGroups))
	for _, custom := range input.CustomGroups {
		name := strings.TrimSpace(custom.Name)
		pattern := strings.TrimSpace(custom.Pattern)
		if name == "" && pattern == "" {
			continue
		}
		profile.CustomGroups = append(profile.CustomGroups, model.CustomGroup{Name: name, Pattern: pattern})
	}
	if len(profile.CustomGroups) == 0 {
		profile.CustomGroups = nil
	}
	// Manual groups are created from the preview UI. A nil field means the
	// caller predates the feature (or only edits unrelated fields), so the
	// existing curated groups are preserved instead of silently dropped. An
	// explicit empty array clears them.
	if input.ManualGroups != nil || create {
		manualGroups := make([]model.ManualGroup, 0, len(input.ManualGroups))
		for _, raw := range input.ManualGroups {
			group := builder.NormalizeManualGroup(raw)
			if group.Name == "" && !group.All && len(group.Keywords) == 0 && group.Pattern == "" &&
				len(group.Regions) == 0 && len(group.Protocols) == 0 && len(group.SourceIDs) == 0 &&
				len(group.IncludeNodes) == 0 && len(group.ExcludeNodes) == 0 {
				continue
			}
			manualGroups = append(manualGroups, group)
		}
		profile.ManualGroups = manualGroups
		if len(profile.ManualGroups) == 0 {
			profile.ManualGroups = nil
		}
	}
	profile.NormalizeGrouping()

	profile.Sort = strings.TrimSpace(input.Sort)
	if profile.Sort == "" {
		profile.Sort = model.SortLatency
	}
	if input.OnlyAlive != nil {
		profile.OnlyAlive = *input.OnlyAlive
	} else if create {
		profile.OnlyAlive = true
	}
	profile.AllowUnverified = input.AllowUnverified
	profile.ClientUpdateHours = input.ClientUpdateHours
	if profile.ClientUpdateHours <= 0 {
		profile.ClientUpdateHours = 6
	}
	profile.Rules = make([]string, 0, len(input.Rules))
	for _, rule := range input.Rules {
		rule = strings.TrimSpace(rule)
		if rule == "" || strings.HasPrefix(rule, "#") {
			continue
		}
		if len(rule) > 1000 {
			return model.Profile{}, invalid("单条规则不能超过 1000 个字符")
		}
		if strings.ContainsAny(rule, "\r\n") {
			return model.Profile{}, invalid("规则不能包含换行")
		}
		profile.Rules = append(profile.Rules, rule)
	}
	if len(profile.Rules) > 1000 {
		return model.Profile{}, invalid("自定义规则不能超过 1000 条")
	}
	if err := builder.ValidateProfile(profile); err != nil {
		return model.Profile{}, invalid("%s", err.Error())
	}
	return profile, nil
}

// DeleteProfile removes a profile and invalidates its subscription URL.
func (s *Service) DeleteProfile(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	profile := s.findProfileLocked(id)
	if profile == nil {
		return notFound("输出配置不存在")
	}
	for i := range s.state.Profiles {
		if s.state.Profiles[i].ID == id {
			s.state.Profiles = append(s.state.Profiles[:i], s.state.Profiles[i+1:]...)
			break
		}
	}
	delete(s.served, id)
	s.eventLocked("warn", fmt.Sprintf("已删除输出配置「%s」，旧订阅地址立即失效", profile.Name), "", "")
	s.persistLocked()
	s.kickCore()
	return nil
}

// RotateToken revokes the old subscription URL and returns a new token.
func (s *Service) RotateToken(id string) (model.Profile, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	profile := s.findProfileLocked(id)
	if profile == nil {
		return model.Profile{}, notFound("输出配置不存在")
	}
	profile.Token = randomToken()
	profile.UpdatedAt = s.now()
	s.eventLocked("warn", fmt.Sprintf("已轮换输出配置「%s」的订阅 token", profile.Name), "", profile.ID)
	s.persistLocked()
	return *profile, nil
}

func randomID(bytesCount int) string {
	buf := make([]byte, bytesCount)
	if _, err := rand.Read(buf); err != nil {
		panic("crypto/rand unavailable: " + err.Error())
	}
	return hex.EncodeToString(buf)
}

func randomToken() string {
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		panic("crypto/rand unavailable: " + err.Error())
	}
	return base64.RawURLEncoding.EncodeToString(buf)
}
