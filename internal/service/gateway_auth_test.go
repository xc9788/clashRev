package service

import (
	"sync"
	"testing"
	"time"
)

func quotaGB(value float64) *float64 { return &value }

// newQuotaTestService builds a service with a live gatewayAuth so quota
// accounting can be exercised without starting the public listener.
func newQuotaTestService(t *testing.T) *Service {
	t.Helper()
	env := newTestEnv(t, "")
	svc := env.svc
	svc.gwAuth = &gatewayAuth{svc: svc, kick: make(chan struct{}, 1)}
	t.Cleanup(svc.Close)
	return svc
}

func setQuota(t *testing.T, svc *Service, username string, quota int64) {
	t.Helper()
	svc.mu.Lock()
	user, ok := findProxyUserLocked(svc.state.ProxyUsers, username)
	if !ok {
		svc.mu.Unlock()
		t.Fatalf("user %q not found", username)
	}
	user.QuotaBytes = quota
	svc.gwAuth.applyUser(*user)
	svc.mu.Unlock()
}

func TestGatewayAuthQuotaAccounting(t *testing.T) {
	svc := newQuotaTestService(t)
	if _, err := svc.CreateProxyUser(ProxyUserInput{Username: "alice", Password: "secret"}); err != nil {
		t.Fatalf("create user: %v", err)
	}
	if !svc.ProxyAuthRequired() {
		t.Fatal("auth should be required once a managed user exists")
	}
	setQuota(t, svc, "alice", 10)

	if !svc.gwAuth.AddUsage("alice", 4) {
		t.Fatal("first chunk rejected")
	}
	if !svc.flushUsage(true) {
		t.Fatal("flush should persist the new usage")
	}
	if got := svc.ProxyUsers()[0].UsedBytes; got != 4 {
		t.Fatalf("used = %d, want 4", got)
	}

	if !svc.gwAuth.AddUsage("alice", 4) {
		t.Fatal("second chunk rejected")
	}
	if svc.gwAuth.AddUsage("alice", 3) {
		t.Fatal("over-quota chunk accepted")
	}
	if got := svc.gwAuth.lookup("alice").used.Load(); got != 10 {
		t.Fatalf("live counter = %d, want clamped 10", got)
	}
	select {
	case <-svc.gwAuth.kick:
	default:
		t.Fatal("quota exhaustion should wake the usage loop")
	}

	// The persisted view may still say 8 until the next flush, but the live
	// counter must already reject new connections.
	if _, err := svc.gwAuth.Authenticate("alice", "secret"); err == nil {
		t.Fatal("authenticate accepted an exhausted account")
	}
	svc.flushUsage(true)
	if got := svc.ProxyUsers()[0].UsedBytes; got != 10 {
		t.Fatalf("used after flush = %d, want 10", got)
	}

	if _, err := svc.ResetProxyUsage("alice"); err != nil {
		t.Fatalf("reset usage: %v", err)
	}
	if _, err := svc.gwAuth.Authenticate("alice", "secret"); err != nil {
		t.Fatalf("authenticate after reset: %v", err)
	}
	if !svc.gwAuth.AddUsage("alice", 5) {
		t.Fatal("usage rejected after reset")
	}
	svc.flushUsage(true)
	if got := svc.ProxyUsers()[0].UsedBytes; got != 5 {
		t.Fatalf("used after reset = %d, want 5", got)
	}
}

func TestGatewayAuthQuotaPolicyChanges(t *testing.T) {
	svc := newQuotaTestService(t)
	if _, err := svc.CreateProxyUser(ProxyUserInput{Username: "alice", Password: "secret"}); err != nil {
		t.Fatalf("create user: %v", err)
	}
	if !svc.gwAuth.AddUsage("alice", 100) {
		t.Fatal("usage rejected")
	}

	// Lowering the quota must clamp the live counter, not wait for a flush.
	disabled := false
	if _, err := svc.UpdateProxyUser("alice", ProxyUserInput{Enabled: &disabled, QuotaGB: quotaGB(1)}); err != nil {
		t.Fatalf("update user: %v", err)
	}
	if svc.gwAuth.AddUsage("alice", 1) {
		t.Fatal("disabled account accepted traffic")
	}
	if _, err := svc.gwAuth.Authenticate("alice", "secret"); err == nil {
		t.Fatal("disabled account authenticated")
	}

	enabled := true
	past := time.Now().Add(-time.Hour)
	if _, err := svc.UpdateProxyUser("alice", ProxyUserInput{Enabled: &enabled, QuotaGB: quotaGB(1), ExpiresAt: &past}); err != nil {
		t.Fatalf("update user: %v", err)
	}
	if svc.gwAuth.AddUsage("alice", 1) {
		t.Fatal("expired account accepted traffic")
	}
	if _, err := svc.gwAuth.Authenticate("alice", "secret"); err == nil {
		t.Fatal("expired account authenticated")
	}

	// Deleting the account drops the live counter entirely.
	if err := svc.DeleteProxyUser("alice"); err != nil {
		t.Fatalf("delete user: %v", err)
	}
	if svc.gwAuth.lookup("alice") != nil {
		t.Fatal("counter survived account deletion")
	}
	if svc.gwAuth.AddUsage("alice", 1) {
		t.Fatal("deleted account accepted traffic")
	}
}

