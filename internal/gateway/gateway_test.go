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
	if logs[0].Protocol != ProtocolHTTP {
		t.Fatalf("protocol = %q, want HTTP", logs[0].Protocol)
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

func TestConnectionIsVisibleWhileActive(t *testing.T) {
	server := New(Options{}, nil)
	info := &connInfo{start: time.Now().Add(-time.Second), client: "192.168.1.20:5555", status: "ok"}
	server.beginLog(info)

	logs := server.Logs(LogFilter{Limit: 10})
	if len(logs) != 1 {
		t.Fatalf("active logs = %d, want 1", len(logs))
	}
	if logs[0].Status != "active" || logs[0].Target != "—" || logs[0].ID == 0 {
		t.Fatalf("unexpected active row: %+v", logs[0])
	}
	activeID := logs[0].ID

	info.user = "alice"
	info.target = "example.test:443"
	info.protocol = ProtocolHTTPS
	info.up.Add(10)
	info.down.Add(20)
	server.syncLog(info)
	logs = server.Logs(LogFilter{Limit: 10})
	if len(logs) != 1 || logs[0].ID != activeID || logs[0].Target != "example.test:443" {
		t.Fatalf("active row was not enriched in place: %+v", logs)
	}
	info.set("ok", "")
	server.finishConnection(info)
	logs = server.Logs(LogFilter{Limit: 10})
	if len(logs) != 1 || logs[0].ID != activeID {
		t.Fatalf("finish must update the same row: %+v", logs)
	}
	if logs[0].Status != "ok" || logs[0].Up != 10 || logs[0].Down != 20 || logs[0].User != "alice" {
		t.Fatalf("unexpected final row: %+v", logs[0])
	}
	if filtered := server.Logs(LogFilter{Limit: 10, Source: "代理"}); len(filtered) != 1 {
		t.Fatalf("source filter = %d, want 1", len(filtered))
	}
	if filtered := server.Logs(LogFilter{Limit: 10, Source: "网关"}); len(filtered) != 0 {
		t.Fatalf("unexpected gateway rows: %+v", filtered)
	}
}

func TestOnLogCallbackReceivesSummary(t *testing.T) {
	upstream, stopUpstream := startFakeUpstream(t)
	defer stopUpstream()
	received := make(chan LogEntry, 4)
	server := New(Options{
		ListenAddr:   "127.0.0.1:0",
		UpstreamAddr: upstream,
		OnLog:        func(entry LogEntry) { received <- entry },
	}, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = server.Start(ctx) }()
	addr := waitAddr(t, server)

	client := proxyClient(addr, "")
	defer client.CloseIdleConnections()
	if status := request(t, client); status != http.StatusOK {
		t.Fatalf("status = %d", status)
	}
	select {
	case entry := <-received:
		if entry.Target != "example.test" || entry.Up <= 0 || entry.Down <= 0 || entry.Status != "ok" {
			t.Fatalf("unexpected entry: %+v", entry)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for OnLog callback")
	}
}

func TestSOCKS5NoAuthRecordsTarget(t *testing.T) {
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
		handshake := make([]byte, 3)
		if _, err := io.ReadFull(conn, handshake); err != nil {
			return
		}
		_, _ = conn.Write([]byte{0x05, 0x00})
		head := make([]byte, 4)
		if _, err := io.ReadFull(conn, head); err != nil {
			return
		}
		length := 0
		switch head[3] {
		case 0x01:
			length = 4
		case 0x03:
			size := make([]byte, 1)
			_, _ = io.ReadFull(conn, size)
			length = int(size[0])
		case 0x04:
			length = 16
		}
		rest := make([]byte, length+2)
		if _, err := io.ReadFull(conn, rest); err != nil {
			return
		}
		_, _ = conn.Write([]byte{0x05, 0x00, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		_, _ = io.Copy(io.Discard, conn)
	}()

	received := make(chan LogEntry, 2)
	server := New(Options{
		ListenAddr:   "127.0.0.1:0",
		UpstreamAddr: listener.Addr().String(),
		OnLog:        func(entry LogEntry) { received <- entry },
	}, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = server.Start(ctx) }()
	addr := waitAddr(t, server)

	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.Write([]byte{0x05, 0x01, 0x00}); err != nil {
		t.Fatal(err)
	}
	reply := make([]byte, 2)
	if _, err := io.ReadFull(conn, reply); err != nil || reply[0] != 0x05 || reply[1] != 0x00 {
		t.Fatalf("method reply = %v, err=%v", reply, err)
	}
	host := []byte("example.test")
	request := append([]byte{0x05, 0x01, 0x00, 0x03, byte(len(host))}, host...)
	request = append(request, 0x00, 0x50)
	if _, err := conn.Write(request); err != nil {
		t.Fatal(err)
	}
	response := make([]byte, 10)
	if _, err := io.ReadFull(conn, response); err != nil {
		t.Fatalf("read socks reply: %v", err)
	}
	_ = conn.Close()
	select {
	case entry := <-received:
		if entry.Target != "example.test:80" || entry.User != "anonymous" {
			t.Fatalf("unexpected entry: %+v", entry)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for SOCKS log")
	}
}

// startStallingUpstream accepts CONNECT requests but never answers them, which
// is what a dead proxy node looks like to the gateway.
func startStallingUpstream(t *testing.T) (string, func()) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = bufio.NewReader(conn).ReadString('\n')
		<-stop
	}()
	return listener.Addr().String(), func() {
		close(stop)
		_ = listener.Close()
	}
}

func TestConnectHandshakeTimeoutIsReported(t *testing.T) {
	upstream, stopUpstream := startStallingUpstream(t)
	defer stopUpstream()

	server := New(Options{
		ListenAddr:       "127.0.0.1:0",
		UpstreamAddr:     upstream,
		HandshakeTimeout: 150 * time.Millisecond,
	}, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = server.Start(ctx) }()
	addr := waitAddr(t, server)

	client := proxyClient(addr, "")
	start := time.Now()
	resp, err := client.Get("https://example.test/")
	if err == nil {
		_ = resp.Body.Close()
		t.Fatal("expected the CONNECT handshake to fail")
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("handshake failure took %v, want a bounded wait", elapsed)
	}

	deadline := time.Now().Add(2 * time.Second)
	for {
		logs := server.Logs(LogFilter{Limit: 10})
		if len(logs) > 0 && logs[0].Status == "upstream_error" {
			if !strings.Contains(logs[0].Error, "超时") {
				t.Fatalf("error = %q, want a timeout explanation", logs[0].Error)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("connection did not finish as upstream_error: %+v", logs)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestConnectHandshakeStatusIsReported(t *testing.T) {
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
		_, _ = reader.ReadString('\n')
		for {
			line, err := reader.ReadString('\n')
			if err != nil || line == "\r\n" || line == "\n" {
				break
			}
		}
		_, _ = conn.Write([]byte("HTTP/1.1 502 Bad Gateway\r\nContent-Length: 0\r\n\r\n"))
	}()

	server := New(Options{
		ListenAddr:       "127.0.0.1:0",
		UpstreamAddr:     listener.Addr().String(),
		HandshakeTimeout: time.Second,
	}, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = server.Start(ctx) }()
	addr := waitAddr(t, server)

	client := proxyClient(addr, "")
	if resp, err := client.Get("https://example.test/"); err == nil {
		_ = resp.Body.Close()
		t.Fatal("expected the proxy CONNECT to be rejected")
	}

	deadline := time.Now().Add(2 * time.Second)
	for {
		logs := server.Logs(LogFilter{Limit: 10})
		if len(logs) > 0 && logs[0].Status == "upstream_error" {
			if !strings.Contains(logs[0].Error, "502") {
				t.Fatalf("error = %q, want the upstream status", logs[0].Error)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("connection did not finish as upstream_error: %+v", logs)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestAnnotateLogPersistsRouteOnce(t *testing.T) {
	server := &Server{}
	entry := &LogEntry{ID: 7, At: time.Now(), Source: "代理", Target: "example.com:443", Status: "ok"}
	server.storeLogLocked(entry)

	server.AnnotateLog(7, "n1", "G", "G → n1", "HTTPS")
	if entry.Node != "n1" || entry.Group != "G" || entry.Chain != "G → n1" || entry.Protocol != "HTTPS" {
		t.Fatalf("annotated row = %+v", entry)
	}

	// A later poll must not rewrite the node that actually carried the
	// connection, but it may fill fields that were still empty.
	entry.Protocol = ""
	server.AnnotateLog(7, "n2", "G2", "G2 → n2", "HTTP")
	if entry.Node != "n1" || entry.Group != "G" || entry.Chain != "G → n1" || entry.Protocol != "HTTP" {
		t.Fatalf("row was overwritten = %+v", entry)
	}

	// Evicted or unknown ids are ignored.
	server.AnnotateLog(99, "n3", "G3", "G3 → n3", "HTTPS")
}
