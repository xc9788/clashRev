package core

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/metacubex/mihomo/adapter"
	C "github.com/metacubex/mihomo/constant"

	"clashrev/internal/health"
	"clashrev/internal/model"
)

// Prober performs real requests through each proxy using mihomo's outbound
// implementations. It deliberately does not need the running hub: a temporary
// adapter is created per check, which keeps health checks independent from the
// local proxy profile and lets them run for every source.
type Prober struct {
	TCP         *health.Checker
	TestURL     string
	Timeout     time.Duration
	Concurrency int
	Log         *slog.Logger
}

// NewProber builds a mihomo-backed prober with a TCP fallback.
func NewProber(tcp *health.Checker, opts Options, logger *slog.Logger) *Prober {
	if logger == nil {
		logger = slog.Default()
	}
	if opts.TestURL == "" {
		opts.TestURL = C.DefaultTestURL
	}
	if opts.TestTimeout <= 0 {
		opts.TestTimeout = 5 * time.Second
	}
	if opts.Concurrency < 1 {
		opts.Concurrency = 8
	}
	if opts.Concurrency > 64 {
		opts.Concurrency = 64
	}
	return &Prober{TCP: tcp, TestURL: opts.TestURL, Timeout: opts.TestTimeout, Concurrency: opts.Concurrency, Log: logger}
}

// Check implements health.Prober.
func (p *Prober) Check(ctx context.Context, candidates []health.Candidate) map[string]model.Health {
	return p.CheckEach(ctx, candidates, nil)
}

// CheckEach implements health.Prober.
func (p *Prober) CheckEach(ctx context.Context, candidates []health.Candidate, onResult func(health.Candidate, model.Health)) map[string]model.Health {
	results := make(map[string]model.Health, len(candidates))
	if len(candidates) == 0 {
		return results
	}
	workers := p.Concurrency
	if workers > len(candidates) {
		workers = len(candidates)
	}
	if workers < 1 {
		workers = 1
	}
	type outcome struct {
		candidate health.Candidate
		health    model.Health
	}
	jobs := make(chan health.Candidate)
	outcomes := make(chan outcome, len(candidates))
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()
			for candidate := range jobs {
				result, ok := p.probe(ctx, candidate)
				if ok {
					outcomes <- outcome{candidate: candidate, health: result}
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

func (p *Prober) probe(ctx context.Context, candidate health.Candidate) (model.Health, bool) {
	if ctx.Err() != nil {
		return model.Health{}, false
	}
	now := time.Now()
	h := model.Health{CheckedAt: &now, Method: "mihomo"}
	if candidate.Proxy == nil {
		if p.TCP == nil {
			h.Error = "没有可用的探测实现"
			return h, true
		}
		return p.TCP.Probe(ctx, candidate)
	}
	proxy, err := safeParseProxy(candidate)
	if err != nil {
		if health.IsUDPOnly(strings.ToLower(candidate.Type)) {
			h.Unverified = true
			h.Method = ""
			h.Error = "mihomo 不支持该协议，标记为未验证: " + clip(err.Error(), 120)
			return h, true
		}
		if p.TCP == nil {
			h.Error = "mihomo 解析失败: " + clip(err.Error(), 160)
			return h, true
		}
		fallback, ok := p.TCP.Probe(ctx, candidate)
		if ok {
			fallback.Method = "tcp"
			fallback.Error = "mihomo 解析失败，已回退 TCP: " + clip(err.Error(), 120)
		}
		return fallback, ok
	}
	defer proxy.Close()
	testCtx, cancel := context.WithTimeout(ctx, p.Timeout)
	defer cancel()
	delay, err := proxy.URLTest(testCtx, p.TestURL, nil)
	if err != nil {
		if ctx.Err() != nil {
			return model.Health{}, false
		}
		h.Error = "真实代理检测失败: " + clip(err.Error(), 180)
		return h, true
	}
	if delay == 0 {
		h.Error = "真实代理检测返回 0ms"
		return h, true
	}
	h.Alive = true
	h.LatencyMS = int64(delay)
	return h, true
}

// ValidateProxy checks whether mihomo can build an outbound from a proxy map
// without sending any traffic. It is used to keep one malformed node from
// breaking the whole local proxy configuration.
func ValidateProxy(proxy map[string]any) error {
	candidate := health.Candidate{Proxy: proxy}
	if name, _ := proxy["name"].(string); name != "" {
		candidate.Fingerprint = name
	}
	parsed, err := safeParseProxy(candidate)
	if err != nil {
		return err
	}
	_ = parsed.Close()
	return nil
}

func safeParseProxy(candidate health.Candidate) (proxy C.Proxy, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("解析节点时发生异常: %v", recovered)
		}
	}()
	mapping := make(map[string]any, len(candidate.Proxy)+1)
	for key, value := range candidate.Proxy {
		mapping[key] = value
	}
	mapping["name"] = probeName(candidate)
	return adapter.ParseProxy(mapping)
}

func probeName(candidate health.Candidate) string {
	name := strings.TrimSpace(candidate.Fingerprint)
	if name == "" {
		name = strings.TrimSpace(candidate.Type) + "-probe"
	}
	if len(name) > 60 {
		name = name[:60]
	}
	return "probe-" + name
}

func clip(value string, max int) string {
	runes := []rune(value)
	if len(runes) <= max {
		return value
	}
	return string(runes[:max]) + "…"
}
