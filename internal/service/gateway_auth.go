package service

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"clashrev/internal/model"
)

const staticProxyUser = "__static__"

// gatewayAuth adapts the persisted user list to the gateway Authenticator.
// It is intentionally lock-light on the data path: AddUsage is called for
// every relayed chunk and only persists state periodically.
type gatewayAuth struct {
	svc *Service
}

func (a *gatewayAuth) Required() bool {
	s := a.svc
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.state.ProxyUsers) > 0 || strings.TrimSpace(s.cfg.CoreAuth) != ""
}

func (a *gatewayAuth) Authenticate(username, password string) (string, error) {
	s := a.svc
	s.mu.RLock()
	userPtr, ok := findProxyUserLocked(s.state.ProxyUsers, username)
	var user model.ProxyUser
	if ok {
		user = *userPtr
	}
	static := staticCredentials(s.cfg.CoreAuth)
	s.mu.RUnlock()
	if ok {
		if !user.Enabled {
			return "", errors.New("账号已停用")
		}
		if user.ExpiresAt != nil && time.Now().After(*user.ExpiresAt) {
			return "", errors.New("账号已过期")
		}
		if user.QuotaBytes > 0 && user.UsedBytes >= user.QuotaBytes {
			return "", errors.New("流量配额已用完")
		}
		if !checkPassword(user, password) {
			return "", errors.New("用户名或密码错误")
		}
		return user.Username, nil
	}
	for _, pair := range static {
		if pair.username == username && subtle.ConstantTimeCompare([]byte(pair.password), []byte(password)) == 1 {
			return staticProxyUser, nil
		}
	}
	if len(static) == 0 {
		s.mu.RLock()
		empty := len(s.state.ProxyUsers) == 0
		s.mu.RUnlock()
		if empty {
			return "guest", nil
		}
	}
	return "", errors.New("用户名或密码错误")
}

func (a *gatewayAuth) AddUsage(username string, bytes int64) bool {
	if username == "" || username == "guest" || username == staticProxyUser {
		return true
	}
	s := a.svc
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	user, ok := findProxyUserLocked(s.state.ProxyUsers, username)
	if !ok || !user.Enabled {
		return false
	}
	if user.ExpiresAt != nil && now.After(*user.ExpiresAt) {
		return false
	}
	if user.QuotaBytes > 0 && user.UsedBytes+bytes > user.QuotaBytes {
		user.UsedBytes = user.QuotaBytes
		s.usageDirty = true
		s.persistLocked()
		s.usageDirty = false
		s.lastUsageSave = now
		return false
	}
	user.UsedBytes += bytes
	s.usageDirty = true
	if now.Sub(s.lastUsageSave) >= 5*time.Second {
		s.persistLocked()
		s.usageDirty = false
		s.lastUsageSave = now
	}
	return true
}

func (s *Service) ProxyAuthRequired() bool {
	if s.gwAuth == nil {
		return false
	}
	return s.gwAuth.Required()
}

func (s *Service) ProxyUserCount() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.state.ProxyUsers)
}

func findProxyUserLocked(users []model.ProxyUser, username string) (*model.ProxyUser, bool) {
	for i := range users {
		if users[i].Username == username {
			return &users[i], true
		}
	}
	return nil, false
}

type staticCredential struct {
	username string
	password string
}

func staticCredentials(raw string) []staticCredential {
	var out []staticCredential
	for _, item := range strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == '\n' || r == ';' }) {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		username, password, ok := strings.Cut(item, ":")
		if ok && username != "" {
			out = append(out, staticCredential{username: username, password: password})
		}
	}
	return out
}

func hashPassword(salt, password string) string {
	sum := sha256.Sum256([]byte(salt + password))
	return hex.EncodeToString(sum[:])
}

func checkPassword(user model.ProxyUser, password string) bool {
	actual := hashPassword(user.Salt, password)
	return subtle.ConstantTimeCompare([]byte(actual), []byte(user.PasswordHash)) == 1
}
