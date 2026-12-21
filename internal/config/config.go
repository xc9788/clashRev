// Package config loads runtime configuration from environment variables.
package config

import (
	"errors"
	"fmt"
	"net"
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

	// Embedded mihomo core. The core is used both as a real protocol prober
	// and, when a profile is available, as a local mixed proxy.
	CoreEnabled        bool
	CoreMixedPort      int
	CoreInternalPort   int
	CoreMode           string
	CoreBindAddress    string
	CoreBinary         string
	CoreDownloadBase   string
	CoreAutoDownload   bool
	CoreAllowLAN       bool
	CoreAuth           string
	CoreProfile        string
	CoreTestURL        string
	CoreTestSamples    int
	CoreConcurrency    int
	CoreTestTimeout    time.Duration
	GeoAutoUpdate      bool
	GeoUpdateInterval  time.Duration
	GeoIPURL           string
	GeoSiteURL         string
	GeoMMDBURL         string
	GeoASNURL          string
	MihomoVersionCheck bool

	// Optional transparent gateway. When enabled, the host forwards LAN
	// traffic to mihomo's TPROXY listener and offers its own IP as a gateway.
	GatewayEnabled    bool
	GatewayMode       string
	GatewayIP         string
	GatewayInterface  string
	GatewayTProxyPort int
	GatewayDNSPort    int
	GatewayFirewall   string
	GatewayTUNDevice  string
	GatewayTUNStack   string
	GatewayIPv6Block  bool
	GatewayBlockQUIC  bool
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

		CoreEnabled:      loader.boolean("CLASHREV_CORE_ENABLED", true),
		CoreMixedPort:    loader.integer("CLASHREV_CORE_MIXED_PORT", 18787),
		CoreInternalPort: loader.integer("CLASHREV_CORE_INTERNAL_PORT", 18786),
		CoreMode:         env("CLASHREV_CORE_MODE", "rule"),
		CoreBindAddress:  env("CLASHREV_CORE_BIND_ADDRESS", "0.0.0.0"),
		CoreBinary:       strings.TrimSpace(os.Getenv("CLASHREV_MIHOMO_BIN")),
		CoreDownloadBase: env("CLASHREV_MIHOMO_DOWNLOAD_BASE", "https://github.com/MetaCubeX/mihomo/releases/download"),
		CoreAutoDownload: loader.boolean("CLASHREV_MIHOMO_AUTO_DOWNLOAD", true),
		CoreAllowLAN:     loader.boolean("CLASHREV_CORE_ALLOW_LAN", true),
		CoreAuth:         strings.TrimSpace(os.Getenv("CLASHREV_CORE_AUTH")),
		CoreProfile:      strings.TrimSpace(os.Getenv("CLASHREV_CORE_PROFILE")),
		// Default to HTTPS so each real probe includes a TLS handshake and
		// intermittent handshake failures are observable. Environments that
		// cannot reach the HTTPS endpoint, or must skip certificate checks,
		// can keep using the existing HTTP override:
		// CLASHREV_CORE_TEST_URL=http://www.gstatic.com/generate_204
		CoreTestURL:        env("CLASHREV_CORE_TEST_URL", "https://www.gstatic.com/generate_204"),
		CoreTestSamples:    loader.integer("CLASHREV_CORE_TEST_SAMPLES", 3),
		CoreConcurrency:    loader.integer("CLASHREV_CORE_CONCURRENCY", 16),
		CoreTestTimeout:    loader.duration("CLASHREV_CORE_TEST_TIMEOUT", 5*time.Second),
		GeoAutoUpdate:      loader.boolean("CLASHREV_GEO_AUTO_UPDATE", true),
		GeoUpdateInterval:  loader.duration("CLASHREV_GEO_UPDATE_INTERVAL", 24*time.Hour),
		GeoIPURL:           env("CLASHREV_GEOIP_URL", "https://github.com/MetaCubeX/meta-rules-dat/releases/download/latest/geoip.dat"),
		GeoSiteURL:         env("CLASHREV_GEOSITE_URL", "https://github.com/MetaCubeX/meta-rules-dat/releases/download/latest/geosite.dat"),
		GeoMMDBURL:         env("CLASHREV_GEO_MMDB_URL", "https://github.com/MetaCubeX/meta-rules-dat/releases/download/latest/geoip.metadb"),
		GeoASNURL:          env("CLASHREV_GEO_ASN_URL", "https://github.com/MetaCubeX/meta-rules-dat/releases/download/latest/GeoLite2-ASN.mmdb"),
		MihomoVersionCheck: loader.boolean("CLASHREV_MIHOMO_UPDATE_CHECK", true),

		GatewayEnabled:    loader.boolean("CLASHREV_GATEWAY_ENABLED", false),
		GatewayMode:       env("CLASHREV_GATEWAY_MODE", "tproxy"),
		GatewayIP:         strings.TrimSpace(os.Getenv("CLASHREV_GATEWAY_IP")),
		GatewayInterface:  strings.TrimSpace(os.Getenv("CLASHREV_GATEWAY_INTERFACE")),
		GatewayTProxyPort: loader.integer("CLASHREV_GATEWAY_TPROXY_PORT", 18785),
		GatewayDNSPort:    loader.integer("CLASHREV_GATEWAY_DNS_PORT", 1053),
		GatewayFirewall:   env("CLASHREV_GATEWAY_FIREWALL", "nftables"),
		GatewayTUNDevice:  env("CLASHREV_GATEWAY_TUN_DEVICE", "clashrev0"),
		GatewayTUNStack:   env("CLASHREV_GATEWAY_TUN_STACK", "mixed"),
		GatewayIPv6Block:  loader.boolean("CLASHREV_GATEWAY_IPV6_BLOCK", false),
		// QUIC stays enabled by default: generated rules send HTTP/3 through the
		// UDP-capable group, and only reject it when no node supports UDP. This
		// gateway-level switch is a manual last resort that forces every
		// forwarded UDP/443 to TCP.
		GatewayBlockQUIC: loader.boolean("CLASHREV_GATEWAY_BLOCK_QUIC", false),
	}
	if loader.err != nil {
		return Config{}, loader.err
	}
	// Gateway mode needs both 127.0.0.1:8787 (for a terminal on the host) and
	// <lan-ip>:8787 (for the rest of the LAN). Unless the operator pinned an
	// address explicitly, listen on all interfaces; main refuses to start
	// without CLASHREV_ADMIN_TOKEN when the address is non-loopback.
	if cfg.GatewayEnabled && strings.TrimSpace(os.Getenv("CLASHREV_ADDR")) == "" {
		cfg.Addr = "0.0.0.0:8787"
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
	if c.CoreEnabled {
		if c.CoreMixedPort < 18787 || c.CoreMixedPort > 18797 {
			return errors.New("CLASHREV_CORE_MIXED_PORT must be between 18787 and 18797")
		}
		if c.CoreInternalPort < 1 || c.CoreInternalPort > 65535 {
			return errors.New("CLASHREV_CORE_INTERNAL_PORT must be between 1 and 65535")
		}
		if c.CoreInternalPort == c.CoreMixedPort {
			return errors.New("CLASHREV_CORE_INTERNAL_PORT must differ from CLASHREV_CORE_MIXED_PORT")
		}
		switch c.CoreMode {
		case "rule", "global", "direct":
		default:
			return errors.New("CLASHREV_CORE_MODE must be rule, global or direct")
		}
		if strings.TrimSpace(c.CoreDownloadBase) == "" {
			return errors.New("CLASHREV_MIHOMO_DOWNLOAD_BASE must not be empty")
		}
		if strings.TrimSpace(c.CoreBindAddress) == "" {
			return errors.New("CLASHREV_CORE_BIND_ADDRESS must not be empty")
		}
		if c.CoreConcurrency < 1 || c.CoreConcurrency > 64 {
			return errors.New("CLASHREV_CORE_CONCURRENCY must be between 1 and 64")
		}
		if c.CoreTestTimeout <= 0 {
			return errors.New("CLASHREV_CORE_TEST_TIMEOUT must be positive")
		}
		if c.CoreTestSamples < 1 || c.CoreTestSamples > 8 {
			return errors.New("CLASHREV_CORE_TEST_SAMPLES must be between 1 and 8")
		}
		if !strings.HasPrefix(c.CoreTestURL, "http://") && !strings.HasPrefix(c.CoreTestURL, "https://") {
			return errors.New("CLASHREV_CORE_TEST_URL must start with http:// or https://")
		}
		if c.GeoUpdateInterval < time.Hour {
			return errors.New("CLASHREV_GEO_UPDATE_INTERVAL must be at least 1h")
		}
		for _, pair := range strings.Split(c.CoreAuth, ",") {
			pair = strings.TrimSpace(pair)
			if pair != "" && !strings.Contains(pair, ":") {
				return errors.New("CLASHREV_CORE_AUTH entries must be user:pass")
			}
		}
	}
	if c.GatewayEnabled {
		if !c.CoreEnabled {
			return errors.New("CLASHREV_GATEWAY_ENABLED requires CLASHREV_CORE_ENABLED=true")
		}
		if c.GatewayIP != "" {
			ip := net.ParseIP(c.GatewayIP)
			if ip == nil || ip.To4() == nil {
				return errors.New("CLASHREV_GATEWAY_IP must be an IPv4 address")
			}
		}
		if c.GatewayTProxyPort < 1 || c.GatewayTProxyPort > 65535 {
			return errors.New("CLASHREV_GATEWAY_TPROXY_PORT must be between 1 and 65535")
		}
		if c.GatewayDNSPort < 1 || c.GatewayDNSPort > 65535 {
			return errors.New("CLASHREV_GATEWAY_DNS_PORT must be between 1 and 65535")
		}
		if c.GatewayTProxyPort == c.CoreInternalPort || c.GatewayTProxyPort == c.CoreMixedPort || c.GatewayTProxyPort == c.GatewayDNSPort {
			return errors.New("CLASHREV_GATEWAY_TPROXY_PORT conflicts with another listener")
		}
		if c.GatewayDNSPort == c.CoreInternalPort || c.GatewayDNSPort == c.CoreMixedPort {
			return errors.New("CLASHREV_GATEWAY_DNS_PORT conflicts with another listener")
		}
		switch strings.ToLower(strings.TrimSpace(c.GatewayFirewall)) {
		case "", "auto", "nftables", "off", "none", "disabled":
		default:
			return errors.New("CLASHREV_GATEWAY_FIREWALL must be nftables or off")
		}
		switch strings.ToLower(strings.TrimSpace(c.GatewayMode)) {
		case "", "tproxy", "tun":
		default:
			return errors.New("CLASHREV_GATEWAY_MODE must be tproxy or tun")
		}
		switch strings.ToLower(strings.TrimSpace(c.GatewayTUNStack)) {
		case "", "mixed", "gvisor", "system":
		default:
			return errors.New("CLASHREV_GATEWAY_TUN_STACK must be mixed, gvisor or system")
		}
		if strings.TrimSpace(c.GatewayTUNDevice) == "" {
			return errors.New("CLASHREV_GATEWAY_TUN_DEVICE must not be empty")
		}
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