func TestGatewayAuthUsageWithoutLock(t *testing.T) {
	svc := newQuotaTestService(t)
	if _, err := svc.CreateProxyUser(ProxyUserInput{Username: "alice", Password: "secret"}); err != nil {
		t.Fatalf("create user: %v", err)
	}
	// Warm the counter so the measurement covers the relay hot path only.
	if !svc.gwAuth.AddUsage("alice", 1) {
		t.Fatal("warm-up usage rejected")
	}
	func() {
		svc.mu.Lock()
		defer svc.mu.Unlock()
		done := make(chan bool, 1)
		go func() { done <- svc.gwAuth.AddUsage("alice", 1) }()
		select {
		case ok := <-done:
			if !ok {
				t.Fatal("usage rejected")
			}
		case <-time.After(2 * time.Second):
			t.Fatal("AddUsage blocked on the service lock; data path is no longer lock-free")
		}
	}()

	if !svc.gwAuth.AddUsage("guest", 1) || !svc.gwAuth.AddUsage("", 1) || !svc.gwAuth.AddUsage(staticProxyUser, 1) {
		t.Fatal("anonymous/static users must not be metered")
	}
}

func TestGatewayAuthConcurrentAccounting(t *testing.T) {
	svc := newQuotaTestService(t)
	if _, err := svc.CreateProxyUser(ProxyUserInput{Username: "alice", Password: "secret"}); err != nil {
		t.Fatalf("create user: %v", err)
	}
	const (
		workers = 8
		chunks  = 2000
		size    = 512
	)
	stop := make(chan struct{})
	var flusher sync.WaitGroup
	flusher.Add(1)
	go func() {
		defer flusher.Done()
		for {
			select {
			case <-stop:
				return
			default:
				svc.flushUsage(false)
			}
		}
	}()

	var writers sync.WaitGroup
	for i := 0; i < workers; i++ {
		writers.Add(1)
		go func() {
			defer writers.Done()
			for j := 0; j < chunks; j++ {
				if !svc.gwAuth.AddUsage("alice", size) {
					t.Error("usage rejected for an unlimited account")
					return
				}
			}
		}()
	}
	writers.Wait()
	close(stop)
	flusher.Wait()
	svc.flushUsage(true)

	want := int64(workers * chunks * size)
	if got := svc.ProxyUsers()[0].UsedBytes; got != want {
		t.Fatalf("used = %d, want %d (lost updates)", got, want)
	}
}

func TestGatewayAuthCountersStartFromPersistedUsage(t *testing.T) {
	svc := newQuotaTestService(t)
	if _, err := svc.CreateProxyUser(ProxyUserInput{Username: "alice", Password: "secret"}); err != nil {
		t.Fatalf("create user: %v", err)
	}
	svc.mu.Lock()
	user, _ := findProxyUserLocked(svc.state.ProxyUsers, "alice")
	user.QuotaBytes = 100
	user.UsedBytes = 90
	svc.mu.Unlock()

	// Simulate a restart: the live counter map is empty and must be seeded from
	// the persisted UsedBytes before the first relayed chunk.
	svc.gwAuth = &gatewayAuth{svc: svc, kick: make(chan struct{}, 1)}

	// The account has 10 bytes left; a chunk that fits still works, anything
	// larger is rejected and clamps the counter at the quota.
	if !svc.gwAuth.AddUsage("alice", 10) {
		t.Fatal("remaining quota rejected")
	}
	if svc.gwAuth.AddUsage("alice", 1) {
		t.Fatal("chunk beyond remaining quota accepted")
	}
	if got := svc.gwAuth.lookup("alice").used.Load(); got != 100 {
		t.Fatalf("counter = %d, want 100", got)
	}
}

func TestGatewayAuthExhaustionForcesPersist(t *testing.T) {
	svc := newQuotaTestService(t)
	if _, err := svc.CreateProxyUser(ProxyUserInput{Username: "alice", Password: "secret"}); err != nil {
		t.Fatalf("create user: %v", err)
	}
	setQuota(t, svc, "alice", 10)
	if !svc.gwAuth.AddUsage("alice", 10) {
		t.Fatal("exact quota rejected")
	}
	// A regular in-memory flush consumes the dirty flag without touching disk.
	if svc.flushUsage(false) {
		t.Fatal("unexpected persist without a forced save")
	}
	if svc.gwAuth.AddUsage("alice", 1) {
		t.Fatal("chunk beyond quota accepted")
	}
	select {
	case <-svc.gwAuth.kick:
	default:
		t.Fatal("quota exhaustion did not wake the usage loop")
	}
	if !svc.flushUsage(true) {
		t.Fatal("exhaustion should force a persist even after a clean flush")
	}
	if got := svc.ProxyUsers()[0].UsedBytes; got != 10 {
		t.Fatalf("used = %d, want 10", got)
	}
}

func TestGatewayAuthUsagePersistedOnClose(t *testing.T) {
	svc := newQuotaTestService(t)
	if _, err := svc.CreateProxyUser(ProxyUserInput{Username: "alice", Password: "secret"}); err != nil {
		t.Fatalf("create user: %v", err)
	}
	if !svc.gwAuth.AddUsage("alice", 2048) {
		t.Fatal("usage rejected")
	}
	svc.Close()
	svc.mu.RLock()
	defer svc.mu.RUnlock()
	user, ok := findProxyUserLocked(svc.state.ProxyUsers, "alice")
	if !ok || user.UsedBytes != 2048 {
		t.Fatalf("usage not flushed on close: %+v", user)
	}
}
