// Package config loads runtime configuration from environment variables.
package config

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config is the complete runtime configuration. Defaults are chosen for a
// single-user local deployment: bind to loopback and keep data next to the
// working directory.
type Config struct {
	Addr               string
	DataDir            string
	AdminToken         string
	PublicBaseURL      string
	UserAgent          string
	FetchTimeout       time.Duration
	ProbeTimeout       time.Duration
	ProbeConcurrency   int
	ProbeTTL           time.Duration
	ProbeWait          time.Duration
	HealthInterval     time.Duration
	SchedulerInterval  time.Duration
	RefreshConcurrency int
	MaxBodyBytes       int64
	Timezone           string
	Location           *time.Location
	ShutdownTimeout    time.Duration
	OnDemandTimeout    time.Duration
	TrustProxy         bool
}

// Load reads CLASHREV_* variables and validates them.
func Load() (Config, error) {
	loader := &envLoader{}
	cfg := Config{
		Addr:               env("CLASHREV_ADDR", "127.0.0.1:8787"),
		DataDir:            env("CLASHREV_DATA_DIR", "./data"),
		AdminToken:         strings.TrimSpace(os.Getenv("CLASHREV_ADMIN_TOKEN")),
		PublicBaseURL:      strings.TrimRight(strings.TrimSpace(os.Getenv("CLASHREV_PUBLIC_BASE_URL")), "/"),
		UserAgent:          env("CLASHREV_USER_AGENT", "clashrev/1.0"),
		FetchTimeout:       loader.duration("CLASHREV_FETCH_TIMEOUT", 20*time.Second),
		ProbeTimeout:       loader.duration("CLASHREV_PROBE_TIMEOUT", 3*time.Second),
		ProbeConcurrency:   loader.integer("CLASHREV_PROBE_CONCURRENCY", 64),
		ProbeTTL:           loader.duration("CLASHREV_PROBE_TTL", 10*time.Minute),
		ProbeWait:          loader.duration("CLASHREV_PROBE_WAIT", 8*time.Second),
		HealthInterval:     loader.duration("CLASHREV_HEALTH_INTERVAL", 5*time.Minute),
		SchedulerInterval:  loader.duration("CLASHREV_SCHEDULER_INTERVAL", 15*time.Second),
		RefreshConcurrency: loader.integer("CLASHREV_REFRESH_CONCURRENCY", 3),
		MaxBodyBytes:       int64(loader.integer("CLASHREV_MAX_BODY_MB", 20)) << 20,
		Timezone:           env("CLASHREV_TIMEZONE", "Local"),
		ShutdownTimeout:    loader.duration("CLASHREV_SHUTDOWN_TIMEOUT", 10*time.Second),
		OnDemandTimeout:    loader.duration("CLASHREV_ON_DEMAND_TIMEOUT", 10*time.Second),
		TrustProxy:         loader.boolean("CLASHREV_TRUST_PROXY", false),
	}
	if loader.err != nil {
		return Config{}, loader.err
	}

	loc, err := time.LoadLocation(cfg.Timezone)
	if err != nil {
		return Config{}, fmt.Errorf("CLASHREV_TIMEZONE: %w", err)
	}
	cfg.Location = loc

	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// Validate checks constraints that would otherwise fail at runtime.
func (c Config) Validate() error {
	if strings.TrimSpace(c.Addr) == "" {
		return errors.New("CLASHREV_ADDR must not be empty")
	}
	if strings.TrimSpace(c.DataDir) == "" {
		return errors.New("CLASHREV_DATA_DIR must not be empty")
	}
	if c.FetchTimeout <= 0 || c.ProbeTimeout <= 0 || c.ProbeTTL <= 0 || c.ProbeWait <= 0 {
		return errors.New("fetch/probe timeouts and TTL must be positive")
	}
	if c.ProbeConcurrency < 1 || c.ProbeConcurrency > 512 {
		return errors.New("CLASHREV_PROBE_CONCURRENCY must be between 1 and 512")
	}
	if c.RefreshConcurrency < 1 || c.RefreshConcurrency > 32 {
		return errors.New("CLASHREV_REFRESH_CONCURRENCY must be between 1 and 32")
	}
	if c.HealthInterval < 30*time.Second || c.SchedulerInterval < 5*time.Second {
		return errors.New("health/scheduler intervals are too small")
	}
	if c.MaxBodyBytes < 1<<20 || c.MaxBodyBytes > 200<<20 {
		return errors.New("CLASHREV_MAX_BODY_MB must be between 1 and 200")
	}
	if c.ShutdownTimeout <= 0 || c.OnDemandTimeout <= 0 {
		return errors.New("shutdown/on-demand timeouts must be positive")
	}
	if c.PublicBaseURL != "" && !strings.HasPrefix(c.PublicBaseURL, "http://") && !strings.HasPrefix(c.PublicBaseURL, "https://") {
		return errors.New("CLASHREV_PUBLIC_BASE_URL must start with http:// or https://")
	}
	return nil
}

type envLoader struct {
	err error
}

func (l *envLoader) duration(key string, fallback time.Duration) time.Duration {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback
	}
	value, err := time.ParseDuration(raw)
	if err != nil {
		l.setErr(fmt.Errorf("%s=%q is not a valid duration (use e.g. 10s or 5m): %w", key, raw, err))
		return fallback
	}
	return value
}

func (l *envLoader) integer(key string, fallback int) int {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback
	}
	value, err := strconv.Atoi(raw)
	if err != nil {
		l.setErr(fmt.Errorf("%s=%q is not a valid integer: %w", key, raw, err))
		return fallback
	}
	return value
}

func (l *envLoader) boolean(key string, fallback bool) bool {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback
	}
	value, err := strconv.ParseBool(raw)
	if err != nil {
		l.setErr(fmt.Errorf("%s=%q is not a valid boolean: %w", key, raw, err))
		return fallback
	}
	return value
}

func (l *envLoader) setErr(err error) {
	if l.err == nil {
		l.err = err
	}
}

func env(key, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(key)); value != "" {
		return value
	}
	return fallback
}
