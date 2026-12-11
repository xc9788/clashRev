package gateway

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

type testAuth struct {
	mu       sync.Mutex
	required bool
	used     int64
	limit    int64
}

func (a *testAuth) Required() bool { return a.required }

func (a *testAuth) Authenticate(username, password string) (string, error) {
	if username == "alice" && password == "secret" {
		return username, nil
	}
	return "", errors.New("bad credentials")
}

func (a *testAuth) AddUsage(username string, bytes int64) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.limit > 0 && a.used+bytes > a.limit {
		a.used = a.limit
		return false
	}
	a.used += bytes
	return true
}

func TestHTTPProxyAuthAndHotReload(t *testing.T) {
	upstream, stopUpstream := startFakeUpstream(t)
	defer stopUpstream()

	auth := &testAuth{required: true}
	server := New(Options{ListenAddr: "127.0.0.1:0", UpstreamAddr: upstream, Auth: auth}, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = server.Start(ctx) }()
	addr := waitAddr(t, server)

	client := proxyClient(addr, "")
	if status := request(t, client); status != http.StatusProxyAuthRequired {
		t.Fatalf("unauthenticated status = %d", status)
	}
	client = proxyClient(addr, "alice:secret")
	if status := request(t, client); status != http.StatusOK {
		t.Fatalf("authenticated status = %d", status)
	}
	client.CloseIdleConnections()
	time.Sleep(50 * time.Millisecond)
	logs := server.Logs(LogFilter{Limit: 10, User: "alice"})
	if len(logs) == 0 || logs[0].Target != "example.test" || logs[0].Up <= 0 || logs[0].Down <= 0 {
		t.Fatalf("unexpected logs: %+v", logs)
	}
	if filtered := server.Logs(LogFilter{Limit: 10, Status: "auth_failed"}); len(filtered) == 0 {
		t.Fatal("expected an auth failure log")
	}
	stats := server.Stats()
	if stats.TotalConnections < 2 || stats.Up <= 0 || stats.Down <= 0 {
		t.Fatalf("unexpected stats: %+v", stats)
	}

	// Dropping active connections must not unbind the public listener.
	server.DropAll()
	time.Sleep(50 * time.Millisecond)
	if status := request(t, client); status != http.StatusOK {
		t.Fatalf("status after DropAll = %d", status)
	}
}

func TestQuotaStopsRelay(t *testing.T) {
	upstream, stopUpstream := startFakeUpstream(t)
	defer stopUpstream()
	auth := &testAuth{required: true, limit: 10}
	server := New(Options{ListenAddr: "127.0.0.1:0", UpstreamAddr: upstream, Auth: auth}, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = server.Start(ctx) }()
	addr := waitAddr(t, server)

	client := proxyClient(addr, "alice:secret")
	resp, err := client.Get("http://example.test/")
	if err == nil {
		body, readErr := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if readErr == nil && string(body) == "ok" {
			t.Fatalf("response was not cut, status=%d body=%q", resp.StatusCode, body)
		}
	}
	auth.mu.Lock()
	used := auth.used
	auth.mu.Unlock()
	if used != 10 {
		t.Fatalf("used = %d, want 10", used)
	}
}

func startFakeUpstream(t *testing.T) (string, func()) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				reader := bufio.NewReader(c)
				line, _ := reader.ReadString('\n')
				for {
					header, err := reader.ReadString('\n')
					if err != nil || header == "\r\n" || header == "\n" {
						break
					}
				}
				if strings.HasPrefix(line, "CONNECT ") {
					_, _ = c.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n"))
					return
				}
				body := "ok"
				_, _ = fmt.Fprintf(c, "HTTP/1.1 200 OK\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", len(body), body)
			}(conn)
		}
	}()
	return listener.Addr().String(), func() { _ = listener.Close() }
}

func proxyClient(addr, userinfo string) *http.Client {
	proxyURL := &url.URL{Scheme: "http", Host: addr}
	if userinfo != "" {
		user, pass, _ := strings.Cut(userinfo, ":")
		proxyURL.User = url.UserPassword(user, pass)
	}
	return &http.Client{
		Timeout: 3 * time.Second,
		Transport: &http.Transport{
			Proxy: http.ProxyURL(proxyURL),
		},
	}
}

func request(t *testing.T, client *http.Client) int {
	t.Helper()
	resp, err := client.Get("http://example.test/")
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	return resp.StatusCode
}

func waitAddr(t *testing.T, server *Server) string {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if status := server.Status(); status.Addr != "" {
			return status.Addr
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("gateway did not start")
	return ""
}
