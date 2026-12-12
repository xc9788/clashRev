package service

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"clashrev/internal/model"
)

var proxyUsernamePattern = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)

// ProxyUserInput is the admin API payload for a LAN proxy account.
type ProxyUserInput struct {
	Username  string     `json:"username"`
	Password  string     `json:"password,omitempty"`
	Enabled   *bool      `json:"enabled,omitempty"`
	QuotaGB   *float64   `json:"quota_gb,omitempty"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
}

// ProxyUserView is the secret-free representation returned by the API.
type ProxyUserView struct {
	Username       string     `json:"username"`
	Enabled        bool       `json:"enabled"`
	QuotaBytes     int64      `json:"quota_bytes"`
	UsedBytes      int64      `json:"used_bytes"`
	RemainingBytes int64      `json:"remaining_bytes"`
	ExpiresAt      *time.Time `json:"expires_at,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
}

func proxyUserView(user model.ProxyUser) ProxyUserView {
	remaining := int64(-1)
	if user.QuotaBytes > 0 {
		remaining = user.QuotaBytes - user.UsedBytes
		if remaining < 0 {
			remaining = 0
		}
	}
	return ProxyUserView{
		Username:       user.Username,
		Enabled:        user.Enabled,
		QuotaBytes:     user.QuotaBytes,
		UsedBytes:      user.UsedBytes,
		RemainingBytes: remaining,
		ExpiresAt:      user.ExpiresAt,
		CreatedAt:      user.CreatedAt,
		UpdatedAt:      user.UpdatedAt,
	}
}

// ProxyUsers lists managed proxy accounts.
func (s *Service) ProxyUsers() []ProxyUserView {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]ProxyUserView, 0, len(s.state.ProxyUsers))
	for _, user := range s.state.ProxyUsers {
		out = append(out, proxyUserView(user))
	}
	return out
}

// CreateProxyUser creates an account and applies it immediately to new proxy
// connections.
func (s *Service) CreateProxyUser(input ProxyUserInput) (ProxyUserView, error) {
	username := strings.TrimSpace(input.Username)
	if !proxyUsernamePattern.MatchString(username) {
		return ProxyUserView{}, invalid("用户名只能包含字母、数字、下划线、点或短横线，长度 1-64")
	}
	if strings.TrimSpace(input.Password) == "" {
		return ProxyUserView{}, invalid("密码不能为空")
	}
	quota, err := quotaBytes(input.QuotaGB)
	if err != nil {
		return ProxyUserView{}, err
	}
	now := s.now()
	user := model.ProxyUser{
		Username:   username,
		Salt:       randomID(16),
		Enabled:    true,
		QuotaBytes: quota,
		ExpiresAt:  input.ExpiresAt,
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	if input.Enabled != nil {
		user.Enabled = *input.Enabled
	}
	user.PasswordHash = hashPassword(user.Salt, input.Password)

	s.mu.Lock()
	if _, exists := findProxyUserLocked(s.state.ProxyUsers, username); exists {
		s.mu.Unlock()
		return ProxyUserView{}, conflict("用户名已存在")
	}
	s.state.ProxyUsers = append(s.state.ProxyUsers, user)
	if s.gwAuth != nil {
		// Drop any counter orphaned by a previous account with the same name so
		// the new account starts from zero usage.
		s.gwAuth.removeUser(username)
		s.gwAuth.applyUser(user)
	}
	s.eventLocked("info", fmt.Sprintf("已添加代理用户「%s」", username), "", "")
	s.persistLocked()
	s.mu.Unlock()
	s.dropProxyConnections()
	return proxyUserView(user), nil
}

// UpdateProxyUser updates password, quota, enabled state or expiry. Empty
// password leaves the old password unchanged.
func (s *Service) UpdateProxyUser(username string, input ProxyUserInput) (ProxyUserView, error) {
	quota, err := quotaBytes(input.QuotaGB)
	if err != nil {
		return ProxyUserView{}, err
	}
	s.mu.Lock()
	user, exists := findProxyUserLocked(s.state.ProxyUsers, username)
	if !exists {
		s.mu.Unlock()
		return ProxyUserView{}, notFound("代理用户不存在")
	}
	if strings.TrimSpace(input.Password) != "" {
		user.Salt = randomID(16)
		user.PasswordHash = hashPassword(user.Salt, input.Password)
	}
	if input.QuotaGB != nil {
		user.QuotaBytes = quota
		if quota > 0 && user.UsedBytes > quota {
			user.UsedBytes = quota
		}
	}
	if input.Enabled != nil {
		user.Enabled = *input.Enabled
	}
	user.ExpiresAt = input.ExpiresAt
	user.UpdatedAt = s.now()
	if s.gwAuth != nil {
		s.gwAuth.applyUser(*user)
	}
	view := proxyUserView(*user)
	s.eventLocked("info", fmt.Sprintf("已更新代理用户「%s」", username), "", "")
	s.persistLocked()
	s.mu.Unlock()
	s.dropProxyConnections()
	return view, nil
}

// DeleteProxyUser removes an account.
func (s *Service) DeleteProxyUser(username string) error {
	s.mu.Lock()
	user, exists := findProxyUserLocked(s.state.ProxyUsers, username)
	if !exists {
		s.mu.Unlock()
		return notFound("代理用户不存在")
	}
	for i := range s.state.ProxyUsers {
		if s.state.ProxyUsers[i].Username == username {
			s.state.ProxyUsers = append(s.state.ProxyUsers[:i], s.state.ProxyUsers[i+1:]...)
			break
		}
	}
	if s.gwAuth != nil {
		s.gwAuth.removeUser(username)
	}
	s.eventLocked("warn", fmt.Sprintf("已删除代理用户「%s」", user.Username), "", "")
	s.persistLocked()
	s.mu.Unlock()
	s.dropProxyConnections()
	return nil
}

// ResetProxyUsage clears the traffic counter for one account.
func (s *Service) ResetProxyUsage(username string) (ProxyUserView, error) {
	s.mu.Lock()
	user, exists := findProxyUserLocked(s.state.ProxyUsers, username)
	if !exists {
		s.mu.Unlock()
		return ProxyUserView{}, notFound("代理用户不存在")
	}
	user.UsedBytes = 0
	user.UpdatedAt = s.now()
	if s.gwAuth != nil {
		s.gwAuth.resetUsage(username)
	}
	view := proxyUserView(*user)
	s.persistLocked()
	s.mu.Unlock()
	s.dropProxyConnections()
	return view, nil
}

func quotaBytes(gb *float64) (int64, error) {
	if gb == nil {
		return 0, nil
	}
	if *gb < 0 {
		return 0, invalid("流量配额不能为负数")
	}
	if *gb > 1e6 {
		return 0, invalid("流量配额过大")
	}
	return int64(*gb * (1 << 30)), nil
}
