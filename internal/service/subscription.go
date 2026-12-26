package service

import (
	"context"
	"fmt"
	"strings"
	"time"

	"clashrev/internal/builder"
	"clashrev/internal/model"
)

// Subscription is a rendered profile ready to serve.
type Subscription struct {
	Body     []byte
	Profile  model.Profile
	Result   *model.BuildResult
	UserInfo *model.SubscriptionUserInfo
}

// SubscriptionByToken resolves a stable public token and builds the profile.
func (s *Service) SubscriptionByToken(ctx context.Context, token string) (*Subscription, error) {
	token = strings.TrimSpace(token)
	if token == "" {
		return nil, notFound("订阅不存在")
	}
	profile, err := s.profileByToken(token)
	if err != nil {
		return nil, err
	}
	if !profile.Enabled {
		return nil, notFound("订阅不存在")
	}
	return s.buildSubscription(ctx, profile)
}

func (s *Service) profileByToken(token string) (model.Profile, error) {
	state, _ := s.snapshotState()
	for _, profile := range state.Profiles {
		if profile.Token == token {
			return profile, nil
		}
	}
	return model.Profile{}, notFound("订阅不存在")
}

// SubscriptionByID builds a profile for the authenticated admin UI.
func (s *Service) SubscriptionByID(ctx context.Context, id string) (*Subscription, error) {
	profile, err := s.FindProfile(id)
	if err != nil {
		return nil, err
	}
	return s.buildSubscription(ctx, profile)
}

func (s *Service) buildSubscription(ctx context.Context, profile model.Profile) (*Subscription, error) {
	s.triggerOnDemand(ctx, profile)

	collection, err := s.collectProfile(profile)
	if err != nil {
		return nil, err
	}
	if profile.OnlyAlive {
		s.ensureHealth(ctx, collection.Nodes)
		s.applyHealth(collection.Nodes)
	}
	result, err := builder.Build(profile, collection.Nodes, collection.SourceGroups)
	if err != nil {
		return nil, err
	}
	result.Sources = collection.SourceNames
	result.UserInfo = s.subscriptionUserInfo(profile)

	s.mu.Lock()
	if s.findProfileLocked(profile.ID) != nil {
		s.served[profile.ID] = s.now()
	}
	s.mu.Unlock()
	return &Subscription{
		Body:     result.YAML,
		Profile:  profile,
		Result:   result,
		UserInfo: result.UserInfo,
	}, nil
}

func (s *Service) collectProfile(profile model.Profile) (*builder.Collection, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	collection, err := builder.Collect(profile, s.sourceDataLocked(profile))
	if err != nil {
		return nil, invalid("%s", err.Error())
	}
	builder.ApplyHealth(collection.Nodes, s.state.Health)
	return collection, nil
}

func (s *Service) applyHealth(nodes []model.Node) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	builder.ApplyHealth(nodes, s.state.Health)
}

// Preview is the JSON representation used by the profile drawer in the UI.
type Preview struct {
	Profile     ProfileView          `json:"profile"`
	Groups      []model.GroupSummary `json:"groups"`
	Nodes       []model.NodeSummary  `json:"nodes"`
	Warnings    []string             `json:"warnings"`
	Regions     int                  `json:"regions"`
	Total       int                  `json:"total"`
	Alive       int                  `json:"alive"`
	GeneratedAt time.Time            `json:"generated_at"`
}

// PreviewProfile builds a profile and returns summaries without the full YAML.
func (s *Service) PreviewProfile(ctx context.Context, id string) (Preview, error) {
	profile, err := s.FindProfile(id)
	if err != nil {
		return Preview{}, err
	}
	subscription, err := s.buildSubscription(ctx, profile)
	if err != nil {
		return Preview{}, err
	}
	state, snapshots := s.snapshotState()
	sourceByID := make(map[string]model.Source, len(state.Sources))
	for _, source := range state.Sources {
		sourceByID[source.ID] = source
	}
	view := s.profileView(profile, sourceByID, snapshots, state.Health, s.now())
	preview := Preview{
		Profile:     view,
		Groups:      appendEmptyConfiguredGroups(profile, subscription.Result.Groups),
		Warnings:    subscription.Result.Warnings,
		Regions:     subscription.Result.Regions,
		Total:       subscription.Result.NodeCount,
		Alive:       subscription.Result.Alive,
		GeneratedAt: s.now(),
	}
	for _, node := range subscription.Result.Nodes {
		preview.Nodes = append(preview.Nodes, SummarizeNode(node))
	}
	return preview, nil
}

