package core

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"clashrev/internal/health"
	"clashrev/internal/model"
)

type fakeProbeController struct {
	running bool
	name    string

	mu       sync.Mutex
	calls    int
	lastURL  string
	lastName string
	respond  func(call int) (NodeDelayResult, error)
}

func (f *fakeProbeController) Running() bool { return f.running }

func (f *fakeProbeController) ProbeName(string) string { return f.name }

func (f *fakeProbeController) ProbeDelay(_ context.Context, name, testURL string, _ time.Duration) (NodeDelayResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	call := f.calls
	f.calls++
	f.lastURL = testURL
	f.lastName = name
	if f.respond == nil {
		return NodeDelayResult{}, errors.New("no fake response")
	}
	return f.respond(call)
}

func TestProberMultiSampleCountsIntermittentFailures(t *testing.T) {
	results := []NodeDelayResult{
		{DelayMS: 120, StatusCode: http.StatusOK},
		{StatusCode: http.StatusGatewayTimeout, Body: "TLS handshake timeout"},
		{DelayMS: 60, StatusCode: http.StatusOK},
		{DelayMS: 100, StatusCode: http.StatusOK},
	}
	fake := &fakeProbeController{
		running: true,
		name:    "node",
		respond: func(call int) (NodeDelayResult, error) {
			return results[call%len(results)], nil
		},
	}
	prober := NewProber(fake, nil, "https://probe.example/generate_204", time.Second, 2, len(results), nil)
	candidate := health.Candidate{
		Fingerprint: "fp",
		Type:        "ss",
		Proxy:       map[string]any{"name": "node"},
	}
	result, ok := prober.probe(context.Background(), candidate)
	if !ok {
		t.Fatal("probe did not return a result")
	}
	if !result.Alive {
		t.Fatalf("partial success must remain alive: %#v", result)
	}
	if result.LatencyMS != 100 {
		t.Fatalf("median latency=%d, want 100", result.LatencyMS)
	}
	if result.Attempts != 4 || result.Failures != 1 || !result.TLSProbe || result.TLSFailures != 1 {
		t.Fatalf("attempt metrics=%#v", result)
	}
	if result.Error == "" {
		t.Fatal("intermittent failure should be visible in Error")
	}
	if fake.calls != 4 {
		t.Fatalf("controller calls=%d, want 4", fake.calls)
	}
	if !strings.HasPrefix(fake.lastURL, "https://") {
		t.Fatalf("probe URL=%q", fake.lastURL)
	}
}

func TestProberCountsTLSFailuresOnlyForHTTPSScheme(t *testing.T) {
	for _, test := range []struct {
		name     string
		url      string
		tlsProbe bool
	}{
		{name: "https", url: "https://probe.example/generate_204", tlsProbe: true},
		{name: "http", url: "http://probe.example/generate_204", tlsProbe: false},
	} {
		t.Run(test.name, func(t *testing.T) {
			fake := &fakeProbeController{
				running: true,
				name:    "node",
				respond: func(int) (NodeDelayResult, error) {
					return NodeDelayResult{StatusCode: http.StatusServiceUnavailable, Body: "connection reset"}, nil
				},
			}
			prober := NewProber(fake, nil, test.url, time.Second, 1, 3, nil)
			result, ok := prober.probe(context.Background(), health.Candidate{
				Fingerprint: "fp",
				Proxy:       map[string]any{"name": "node"},
			})
			if !ok {
				t.Fatal("probe did not return a result")
			}
			if result.Alive {
				t.Fatalf("all attempts failed but Alive=true: %#v", result)
			}
			if result.Attempts != 3 || result.Failures != 3 {
				t.Fatalf("attempt metrics=%#v", result)
			}
			if result.TLSProbe != test.tlsProbe {
				t.Fatalf("TLSProbe=%v, want %v", result.TLSProbe, test.tlsProbe)
			}
			wantTLSFailures := 0
			if test.tlsProbe {
				wantTLSFailures = 3
			}
			if result.TLSFailures != wantTLSFailures {
				t.Fatalf("TLSFailures=%d, want %d", result.TLSFailures, wantTLSFailures)
			}
		})
	}
}

