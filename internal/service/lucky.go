package service

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"sort"
	"strings"
	"time"

	"clashrev/internal/builder"
	"clashrev/internal/model"
)

// LuckyNode is the daily lucky-node metadata returned to the admin UI.
type LuckyNode struct {
	Date        string            `json:"date"`
	ProfileID   string            `json:"profile_id"`
	ProfileName string            `json:"profile_name"`
	Node        model.NodeSummary `json:"node"`
	Candidates  int               `json:"candidates"`
	LuckyPath   string            `json:"lucky_path"`
	GeneratedAt time.Time         `json:"generated_at"`
}

// LuckyNodeForProfile picks today's deterministic lucky node for a profile.
func (s *Service) LuckyNodeForProfile(ctx context.Context, id string) (LuckyNode, error) {
	profile, err := s.FindProfile(id)
	if err != nil {
		return LuckyNode{}, err
	}
	subscription, err := s.buildSubscription(ctx, profile)
	if err != nil {
		return LuckyNode{}, err
	}
	_, lucky, err := s.buildLuckySubscription(profile, subscription)
	if err != nil {
		return LuckyNode{}, err
	}
	return lucky, nil
}

// LuckySubscriptionByToken returns the one-node daily subscription for a
// public profile token. The selection is stable for the whole local day.
func (s *Service) LuckySubscriptionByToken(ctx context.Context, token string) (*Subscription, LuckyNode, error) {
	token = strings.TrimSpace(token)
	if token == "" {
		return nil, LuckyNode{}, notFound("订阅不存在")
	}
	profile, err := s.profileByToken(token)
	if err != nil {
		return nil, LuckyNode{}, err
	}
	if !profile.Enabled {
		return nil, LuckyNode{}, notFound("订阅不存在")
	}
	subscription, err := s.buildSubscription(ctx, profile)
	if err != nil {
		return nil, LuckyNode{}, err
	}
	return s.buildLuckySubscription(profile, subscription)
}

func (s *Service) buildLuckySubscription(profile model.Profile, subscription *Subscription) (*Subscription, LuckyNode, error) {
	date := s.now().In(s.localLocation()).Format("2006-01-02")
	candidates := make([]model.Node, 0, len(subscription.Result.Nodes))
	for _, node := range subscription.Result.Nodes {
		if node.Health.Alive {
			candidates = append(candidates, node)
		}
	}
	if len(candidates) == 0 {
		return nil, LuckyNode{}, invalid("当前没有可用节点，无法抽取今日幸运节点")
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		return candidates[i].Name < candidates[j].Name
	})
	seed := sha256.Sum256([]byte(profile.ID + "|" + profile.Token + "|" + date))
	index := int(binary.BigEndian.Uint64(seed[:8]) % uint64(len(candidates)))
	chosen := candidates[index]

	luckyProfile := profile
	luckyProfile.Name = profile.Name + " · 今日幸运"
	luckyProfile.GroupBy = []string{}
	luckyProfile.GroupMode = model.GroupGlobal
	luckyProfile.GroupType = model.GroupTypeSelect
	luckyProfile.CustomGroups = nil
	luckyProfile.ManualGroups = nil
	luckyProfile.Sort = model.SortLatency
	luckyProfile.OnlyAlive = true
	luckyProfile.AllowUnverified = false
	// The one-node auto group is the actual exit; the main selector stays at
	// its safe local-network default, so route MATCH straight to auto.
	luckyProfile.Rules = []string{"MATCH,♻️ 自动选择"}

	built, err := builder.Build(luckyProfile, []model.Node{chosen})
	if err != nil {
		return nil, LuckyNode{}, err
	}
	luckySubscription := &Subscription{
		Body:     built.YAML,
		Profile:  luckyProfile,
		Result:   built,
		UserInfo: subscription.UserInfo,
	}
	meta := LuckyNode{
		Date:        date,
		ProfileID:   profile.ID,
		ProfileName: profile.Name,
		Node:        SummarizeNode(chosen),
		Candidates:  len(candidates),
		LuckyPath:   "/sub/" + profile.Token + "/lucky",
		GeneratedAt: s.now(),
	}
	return luckySubscription, meta, nil
}

func (s *Service) localLocation() *time.Location {
	if s.cfg.Location != nil {
		return s.cfg.Location
	}
	return time.Local
}
