package core

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"clashrev/internal/health"
	"clashrev/internal/model"
)

// Prober checks nodes through the running mihomo controller. It falls back to
// the TCP checker when the kernel is unavailable or a node is not present in
// the current kernel config.
type Prober struct {
	Manager     *Manager
	TCP         *health.Checker
	TestURL     string
	Timeout     time.Duration
	Concurrency int
	Log         *slog.Logger
}

// NewProber builds a kernel-backed prober.
func NewProber(manager *Manager, tcp *health.Checker, testURL string, timeout time.Duration, concurrency int, logger *slog.Logger) *Prober {
	if logger == nil {
		logger = slog.Default()
	}
	if testURL == "" {
		testURL = "http://www.gstatic.com/generate_204"
	}
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	if concurrency < 1 {
		concurrency = 8
	}
	if concurrency > 64 {
		concurrency = 64
	}
	return &Prober{Manager: manager, TCP: tcp, TestURL: testURL, Timeout: timeout, Concurrency: concurrency, Log: logger}
}

// Check implements health.Prober.
func (p *Prober) Check(ctx context.Context, candidates []health.Candidate) map[string]model.Health {
	return p.CheckEach(ctx, candidates, nil)
}

// CheckEach probes all candidates. onResult runs on the calling goroutine.
func (p *Prober) CheckEach(ctx context.Context, candidates []health.Candidate, onResult func(health.Candidate, model.Health)) map[string]model.Health {
	results := make(map[string]model.Health, len(candidates))
	if len(candidates) == 0 {
		return results
	}
	workers := p.Concurrency
	if workers > len(candidates) {
		workers = len(candidates)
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
	if p.Manager == nil || !p.Manager.Running() {
		return p.tcpProbe(ctx, candidate)
	}
	name := p.Manager.ProbeName(candidate.Fingerprint)
	if name == "" {
		if raw, _ := candidate.Proxy["name"].(string); raw != "" {
			name = raw
		}
	}
	if name == "" {
		p.Log.Warn("健康检测未找到内核代理名，回退 TCP", "fingerprint", candidate.Fingerprint, "running", p.Manager.Running())
		return p.tcpProbe(ctx, candidate)
	}
	query := "?url=" + url.QueryEscape(p.TestURL) + "&timeout=" + strconv.FormatInt(p.Timeout.Milliseconds(), 10)
	requestURL := "http://" + p.Manager.controller + "/proxies/" + url.PathEscape(name) + "/delay" + query
	probeCtx, cancel := context.WithTimeout(ctx, p.Timeout+time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, requestURL, nil)
	if err != nil {
		return p.tcpProbe(ctx, candidate)
	}
	req.Header.Set("Authorization", "Bearer "+p.Manager.secret)
	client := &http.Client{Timeout: p.Timeout + time.Second}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return model.Health{}, false
		}
		fallback, ok := p.tcpProbe(ctx, candidate)
		if ok && fallback.Error == "" {
			fallback.Error = "内核控制器不可达，已回退 TCP"
		}
		return fallback, ok
	}
	defer resp.Body.Close()
	var payload struct {
		Delay int64 `json:"delay"`
	}
	if resp.StatusCode == http.StatusOK {
		if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
			return model.Health{CheckedAt: &now, Method: "mihomo", Error: "mihomo 返回格式错误: " + err.Error()}, true
		}
		if payload.Delay <= 0 {
			return model.Health{CheckedAt: &now, Method: "mihomo", Error: "mihomo 返回 0ms"}, true
		}
		return model.Health{Alive: true, CheckedAt: &now, Method: "mihomo", LatencyMS: payload.Delay}, true
	}
	if resp.StatusCode == http.StatusNotFound {
		p.Log.Warn("健康检测代理名不在内核中，回退 TCP", "name", name)
		fallback, ok := p.tcpProbe(ctx, candidate)
		if ok && fallback.Error == "" {
			fallback.Error = "节点不在当前内核配置中，已回退 TCP"
		}
		return fallback, ok
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	return model.Health{
		CheckedAt: &now,
		Method:    "mihomo",
		Error:     fmt.Sprintf("真实代理检测失败: HTTP %d %s", resp.StatusCode, clip(string(body), 160)),
	}, true
}

func (p *Prober) tcpProbe(ctx context.Context, candidate health.Candidate) (model.Health, bool) {
	if p.TCP == nil {
		now := time.Now()
		return model.Health{CheckedAt: &now, Error: "没有可用的探测实现"}, true
	}
	return p.TCP.Probe(ctx, candidate)
}

// Running reports whether the kernel controller is available.
func (m *Manager) Running() bool { return m.isRunning() }

// Controller returns the loopback controller address (without scheme).
func (m *Manager) Controller() string { return m.controller }

func clip(value string, max int) string {
	runes := []rune(strings.TrimSpace(value))
	if len(runes) <= max {
		return string(runes)
	}
	return string(runes[:max]) + "…"
}
