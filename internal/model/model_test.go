package model

import (
	"testing"
	"time"
)

func healthAt(at time.Time, alive bool, latency int64) Health {
	checked := at
	return Health{Alive: alive, LatencyMS: latency, CheckedAt: &checked}
}

func TestHealthRecordAndQuality(t *testing.T) {
	now := time.Now().Add(-time.Hour)
	var health Health
	for index, latency := range []int64{100, 120, 0, 80} {
		at := now.Add(time.Duration(index) * time.Minute)
		next := healthAt(at, index != 2, latency)
		next.Samples = health.Samples
		next.Checks = health.Checks
		next.Successes = health.Successes
		next.TotalLatencyMS = health.TotalLatencyMS
		next.LastSuccessAt = health.LastSuccessAt
		next.Record()
		health = next
	}
	if health.Checks != 4 || health.Successes != 3 {
		t.Fatalf("checks=%d successes=%d", health.Checks, health.Successes)
	}
	if health.SuccessRate() != 0.75 {
		t.Fatalf("success rate=%v", health.SuccessRate())
	}
	if len(health.Samples) != 4 {
		t.Fatalf("samples=%d", len(health.Samples))
	}
	if p50 := health.P50LatencyMS(); p50 != 100 {
		t.Fatalf("p50=%d", p50)
	}
	if p95 := health.P95LatencyMS(); p95 != 120 {
		t.Fatalf("p95=%d", p95)
	}
	if health.ConsecutiveFailures() != 0 {
		t.Fatalf("consecutive failures=%d", health.ConsecutiveFailures())
	}
	if health.SmartScore() <= 0 {
		t.Fatalf("smart score=%d", health.SmartScore())
	}
}

func TestHealthSampleLimit(t *testing.T) {
	now := time.Now()
	health := Health{}
	for index := 0; index < HealthSampleLimit+5; index++ {
		checked := now.Add(time.Duration(index) * time.Minute)
		health.CheckedAt = &checked
		health.Alive = true
		health.LatencyMS = int64(10 + index)
		health.Record()
	}
	if len(health.Samples) != HealthSampleLimit {
		t.Fatalf("samples=%d, want %d", len(health.Samples), HealthSampleLimit)
	}
}

func TestSmartScorePrefersStableNode(t *testing.T) {
	now := time.Now()
	stable := Health{}
	for index := 0; index < 8; index++ {
		checked := now.Add(time.Duration(index) * time.Minute)
		stable.CheckedAt = &checked
		stable.Alive = true
		stable.LatencyMS = 80
		stable.Record()
	}
	flapping := Health{}
	for index := 0; index < 8; index++ {
		checked := now.Add(time.Duration(index) * time.Minute)
		flapping.CheckedAt = &checked
		flapping.Alive = index%2 == 0
		flapping.LatencyMS = 40
		flapping.Record()
	}
	if stable.SmartScore() >= flapping.SmartScore() {
		t.Fatalf("stable score=%d flapping score=%d", stable.SmartScore(), flapping.SmartScore())
	}
}

func TestNodeRecordAliveDays(t *testing.T) {
	first := time.Now().Add(-72 * time.Hour)
	lastAlive := time.Now().Add(-24 * time.Hour)
	disappeared := time.Now()
	record := NodeRecord{FirstSeen: first, LastAliveAt: &lastAlive, DisappearedAt: &disappeared}
	if days := record.AliveDays(time.Now()); days != 2 {
		t.Fatalf("alive days=%d", days)
	}
}

func TestGatewaySettingsBlockQUICDefault(t *testing.T) {
	// States persisted before the option existed carry nil: QUIC stays enabled
	// because the builder compensates through UDP-capable nodes instead.
	var legacy GatewaySettings
	if legacy.BlockQUICEnabled() {
		t.Fatal("legacy state must keep QUIC enabled")
	}
	disabled := false
	if (GatewaySettings{BlockQUIC: &disabled}).BlockQUICEnabled() {
		t.Fatal("explicit false must keep QUIC enabled")
	}
	enabled := true
	if !(GatewaySettings{BlockQUIC: &enabled}).BlockQUICEnabled() {
		t.Fatal("explicit true must keep QUIC rejected")
	}
}
