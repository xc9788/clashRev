package core

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"clashrev/internal/health"
	"clashrev/internal/model"
)

// defaultProbeURL uses HTTPS so each real probe exercises a TLS handshake.
// Deployments that cannot reach this endpoint (or need to skip certificate
// verification) can keep using the original HTTP URL through
// CLASHREV_CORE_TEST_URL.
const defaultProbeURL = "https://www.gstatic.com/generate_204"

// NodeDelayResult is the outcome of one mihomo /proxies/<name>/delay request.
// StatusCode is 0 when the controller itself could not be reached. Body holds
// the clipped controller error body for non-200 responses.
type NodeDelayResult struct {
	DelayMS    int64
	StatusCode int
	Body       string
}

// ProbeController is the subset of mihomo controller operations needed by the
// prober. *Manager implements it; tests can substitute an in-process fake.
type ProbeController interface {
	Running() bool
	ProbeName(fingerprint string) string
	ProbeDelay(ctx context.Context, name, testURL string, timeout time.Duration) (NodeDelayResult, error)
}

// Prober checks nodes through the running mihomo controller. It falls back to
// the TCP checker when the kernel is unavailable or a node is not present in
// the current kernel config.
type Prober struct {
	Manager ProbeController
	TCP     *health.Checker
	TestURL string
	Timeout time.Duration
	// Concurrency bounds the number of nodes probed at once.
	Concurrency int
	// Samples is the number of real requests made per node per round. Running
	// several attempts catches intermittent TLS handshake failures and resets
	// that a single HTTP 204 request would miss.
	Samples int
	Log     *slog.Logger
}

// NewProber builds a kernel-backed prober.
func NewProber(manager ProbeController, tcp *health.Checker, testURL string, timeout time.Duration, concurrency, samples int, logger *slog.Logger) *Prober {
	if logger == nil {
		logger = slog.Default()
	}
	if strings.TrimSpace(testURL) == "" {
		testURL = defaultProbeURL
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
	if samples < 1 {
		samples = 3
	}
	if samples > 8 {
		samples = 8
	}
	return &Prober{
		Manager:     manager,
		TCP:         tcp,
		TestURL:     testURL,
		Timeout:     timeout,
		Concurrency: concurrency,
		Samples:     samples,
		Log:         logger,
	}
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

type attemptKind int

const (
	attemptSuccess attemptKind = iota
	attemptFailure
	attemptFallback
)

type attemptOutcome struct {
	kind        attemptKind
	delayMS     int64
	errorMsg    string
	fallbackMsg string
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

	attempts := p.Samples
	if attempts < 1 {
		attempts = 1
	}
	tlsProbe := isTLSProbeURL(p.TestURL)
	outcomes := make([]attemptOutcome, attempts)
	var wg sync.WaitGroup
	for i := 0; i < attempts; i++ {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			outcomes[index] = p.probeAttempt(ctx, name)
		}(i)
	}
	wg.Wait()
	if ctx.Err() != nil {
		return model.Health{}, false
	}

	for _, outcome := range outcomes {
		if outcome.kind != attemptFallback {
			continue
		}
		fallback, ok := p.tcpProbe(ctx, candidate)
		if ok && fallback.Error == "" {
			fallback.Error = outcome.fallbackMsg
		}
		return fallback, ok
	}

	successes := make([]int64, 0, attempts)
	failures := 0
	tlsFailures := 0
	lastError := ""
	for _, outcome := range outcomes {
		switch outcome.kind {
		case attemptSuccess:
			successes = append(successes, outcome.delayMS)
		case attemptFailure:
			failures++
			if tlsProbe {
				tlsFailures++
			}
			lastError = outcome.errorMsg
		}
	}

	result := model.Health{
		CheckedAt:   &now,
		Method:      "mihomo",
		Attempts:    attempts,
		Failures:    failures,
		TLSProbe:    tlsProbe,
		TLSFailures: tlsFailures,
	}
	if len(successes) > 0 {
		result.Alive = true
		result.LatencyMS = medianLatency(successes)
		if failures > 0 {
			if tlsProbe {
				result.Error = fmt.Sprintf("%d 次 HTTPS 探测中 %d 次握手/连接失败", attempts, failures)
			} else {
				result.Error = fmt.Sprintf("%d 次探测中 %d 次失败", attempts, failures)
			}
		}
		return result, true
	}
	if lastError == "" {
		lastError = "真实代理检测失败"
	}
	result.Error = lastError
	return result, true
}

func (p *Prober) probeAttempt(ctx context.Context, name string) attemptOutcome {
	response, err := p.Manager.ProbeDelay(ctx, name, p.TestURL, p.Timeout)
	if err != nil {
		if ctx.Err() != nil {
			return attemptOutcome{kind: attemptFailure, errorMsg: "探测已取消"}
		}
		if response.StatusCode == http.StatusOK {
			return attemptOutcome{kind: attemptFailure, errorMsg: err.Error()}
		}
		return attemptOutcome{kind: attemptFallback, fallbackMsg: "内核控制器不可达，已回退 TCP"}
	}
	switch {
	case response.StatusCode == http.StatusOK:
		if response.DelayMS <= 0 {
			return attemptOutcome{kind: attemptFailure, errorMsg: "mihomo 返回 0ms"}
		}
		return attemptOutcome{kind: attemptSuccess, delayMS: response.DelayMS}
	case response.StatusCode == http.StatusNotFound:
		return attemptOutcome{kind: attemptFallback, fallbackMsg: "节点不在当前内核配置中，已回退 TCP"}
	default:
		// mihomo's /delay endpoint reports only success vs failure; it does
		// not distinguish a TLS handshake error from a reset or timeout. For
		// an HTTPS test URL every failed attempt is therefore counted as a
		// TLS-path/connection failure (see model.HealthSample.TLSFailures).
		return attemptOutcome{
			kind:     attemptFailure,
			errorMsg: fmt.Sprintf("真实代理检测失败: HTTP %d %s", response.StatusCode, clip(response.Body, 160)),
		}
	}
}

func isTLSProbeURL(testURL string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(testURL)), "https://")
}