// appendEmptyConfiguredGroups adds preview-only summaries for custom/manual
// groups that produced no output nodes. The subscription YAML intentionally
// omits empty groups (an empty proxy group is invalid or useless), but the
// preview must still show the configured entry so the user can edit or delete
// it instead of it silently disappearing.
func appendEmptyConfiguredGroups(profile model.Profile, groups []model.GroupSummary) []model.GroupSummary {
	out := append([]model.GroupSummary(nil), groups...)
	seen := make(map[string]struct{}, len(groups))
	for _, group := range groups {
		if group.Dimension != "custom" && group.Dimension != "manual" {
			continue
		}
		name := strings.TrimSpace(group.ConfigName)
		if name == "" {
			name = strings.TrimSpace(group.Name)
		}
		seen[name] = struct{}{}
	}
	groupType := strings.ToLower(strings.TrimSpace(profile.GroupType))
	if groupType == "" {
		groupType = model.GroupTypeSelect
	}
	for _, custom := range profile.CustomGroups {
		name := strings.TrimSpace(custom.Name)
		if name == "" {
			continue
		}
		if _, exists := seen[name]; exists {
			continue
		}
		seen[name] = struct{}{}
		out = append(out, model.GroupSummary{
			Name:       name,
			Type:       groupType,
			Dimension:  "custom",
			ConfigName: name,
			Nodes:      []string{},
			Empty:      true,
		})
	}
	for _, manual := range profile.ManualGroups {
		name := strings.TrimSpace(manual.Name)
		if name == "" {
			continue
		}
		if _, exists := seen[name]; exists {
			continue
		}
		seen[name] = struct{}{}
		typ := strings.ToLower(strings.TrimSpace(manual.Type))
		if typ == "" {
			typ = groupType
		}
		out = append(out, model.GroupSummary{
			Name:       name,
			Type:       typ,
			Dimension:  "manual",
			ConfigName: name,
			Nodes:      []string{},
			Empty:      true,
		})
	}
	return out
}

// ConfigYAML returns the generated YAML for admin download/preview.
func (s *Service) ConfigYAML(ctx context.Context, id string) ([]byte, model.Profile, error) {
	profile, err := s.FindProfile(id)
	if err != nil {
		return nil, model.Profile{}, err
	}
	subscription, err := s.buildSubscription(ctx, profile)
	if err != nil {
		return nil, model.Profile{}, err
	}
	return subscription.Body, subscription.Profile, nil
}

// SummarizeNode converts a model.Node into the API-safe projection.
func SummarizeNode(node model.Node) model.NodeSummary {
	typ, _ := node.Proxy["type"].(string)
	server, _ := node.Proxy["server"].(string)
	port, _ := node.Proxy["port"].(int)
	summary := model.NodeSummary{
		Name:        node.Name,
		SourceID:    node.SourceID,
		SourceName:  node.SourceName,
		Fingerprint: node.Fingerprint,
		Type:        typ,
		Server:      server,
		Port:        port,
		Country:     node.Country,
		Alive:       node.Health.Alive,
		Unverified:  node.Health.Unverified,
		Method:      node.Health.Method,
		LatencyMS:   node.Health.LatencyMS,
		CheckedAt:   node.Health.CheckedAt,
		Error:       node.Health.Error,
	}
	applyNodeQuality(&summary, node.Health)
	return summary
}

// RefreshProfile refreshes every upstream source used by a profile, then runs
// a health check. It returns the number of sources refreshed.
func (s *Service) RefreshProfile(ctx context.Context, id string) (int, error) {
	profile, err := s.FindProfile(id)
	if err != nil {
		return 0, err
	}
	refreshed := 0
	for _, sourceID := range profile.SourceIDs {
		source, err := s.FindSource(sourceID)
		if err != nil || !source.Enabled || source.IsFile() {
			continue
		}
		if _, err := s.RefreshSource(ctx, sourceID, true); err != nil {
			s.log.Warn("刷新输出配置的订阅源失败", "profile_id", id, "source_id", sourceID, "error", err)
			continue
		}
		refreshed++
	}
	if collection, err := s.collectProfile(profile); err == nil {
		s.ensureHealth(ctx, collection.Nodes)
	}
	return refreshed, nil
}

// FormatUserInfo renders the subscription-userinfo response header.
func FormatUserInfo(info *model.SubscriptionUserInfo) string {
	if info == nil {
		return ""
	}
	parts := make([]string, 0, 4)
	parts = append(parts, fmt.Sprintf("upload=%d", info.Upload))
	parts = append(parts, fmt.Sprintf("download=%d", info.Download))
	parts = append(parts, fmt.Sprintf("total=%d", info.Total))
	if info.Expire > 0 {
		parts = append(parts, fmt.Sprintf("expire=%d", info.Expire))
	}
	return strings.Join(parts, "; ")
}
