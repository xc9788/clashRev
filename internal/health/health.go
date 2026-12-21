// Package health probes proxy endpoints. ClashRev intentionally performs a
// TCP reachability probe without embedding a proxy core: it is portable, fast
// and safe, but a successful TCP handshake only proves that the endpoint is
// accepting connections. UDP-only protocols are reported as unverified.
package health

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"clashrev/internal/model"
)

// Candidate identifies one unique proxy endpoint.
type Candidate struct {
	Fingerprint string
	Type        string
	Server      string
	Port        int
	// Proxy is the complete Clash proxy mapping. The embedded mihomo prober
	// needs the original credentials and protocol options; the TCP checker
	// ignores it.
	Proxy map[string]any
}

// Prober is implemented by both the TCP checker and the embedded mihomo
// prober. CheckEach must invoke onResult from the calling goroutine.
type Prober interface {
	Check(ctx context.Context, candidates []Candidate) map[string]model.Health
	CheckEach(ctx context.Context, candidates []Candidate, onResult func(Candidate, model.Health)) map[string]model.Health
}

// Checker runs bounded-concurrency TCP probes.
type Checker struct {
	Timeout     time.Duration
	Concurrency int
}

// New builds a checker.
func New(timeout time.Duration, concurrency int) *Checker {
	if concurrency < 1 {
		concurrency = 1
	}
	if concurrency > 256 {
		concurrency = 256
	}
	return &Checker{Timeout: timeout, Concurrency: concurrency}
}

// Check probes all candidates, returning results by fingerprint. The returned
// map may be partial when ctx is cancelled or times out.
func (c *Checker) Check(ctx context.Context, candidates []Candidate) map[string]model.Health {
	return c.CheckEach(ctx, candidates, nil)
}

// CheckEach is Check with a completion callback. Callbacks run on the caller's
// goroutine in completion order, so stream encoders and state writers do not
// need an additional serialization mutex. A nil callback behaves exactly like
// Check.
func (c *Checker) CheckEach(ctx context.Context, candidates []Candidate, onResult func(Candidate, model.Health)) map[string]model.Health {
	results := make(map[string]model.Health, len(candidates))
	if len(candidates) == 0 {
		return results
	}
	workerCount := c.Concurrency
	if workerCount > len(candidates) {
		workerCount = len(candidates)
	}
	type outcome struct {
		candidate Candidate
		health    model.Health
	}
	jobs := make(chan Candidate)
	outcomes := make(chan outcome, len(candidates))
	var wg sync.WaitGroup
	wg.Add(workerCount)
	for i := 0; i < workerCount; i++ {
		go func() {
			defer wg.Done()
			for candidate := range jobs {
				h, ok := c.probe(ctx, candidate)
				if ok {
					outcomes <- outcome{candidate: candidate, health: h}
				}
			}
		}()
	}
	go func() {
		defer close(jobs)
		for _, candidate := range candidates {
			select {
			case jobs <- candidate:
			case <-ctx.Done():
				return
			}
		}
	}()
	go func() {
		wg.Wait()
		close(outcomes)
	}()
	for out := range outcomes {
		results[out.candidate.Fingerprint] = out.health
		if onResult != nil {
			onResult(out.candidate, out.health)
		}
	}
	return results
}

func (c *Checker) probe(ctx context.Context, candidate Candidate) (model.Health, bool) {
	if ctx.Err() != nil {
		return model.Health{}, false
	}
	now := time.Now()
	// A TCP probe is one attempt; record it explicitly so new health files
	// share the same multi-attempt schema as the mihomo prober.
	health := model.Health{CheckedAt: &now, Method: "tcp", Attempts: 1}
	typ := strings.ToLower(strings.TrimSpace(candidate.Type))
	if IsUDPOnly(typ) {
		health.Unverified = true
		health.Error = "UDP 协议无法通过 TCP 探测，标记为未验证"
		return health, true
	}
	if candidate.Server == "" || candidate.Port < 1 || candidate.Port > 65535 {
		health.Error = "服务器地址无效"
		health.Failures = 1
		return health, true
	}
	host := strings.TrimSpace(candidate.Server)
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	}
	address := net.JoinHostPort(host, strconv.Itoa(candidate.Port))
	dialCtx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()
	start := time.Now()
	conn, err := (&net.Dialer{}).DialContext(dialCtx, "tcp", address)
	if err != nil {
		if ctx.Err() != nil {
			return model.Health{}, false
		}
		health.Error = probeError(err)
		health.Failures = 1
		return health, true
	}
	_ = conn.Close()
	latency := time.Since(start).Milliseconds()
	if latency < 1 {
		latency = 1
	}
	health.Alive = true
	health.LatencyMS = latency
	return health, true
}

// Probe checks a single candidate. It is exported so a composite prober can
// fall back to TCP without starting another worker pool.
func (c *Checker) Probe(ctx context.Context, candidate Candidate) (model.Health, bool) {
	return c.probe(ctx, candidate)
}

// IsUDPOnly reports whether a protocol cannot be checked with a TCP handshake.
func IsUDPOnly(typ string) bool {
	switch typ {
	case "hysteria", "hysteria2", "tuic", "wireguard", "juicity":
		return true
	default:
		return false
	}
}

func probeError(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "连接超时"
	case errors.Is(err, context.Canceled):
		return "探测已取消"
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return "连接超时"
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		if dnsErr.IsNotFound {
			return "域名不存在"
		}
		return "DNS 解析失败"
	}
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "connection refused"):
		return "连接被拒绝"
	case strings.Contains(msg, "network is unreachable"):
		return "网络不可达"
	case strings.Contains(msg, "no route to host"):
		return "主机不可达"
	default:
		return fmt.Sprintf("连接失败: %s", clip(err.Error(), 100))
	}
}

func clip(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "…"
}
