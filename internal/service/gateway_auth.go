package service

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"clashrev/internal/model"
)

const staticProxyUser = "__static__"

// usagePersistInterval is how often quota counters are folded into the
// persisted state. The relay goroutines only touch atomics; a background loop
// owns the Service.mu write and the periodic fsync, so forwarding never waits
// on the control plane (or on disk) for per-chunk accounting.
const usagePersistInterval = 5 * time.Second

// quotaCounter is the data-path view of one managed proxy account. Every field
// is atomic so AddUsage never takes Service.mu.
type quotaCounter struct {
	used    atomic.Int64
	quota   atomic.Int64 // 0 means unlimited
	enabled atomic.Bool
	expires atomic.Int64 // UnixNano; 0 means no expiry
	dirty   atomic.Bool  // byte count changed since the last flush
}

// gatewayAuth adapts the persisted user list to the gateway Authenticator.
// Authentication still reads the state under Service.mu once per connection;
// per-chunk quota accounting stays lock-free.
type gatewayAuth struct {
	svc   *Service
	usage sync.Map // username -> *quotaCounter
	// kick wakes the usage loop so an exhausted quota is persisted promptly
	// instead of waiting for the next tick. Sends are always non-blocking.
	kick chan struct{}
	// needsSave is set when an exhausted quota must reach disk promptly, even
	// if a previous in-memory flush already consumed the dirty flag.
	needsSave atomic.Bool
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
		// The persisted UsedBytes can lag by up to usagePersistInterval; the
		// live counter is authoritative for the quota decision.
		if counter := a.counterFor(user); counter.quota.Load() > 0 && counter.used.Load() >= counter.quota.Load() {
			return "", errors.New("流量配额已用完")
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

// AddUsage records relayed bytes for one account. It is called from the data
// path for every relayed chunk and therefore only touches atomics: no
// Service.mu, no disk, no allocation once the account counter exists.
func (a *gatewayAuth) AddUsage(username string, bytes int64) bool {
	if username == "" || username == "guest" || username == staticProxyUser {
		return true
	}
	counter := a.counter(username)
	if counter == nil {
		// The account disappeared (deleted) while the connection was live.
		return false
	}
	if !counter.enabled.Load() {
		return false
	}
	if expires := counter.expires.Load(); expires != 0 && time.Now().UnixNano() > expires {
		return false
	}
	quota := counter.quota.Load()
	used := counter.used.Add(bytes)
	if quota > 0 && used > quota {
		counter.used.Store(quota)
		counter.dirty.Store(true)
		a.kickFlush()
		return false
	}
	counter.dirty.Store(true)
	return true
}

func (a *gatewayAuth) kickFlush() {
	a.needsSave.Store(true)
	select {
	case a.kick <- struct{}{}:
	default:
	}
}

// counterFor returns the live counter for an account, creating it from the
// persisted snapshot on first use.
func (a *gatewayAuth) counterFor(user model.ProxyUser) *quotaCounter {
	if existing, ok := a.usage.Load(user.Username); ok {
		return existing.(*quotaCounter)
	}
	counter := &quotaCounter{}
	counter.used.Store(user.UsedBytes)
	counter.quota.Store(user.QuotaBytes)
	counter.enabled.Store(user.Enabled)
	if user.ExpiresAt != nil {
		counter.expires.Store(user.ExpiresAt.UnixNano())
	}
	actual, _ := a.usage.LoadOrStore(user.Username, counter)
	return actual.(*quotaCounter)
}

func (a *gatewayAuth) lookup(username string) *quotaCounter {
	if existing, ok := a.usage.Load(username); ok {
		return existing.(*quotaCounter)
	}
	return nil
}

// counter is the slow path used only until the account has a live counter.
func (a *gatewayAuth) counter(username string) *quotaCounter {
	if counter := a.lookup(username); counter != nil {
		return counter
	}
	a.svc.mu.RLock()
	pointer, ok := findProxyUserLocked(a.svc.state.ProxyUsers, username)
	var user model.ProxyUser
	if ok {
		user = *pointer
	}
	a.svc.mu.RUnlock()
	if !ok {
		return nil
	}
	counter := a.counterFor(user)
	// An account delete may have raced with the snapshot above; never leave a
	// counter behind for an account that no longer exists.
	a.svc.mu.RLock()
	_, alive := findProxyUserLocked(a.svc.state.ProxyUsers, username)
	a.svc.mu.RUnlock()
	if !alive {
		a.removeUser(username)
		return nil
	}
	return counter
}

// applyUser refreshes the policy fields of an account counter. The caller must
// either hold Service.mu for writing or run before the gateway starts serving.
func (a *gatewayAuth) applyUser(user model.ProxyUser) {
	counter := a.counterFor(user)
	counter.quota.Store(user.QuotaBytes)
	counter.enabled.Store(user.Enabled)
	if user.ExpiresAt != nil {
		counter.expires.Store(user.ExpiresAt.UnixNano())
	} else {
		counter.expires.Store(0)
	}
	if user.QuotaBytes > 0 && counter.used.Load() > user.QuotaBytes {
		counter.used.Store(user.QuotaBytes)
	}
	counter.dirty.Store(true)
}

// removeUser drops the live counter of a deleted account.
func (a *gatewayAuth) removeUser(username string) {
	a.usage.Delete(username)
}

// resetUsage clears the live counter when an admin resets usage.
func (a *gatewayAuth) resetUsage(username string) {
	if counter := a.lookup(username); counter != nil {
		counter.used.Store(0)
		counter.dirty.Store(true)
	}
}

// applyUsageLocked copies dirty live counters into the persisted state. It
// returns true when at least one account was updated. The caller must hold
// Service.mu for writing.
func (a *gatewayAuth) applyUsageLocked() bool {
	updated := false
	a.usage.Range(func(key, value any) bool {
		counter := value.(*quotaCounter)
		if !counter.dirty.Swap(false) {
			return true
		}
		user, ok := findProxyUserLocked(a.svc.state.ProxyUsers, key.(string))
		if !ok {
			return true
		}
		used := counter.used.Load()
		if user.QuotaBytes > 0 && used > user.QuotaBytes {
			used = user.QuotaBytes
			counter.used.Store(used)
		}
		if user.UsedBytes == used {
			return true
		}
		user.UsedBytes = used
		updated = true
		return true
	})
	return updated
}

// flushUsage folds live counters into the in-memory state and, when persist is
// true, writes the state once. It returns true only when a persist happened.
func (s *Service) flushUsage(persist bool) bool {
	if s.gwAuth == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	updated := s.gwAuth.applyUsageLocked()
	forced := false
	if persist {
		forced = s.gwAuth.needsSave.Swap(false)
	}
	if !updated && !forced {
		return false
	}
	if !persist {
		return false
	}
	s.persistLocked()
	return true
}

// usageLoop keeps the persisted quota counters close to the live values without
// putting any of that work on the relay path.
func (s *Service) usageLoop(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	lastSave := s.now()
	for {
		select {
		case <-ctx.Done():
			s.flushUsage(true)
			return
		case <-ticker.C:
			if s.flushUsage(time.Since(lastSave) >= usagePersistInterval) {
				lastSave = time.Now()
			}
		case <-s.gwAuth.kick:
			if s.flushUsage(true) {
				lastSave = time.Now()
			}
		}
	}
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