func medianLatency(values []int64) int64 {
	if len(values) == 0 {
		return 0
	}
	sorted := append([]int64(nil), values...)
	slices.Sort(sorted)
	return sorted[len(sorted)/2]
}

// ProbeDelay performs one mihomo controller delay request. It is exported via
// ProbeController so Prober can be unit tested with a fake controller.
func (m *Manager) ProbeDelay(ctx context.Context, name, testURL string, timeout time.Duration) (NodeDelayResult, error) {
	if strings.TrimSpace(testURL) == "" {
		testURL = defaultProbeURL
	}
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	query := url.Values{}
	query.Set("url", testURL)
	query.Set("timeout", strconv.FormatInt(timeout.Milliseconds(), 10))
	requestURL := "http://" + m.controller + "/proxies/" + url.PathEscape(name) + "/delay?" + query.Encode()
	probeCtx, cancel := context.WithTimeout(ctx, timeout+time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, requestURL, nil)
	if err != nil {
		return NodeDelayResult{}, err
	}
	req.Header.Set("Authorization", "Bearer "+m.secret)
	client := &http.Client{Timeout: timeout + time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return NodeDelayResult{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		if readErr != nil {
			return NodeDelayResult{StatusCode: resp.StatusCode}, readErr
		}
		var payload struct {
			Delay int64 `json:"delay"`
		}
		if err := json.Unmarshal(body, &payload); err != nil {
			return NodeDelayResult{StatusCode: resp.StatusCode, Body: string(body)}, fmt.Errorf("mihomo 返回格式错误: %w", err)
		}
		return NodeDelayResult{DelayMS: payload.Delay, StatusCode: resp.StatusCode}, nil
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	return NodeDelayResult{StatusCode: resp.StatusCode, Body: string(body)}, nil
}

func (p *Prober) tcpProbe(ctx context.Context, candidate health.Candidate) (model.Health, bool) {
	if p.TCP == nil {
		now := time.Now()
		return model.Health{CheckedAt: &now, Attempts: 1, Failures: 1, Error: "没有可用的探测实现"}, true
	}
	result, ok := p.TCP.Probe(ctx, candidate)
	if ok && !result.Unverified && result.Attempts <= 0 {
		result.Attempts = 1
		if !result.Alive {
			result.Failures = 1
		}
	}
	return result, ok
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
