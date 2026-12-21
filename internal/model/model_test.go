package model

import (
	"encoding/json"
	"math"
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

func TestHealthRecordPersistsAttemptAndTLSFailures(t *testing.T) {
	now := time.Now()
	checked := now.Add(-time.Minute)
	health := Health{
		Alive:       true,
		LatencyMS:   80,
		Method:      "mihomo",
		CheckedAt:   &checked,
		Attempts:    3,
		Failures:    1,
		TLSProbe:    true,
		TLSFailures: 1,
	}
	health.Record()
	if health.Checks != 1 || health.Successes != 1 {
		t.Fatalf("checks=%d successes=%d", health.Checks, health.Successes)
	}
	if health.ProbeAttempts != 3 || health.ProbeFailures != 1 ||
		health.TLSProbeAttempts != 3 || health.TLSHandshakeFailures != 1 {
		t.Fatalf("cumulative counters=%#v", health)
	}
	if len(health.Samples) != 1 {
		t.Fatalf("samples=%d", len(health.Samples))
	}
	sample := health.Samples[0]
	if !sample.Alive || sample.Attempts != 3 || sample.Failures != 1 ||
		!sample.TLSProbe || sample.TLSFailures != 1 {
		t.Fatalf("sample=%#v", sample)
	}
	if got := health.RecentFailureRate(); math.Abs(got-1.0/3.0) > 1e-9 {
		t.Fatalf("recent failure rate=%v", got)
	}
	if got := health.RecentTLSFailureRate(); math.Abs(got-1.0/3.0) > 1e-9 {
		t.Fatalf("recent TLS failure rate=%v", got)
	}

	// A clean round must keep the old failure visible in the history and in
	// the cumulative counters.
	next := now
	health.CheckedAt = &next
	health.Attempts = 3
	health.Failures = 0
	health.TLSProbe = true
	health.TLSFailures = 0
	health.Record()
	if health.Checks != 2 || health.Successes != 2 {
		t.Fatalf("checks=%d successes=%d", health.Checks, health.Successes)
	}
	if health.ProbeAttempts != 6 || health.ProbeFailures != 1 ||
		health.TLSProbeAttempts != 6 || health.TLSHandshakeFailures != 1 {
		t.Fatalf("cumulative counters after clean round=%#v", health)
	}
	if got := health.RecentFailureRate(); math.Abs(got-1.0/6.0) > 1e-9 {
		t.Fatalf("recent failure rate after clean round=%v", got)
	}

	raw, err := json.Marshal(health)
	if err != nil {
		t.Fatal(err)
	}
	var decoded Health
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.ProbeAttempts != 6 || decoded.ProbeFailures != 1 ||
		decoded.TLSProbeAttempts != 6 || decoded.TLSHandshakeFailures != 1 {
		t.Fatalf("decoded counters=%#v", decoded)
	}
	if len(decoded.Samples) != 2 || decoded.Samples[0].Attempts != 3 ||
		decoded.Samples[0].Failures != 1 || decoded.Samples[0].TLSFailures != 1 {
		t.Fatalf("decoded samples=%#v", decoded.Samples)
	}
}

func TestHealthLegacyStateZeroValueCompatible(t *testing.T) {
	checked := time.Now().Add(-time.Minute)
	legacy := Health{
		Alive:     false,
		LatencyMS: 0,
		CheckedAt: &checked,
		Checks:    1,
		Successes: 0,
		Samples: []HealthSample{{
			At:        checked,
			Alive:     false,
			LatencyMS: 0,
		}},
	}
	if legacy.RecentFailureRate() <= 0 || legacy.RecentTLSFailureRate() != 0 {
		t.Fatalf("legacy rates failure=%v tls=%v", legacy.RecentFailureRate(), legacy.RecentTLSFailureRate())
	}
	if legacy.LifetimeFailureRate() <= 0 || legacy.LifetimeTLSFailureRate() != 0 {
		t.Fatalf("legacy lifetime rates failure=%v tls=%v", legacy.LifetimeFailureRate(), legacy.LifetimeTLSFailureRate())
	}
	score := legacy.SmartScore()
	if score <= 0 || score >= 1<<40 {
		t.Fatalf("legacy smart score=%d", score)
	}
	// Recording a legacy record still stores an explicit one-attempt sample.
	legacy.Alive = true
	legacy.LatencyMS = 50
	legacy.Record()
	if len(legacy.Samples) != 2 || legacy.Samples[1].Attempts != 1 || legacy.Samples[1].Failures != 0 {
		t.Fatalf("legacy recorded sample=%#v", legacy.Samples)
	}
}

func TestSmartScorePenalizesIntermittentTLSFailure(t *testing.T) {
	now := time.Now().Add(-8 * time.Minute)
	build := func(latency int64, failedOnce bool) Health {
		var health Health
		for index := 0; index < 8; index++ {
			checked := now.Add(time.Duration(index) * time.Minute)
			health.CheckedAt = &checked
			health.Alive = true
			health.LatencyMS = latency
			health.Attempts = 3
			health.Failures = 0
			health.TLSProbe = true
			health.TLSFailures = 0
			if failedOnce && index == 7 {
				// One lost TLS handshake out of 24 attempts (~4.2%).
				health.Failures = 1
				health.TLSFailures = 1
			}
			health.Record()
		}
		return health
	}
	stable := build(80, false)
	unstable := build(40, true)
	if stable.SmartScore() >= unstable.SmartScore() {
		t.Fatalf("stable score=%d unstable score=%d", stable.SmartScore(), unstable.SmartScore())
	}
	// The 40ms lower latency must not compensate for the handshake loss;
	// the failure penalty alone should exceed 200 points.
	if penalty := unstable.SmartScore() - 40; penalty < 200 {
		t.Fatalf("intermittent TLS failure penalty too small: score=%d", unstable.SmartScore())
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
