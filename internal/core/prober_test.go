package core

import (
	"context"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"clashrev/internal/health"
)

func TestCompareVersions(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"v1.19.35", "v1.19.34", 1},
		{"1.19.34", "v1.19.34", 0},
		{"v1.19.4", "v1.19.34", -1},
		{"v1.20.0", "v1.19.99", 1},
		{"v1.19.34-alpha", "v1.19.34", 0},
	}
	for _, tc := range cases {
		if got := compareVersions(tc.a, tc.b); got != tc.want {
			t.Fatalf("compareVersions(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestModuleVersion(t *testing.T) {
	if got := moduleVersion(); got == "" || got == "unknown" {
		t.Fatalf("moduleVersion() = %q", got)
	}
}

func TestProberUsesRealProxy(t *testing.T) {
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer web.Close()
	proxyAddr, stop := startSocks5(t)
	defer stop()

	prober := NewProber(health.New(time.Second, 2), Options{
		TestURL:     web.URL + "/generate_204",
		Concurrency: 2,
		TestTimeout: 3 * time.Second,
	}, nil)
	port := proxyAddr.(*net.TCPAddr).Port
	candidate := health.Candidate{
		Fingerprint: "real-socks",
		Type:        "socks5",
		Server:      "127.0.0.1",
		Port:        port,
		Proxy: map[string]any{
			"name": "real-socks", "type": "socks5",
			"server": "127.0.0.1", "port": port,
		},
	}
	results := prober.Check(context.Background(), []health.Candidate{candidate})
	got := results[candidate.Fingerprint]
	if !got.Alive || got.Method != "mihomo" || got.LatencyMS <= 0 {
		t.Fatalf("unexpected real proxy result: %+v", got)
	}
}

func TestProberFallsBackToTCPForUnsupportedType(t *testing.T) {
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
	prober := NewProber(health.New(time.Second, 2), Options{TestURL: "http://example.com", Concurrency: 2, TestTimeout: 2 * time.Second}, nil)
	candidate := health.Candidate{
		Fingerprint: "unsupported",
		Type:        "not-a-real-protocol",
		Server:      "127.0.0.1",
		Port:        port,
		Proxy: map[string]any{
			"name": "unsupported", "type": "not-a-real-protocol",
			"server": "127.0.0.1", "port": port,
		},
	}
	results := prober.Check(context.Background(), []health.Candidate{candidate})
	got := results[candidate.Fingerprint]
	if !got.Alive || got.Method != "tcp" {
		t.Fatalf("expected TCP fallback, got %+v", got)
	}
}

// startSocks5 is a deliberately tiny SOCKS5 CONNECT server for tests.
func startSocks5(t *testing.T) (net.Addr, func()) {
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
			go serveSocks5(conn)
		}
	}()
	return listener.Addr(), func() { _ = listener.Close() }
}

func serveSocks5(conn net.Conn) {
	defer conn.Close()
	buf := make([]byte, 512)
	if _, err := io.ReadFull(conn, buf[:2]); err != nil {
		return
	}
	if _, err := io.ReadFull(conn, buf[:int(buf[1])]); err != nil {
		return
	}
	if _, err := conn.Write([]byte{5, 0}); err != nil {
		return
	}
	if _, err := io.ReadFull(conn, buf[:4]); err != nil {
		return
	}
	switch buf[3] {
	case 1:
		if _, err := io.ReadFull(conn, buf[:4]); err != nil {
			return
		}
	case 3:
		if _, err := io.ReadFull(conn, buf[:1]); err != nil {
			return
		}
		if _, err := io.ReadFull(conn, buf[:int(buf[0])]); err != nil {
			return
		}
	default:
		if _, err := io.ReadFull(conn, buf[:16]); err != nil {
			return
		}
	}
	if _, err := io.ReadFull(conn, buf[:2]); err != nil {
		return
	}
	port := binary.BigEndian.Uint16(buf[:2])
	upstream, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", itoa(int(port))))
	if err != nil {
		_, _ = conn.Write([]byte{5, 1, 0, 1, 0, 0, 0, 0, 0, 0})
		return
	}
	defer upstream.Close()
	_, _ = conn.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0})
	go func() {
		_, _ = io.Copy(upstream, conn)
	}()
	_, _ = io.Copy(conn, upstream)
}

func itoa(value int) string {
	if value == 0 {
		return "0"
	}
	var buf [8]byte
	i := len(buf)
	for value > 0 {
		i--
		buf[i] = byte('0' + value%10)
		value /= 10
	}
	return string(buf[i:])
}