func TestProberFallsBackToTCPWhenNodeMissing(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()
	port := listener.Addr().(*net.TCPAddr).Port
	fake := &fakeProbeController{
		running: true,
		name:    "missing",
		respond: func(int) (NodeDelayResult, error) {
			return NodeDelayResult{StatusCode: http.StatusNotFound, Body: "not found"}, nil
		},
	}
	prober := NewProber(fake, health.New(500*time.Millisecond, 2), defaultProbeURL, 500*time.Millisecond, 1, 2, nil)
	result, ok := prober.probe(context.Background(), health.Candidate{
		Fingerprint: "fp",
		Type:        "socks5",
		Server:      "127.0.0.1",
		Port:        port,
		Proxy:       map[string]any{"name": "missing"},
	})
	if !ok {
		t.Fatal("fallback probe did not return a result")
	}
	if result.Method != "tcp" || !result.Alive {
		t.Fatalf("fallback result=%#v", result)
	}
	if !strings.Contains(result.Error, "节点不在当前内核配置中") {
		t.Fatalf("fallback error=%q", result.Error)
	}
}

func TestProberStoppedControllerUsesTCP(t *testing.T) {
	fake := &fakeProbeController{running: false}
	prober := NewProber(fake, health.New(500*time.Millisecond, 2), defaultProbeURL, 500*time.Millisecond, 1, 2, nil)
	result, ok := prober.probe(context.Background(), health.Candidate{
		Fingerprint: "fp",
		Type:        "socks5",
		Server:      "127.0.0.1",
		Port:        1,
		Proxy:       map[string]any{"name": "node"},
	})
	if !ok || result.Method != "tcp" {
		t.Fatalf("result=%#v ok=%v", result, ok)
	}
	if fake.calls != 0 {
		t.Fatalf("controller should not be called when stopped, calls=%d", fake.calls)
	}
}

func TestNewProberDefaultsToTLSSamples(t *testing.T) {
	prober := NewProber(nil, nil, "", 0, 0, 0, nil)
	if prober.TestURL != defaultProbeURL {
		t.Fatalf("TestURL=%q", prober.TestURL)
	}
	if !strings.HasPrefix(prober.TestURL, "https://") {
		t.Fatalf("default probe URL must exercise TLS: %q", prober.TestURL)
	}
	if prober.Samples != 3 {
		t.Fatalf("Samples=%d, want 3", prober.Samples)
	}
	if prober.Timeout != 5*time.Second || prober.Concurrency != 8 {
		t.Fatalf("timeout=%v concurrency=%d", prober.Timeout, prober.Concurrency)
	}
	explicit := NewProber(nil, nil, "http://probe.example/204", time.Second, 1, 8, nil)
	if explicit.TestURL != "http://probe.example/204" || explicit.Samples != 8 {
		t.Fatalf("explicit config not preserved: %#v", explicit)
	}
}

func TestProbeDelayControllerRequest(t *testing.T) {
	var gotPath, gotAuth, gotURL, gotTimeout string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		gotURL = r.URL.Query().Get("url")
		gotTimeout = r.URL.Query().Get("timeout")
		_ = json.NewEncoder(w).Encode(map[string]int64{"delay": 42})
	}))
	defer server.Close()
	manager := &Manager{
		controller: strings.TrimPrefix(server.URL, "http://"),
		secret:     "secret",
		status:     model.CoreStatus{Running: true},
	}
	result, err := manager.ProbeDelay(context.Background(), "节点", "https://probe.example/generate_204", 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if result.DelayMS != 42 || result.StatusCode != http.StatusOK {
		t.Fatalf("result=%#v", result)
	}
	if gotPath != "/proxies/节点/delay" {
		t.Fatalf("path=%q", gotPath)
	}
	if gotAuth != "Bearer secret" {
		t.Fatalf("auth=%q", gotAuth)
	}
	if gotURL != "https://probe.example/generate_204" || gotTimeout != "3000" {
		t.Fatalf("query url=%q timeout=%q", gotURL, gotTimeout)
	}
}

func TestProbeDelayReportsControllerFailureStatus(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusGatewayTimeout)
		_, _ = w.Write([]byte("TLS handshake timeout"))
	}))
	defer server.Close()
	manager := &Manager{
		controller: strings.TrimPrefix(server.URL, "http://"),
		secret:     "secret",
	}
	result, err := manager.ProbeDelay(context.Background(), "node", defaultProbeURL, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if result.StatusCode != http.StatusGatewayTimeout || !strings.Contains(result.Body, "TLS handshake timeout") {
		t.Fatalf("result=%#v", result)
	}
}

func TestIsTLSProbeURL(t *testing.T) {
	for _, test := range []struct {
		url  string
		want bool
	}{
		{"https://www.gstatic.com/generate_204", true},
		{" HTTPS://example.com/204 ", true},
		{"http://www.gstatic.com/generate_204", false},
		{"", false},
	} {
		if got := isTLSProbeURL(test.url); got != test.want {
			t.Fatalf("isTLSProbeURL(%q)=%v, want %v", test.url, got, test.want)
		}
	}
}
