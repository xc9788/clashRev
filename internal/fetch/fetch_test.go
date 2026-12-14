package fetch

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestFetchAndConditional(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.Header.Get("If-None-Match") == `"v1"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"v1"`)
		w.Header().Set("Subscription-Userinfo", "upload=1; download=2; total=100; expire=1893456000")
		w.Header().Set("Profile-Update-Interval", "12")
		w.Header().Set("Content-Type", "text/yaml")
		_, _ = w.Write([]byte("proxies:\n  - name: n\n    type: ss\n    server: 1.1.1.1\n    port: 443\n"))
	}))
	defer server.Close()

	client := New(5*time.Second, 1<<20, "test")
	first, err := client.Fetch(context.Background(), server.URL, nil, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if first.NotModified || !strings.Contains(string(first.Body), "proxies") {
		t.Fatalf("unexpected first result: %#v", first)
	}
	if first.UserInfo == nil || first.UserInfo.Total != 100 || first.ExpiresAt == nil {
		t.Fatalf("userinfo not parsed: %#v", first.UserInfo)
	}
	if first.UpdateHours != 12 {
		t.Fatalf("update hours=%d", first.UpdateHours)
	}
	second, err := client.Fetch(context.Background(), server.URL, nil, first.ETag, first.LastModified)
	if err != nil {
		t.Fatal(err)
	}
	if !second.NotModified || second.Status != http.StatusNotModified {
		t.Fatalf("expected 304: %#v", second)
	}
	if requests != 2 {
		t.Fatalf("requests=%d", requests)
	}
}

func TestFetchLimitAndErrors(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/big":
			_, _ = w.Write([]byte(strings.Repeat("x", 4096)))
		default:
			http.Error(w, "not found", http.StatusNotFound)
		}
	}))
	defer server.Close()
	client := New(5*time.Second, 1024, "test")
	if _, err := client.Fetch(context.Background(), server.URL+"/big", nil, "", ""); err == nil || !strings.Contains(err.Error(), "限制") {
		t.Fatalf("expected size error, got %v", err)
	}
	if _, err := client.Fetch(context.Background(), server.URL+"/missing", nil, "", ""); err == nil {
		t.Fatal("expected status error")
	}
	if _, err := client.Fetch(context.Background(), "ftp://example.com/sub", nil, "", ""); err == nil {
		t.Fatal("expected scheme error")
	}
}

func TestFetchThroughExplicitHTTPProxy(t *testing.T) {
	var hits atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Host != "upstream.invalid" || r.URL.Path != "/sub" {
			t.Errorf("proxy received unexpected request: %s", r.URL.String())
		}
		w.Header().Set("Content-Type", "text/yaml")
		_, _ = w.Write([]byte("proxies:\n  - name: n\n    type: ss\n    server: 1.1.1.1\n    port: 443\n"))
	}))
	defer proxy.Close()

	client := New(3*time.Second, 1<<20, "test")
	result, err := client.FetchWithProxy(context.Background(), "http://upstream.invalid/sub", nil, "", "", proxy.URL)
	if err != nil {
		t.Fatal(err)
	}
	if hits.Load() != 1 {
		t.Fatalf("proxy hits=%d, want 1", hits.Load())
	}
	if !strings.Contains(string(result.Body), "proxies") {
		t.Fatalf("unexpected body: %s", result.Body)
	}
}

func TestValidateProxy(t *testing.T) {
	for _, raw := range []string{
		"",
		"http://127.0.0.1:7890",
		"https://user:pass@proxy.example:443",
		"socks5://127.0.0.1:1080",
		"socks5h://127.0.0.1:1080",
	} {
		if err := ValidateProxy(raw); err != nil {
			t.Fatalf("ValidateProxy(%q)=%v", raw, err)
		}
	}
	for _, raw := range []string{
		"127.0.0.1:7890",
		"ftp://127.0.0.1:21",
		"http://",
		"http://user:pass@/missing-host",
		"socks5://127.0.0.1",
	} {
		if err := ValidateProxy(raw); err == nil {
			t.Fatalf("ValidateProxy(%q) should fail", raw)
		}
	}
}

func TestProxyErrorsDoNotLeakCredentials(t *testing.T) {
	client := New(time.Second, 1<<20, "test")
	_, err := client.FetchWithProxy(
		context.Background(),
		"http://upstream.invalid/sub?token=supersecret-token",
		nil, "", "",
		"socks5://user:supersecret@127.0.0.1:1",
	)
	if err == nil {
		t.Fatal("expected proxy connection error")
	}
	if strings.Contains(err.Error(), "supersecret") || strings.Contains(err.Error(), "token=") {
		t.Fatalf("error leaked credentials: %v", err)
	}
}

func TestParseUserInfo(t *testing.T) {
	info := ParseUserInfo(" upload=10 ; download=20;total=30;expire=99; unknown=x ")
	if info == nil || info.Upload != 10 || info.Download != 20 || info.Total != 30 || info.Expire != 99 {
		t.Fatalf("info=%#v", info)
	}
	if ParseUserInfo("garbage") != nil {
		t.Fatal("expected nil for garbage")
	}
}

func TestForbiddenHeaders(t *testing.T) {
	if !isForbiddenHeader("Host") || !isForbiddenHeader("content-length") {
		t.Fatal("forbidden header not detected")
	}
	if isForbiddenHeader("Authorization") {
		t.Fatal("Authorization should be allowed")
	}
}

