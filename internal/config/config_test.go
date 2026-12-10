package config

import (
	"strings"
	"testing"
	"time"
)

func TestLoadRejectsMalformedValues(t *testing.T) {
	cases := []struct {
		key   string
		value string
	}{
		{"CLASHREV_FETCH_TIMEOUT", "10"},
		{"CLASHREV_PROBE_CONCURRENCY", "abc"},
		{"CLASHREV_TRUST_PROXY", "maybe"},
	}
	for _, test := range cases {
		t.Run(test.key, func(t *testing.T) {
			t.Setenv(test.key, test.value)
			_, err := Load()
			if err == nil || !strings.Contains(err.Error(), test.key) {
				t.Fatalf("Load error=%v, want mention of %s", err, test.key)
			}
		})
	}
}

func TestValidate(t *testing.T) {
	cfg := Config{
		Addr: "127.0.0.1:8787", DataDir: "./data", FetchTimeout: time.Second,
		ProbeTimeout: time.Second, ProbeConcurrency: 8, ProbeTTL: time.Minute,
		ProbeWait: time.Second, HealthInterval: time.Minute, SchedulerInterval: 15 * time.Second,
		RefreshConcurrency: 3, MaxBodyBytes: 1 << 20, ShutdownTimeout: time.Second,
		OnDemandTimeout: time.Second, Location: time.Local,
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	cfg.PublicBaseURL = "ftp://example.com"
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected public URL error")
	}
	cfg.PublicBaseURL = ""
	cfg.ProbeConcurrency = 0
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected concurrency error")
	}
}