func TestErrorsDoNotLeakToken(t *testing.T) {
	client := New(time.Second, 1<<20, "test")
	_, err := client.Fetch(context.Background(), "http://127.0.0.1:1/sub?token=supersecret-token", nil, "", "")
	if err == nil {
		t.Fatal("expected connection error")
	}
	if strings.Contains(err.Error(), "supersecret") || strings.Contains(err.Error(), "token=") {
		t.Fatalf("error leaked subscription URL: %v", err)
	}
}

func TestCrossHostRedirectStripsCustomHeaders(t *testing.T) {
	var leaked string
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		leaked = r.Header.Get("X-Api-Key") + "|" + r.Header.Get("Authorization")
		_, _ = w.Write([]byte("proxies:\n  - name: n\n    type: ss\n    server: 1.1.1.1\n    port: 443\n"))
	}))
	defer target.Close()
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	defer source.Close()
	client := New(3*time.Second, 1<<20, "test")
	_, err := client.Fetch(context.Background(), source.URL+"/sub?token=secret", map[string]string{
		"X-Api-Key":     "secret-key",
		"Authorization": "Bearer secret-auth",
	}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if leaked != "|" {
		t.Fatalf("custom headers leaked across hosts: %q", leaked)
	}
}

func TestUpstreamErrorIncludesStatusAndSanitizedBody(t *testing.T) {
	const token = "supersecret-token-value"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprintf(w, `<html><head><style>body{color:red}</style></head><body>`+
			`<h1>403 禁止访问</h1><p>抱歉，您的访问被拒绝了。</p>`+
			`<p>url=%s</p><script>alert(1)</script></body></html>`, "http://"+r.Host+r.URL.RequestURI())
	}))
	defer server.Close()

	client := New(3*time.Second, 1<<20, "test")
	requestURL := server.URL + "/sub?token=" + token
	_, err := client.Fetch(context.Background(), requestURL, nil, "", "")
	if err == nil {
		t.Fatal("expected an upstream error")
	}
	var upstream *UpstreamError
	if !errors.As(err, &upstream) {
		t.Fatalf("error type = %T, want *UpstreamError", err)
	}
	if upstream.Status != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", upstream.Status)
	}
	if !strings.Contains(upstream.Body, "禁止访问") || !strings.Contains(upstream.Body, "访问被拒绝") {
		t.Fatalf("body excerpt missing upstream text: %q", upstream.Body)
	}
	if strings.Contains(upstream.Body, "alert(1)") || strings.Contains(upstream.Body, "color:red") {
		t.Fatalf("script/style not stripped: %q", upstream.Body)
	}
	if !strings.Contains(err.Error(), "HTTP 403") {
		t.Fatalf("error should carry the upstream status: %v", err)
	}
	if strings.Contains(err.Error(), token) || strings.Contains(upstream.Body, token) {
		t.Fatalf("token leaked into upstream error: %v", err)
	}
}

func TestUpstreamErrorOmitsBinaryBody(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte{0x00, 0x01, 0x02, 0xff})
	}))
	defer server.Close()

	client := New(3*time.Second, 1<<20, "test")
	_, err := client.Fetch(context.Background(), server.URL+"/sub", nil, "", "")
	var upstream *UpstreamError
	if !errors.As(err, &upstream) {
		t.Fatalf("error type = %T, want *UpstreamError", err)
	}
	if upstream.Status != http.StatusBadGateway || upstream.Body != "" {
		t.Fatalf("unexpected upstream error: %#v", upstream)
	}
	if !strings.Contains(err.Error(), "HTTP 502") {
		t.Fatalf("error = %v", err)
	}
}

func TestProxyConnectFailureExplainsTunnel(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		reader := bufio.NewReader(conn)
		if _, err := reader.ReadString('\n'); err != nil {
			return
		}
		for {
			line, err := reader.ReadString('\n')
			if err != nil || line == "\r\n" || line == "\n" {
				break
			}
		}
		_, _ = conn.Write([]byte("HTTP/1.1 502 Bad Gateway\r\nContent-Length: 0\r\n\r\n"))
	}()

	client := New(2*time.Second, 1<<20, "test")
	_, err = client.FetchWithProxy(context.Background(), "https://subscription.invalid/sub?token=secret", nil, "", "", "http://"+listener.Addr().String())
	if err == nil {
		t.Fatal("expected the proxy CONNECT to fail")
	}
	message := err.Error()
	if !strings.Contains(message, "隧道") || !strings.Contains(message, "502") {
		t.Fatalf("error = %q, want the CONNECT failure and upstream status", message)
	}
	if strings.Contains(message, "secret") || strings.Contains(message, "subscription.invalid") {
		t.Fatalf("error leaked the subscription URL: %q", message)
	}
}

func TestFetchUsesOneConnectionPerPull(t *testing.T) {
	var mu sync.Mutex
	ports := map[string]struct{}{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		ports[r.RemoteAddr] = struct{}{}
		mu.Unlock()
		w.Header().Set("Content-Type", "text/yaml")
		_, _ = io.WriteString(w, "proxies:\n  - name: n\n    type: ss\n    server: 1.1.1.1\n    port: 443\n")
	}))
	defer server.Close()

	client := New(3*time.Second, 1<<20, "test")
	for i := 0; i < 2; i++ {
		if _, err := client.Fetch(context.Background(), server.URL, nil, "", ""); err != nil {
			t.Fatal(err)
		}
	}
	mu.Lock()
	count := len(ports)
	mu.Unlock()
	if count != 2 {
		t.Fatalf("subscription pulls shared %d TCP connection(s), want one per pull", count)
	}
}
