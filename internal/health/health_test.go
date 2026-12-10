package health

import (
	"context"
	"net"
	"testing"
	"time"
)

func TestCheckTCPAndUDPOnly(t *testing.T) {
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
	alivePort := listener.Addr().(*net.TCPAddr).Port
	deadListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	deadPort := deadListener.Addr().(*net.TCPAddr).Port
	_ = deadListener.Close()

	checker := New(400*time.Millisecond, 4)
	candidates := []Candidate{
		{Fingerprint: "alive", Type: "socks5", Server: "127.0.0.1", Port: alivePort},
		{Fingerprint: "dead", Type: "vmess", Server: "127.0.0.1", Port: deadPort},
		{Fingerprint: "udp", Type: "hysteria2", Server: "127.0.0.1", Port: 443},
		{Fingerprint: "ipv6", Type: "socks5", Server: "[::1]", Port: alivePort},
	}
	results := checker.Check(context.Background(), candidates)
	if !results["alive"].Alive {
		t.Fatalf("alive result=%#v", results["alive"])
	}
	if results["dead"].Alive || results["dead"].Error == "" {
		t.Fatalf("dead result=%#v", results["dead"])
	}
	if !results["udp"].Unverified || results["udp"].Alive {
		t.Fatalf("udp result=%#v", results["udp"])
	}
	// Port on the IPv4 listener is closed for ::1, but the address must be
	// formed without double brackets and produce a normal result.
	if _, ok := results["ipv6"]; !ok {
		t.Fatal("ipv6 probe did not return a result")
	}
}

func TestCheckCancelled(t *testing.T) {
	checker := New(time.Second, 2)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	results := checker.Check(ctx, []Candidate{{Fingerprint: "x", Type: "ss", Server: "192.0.2.1", Port: 443}})
	if len(results) != 0 {
		t.Fatalf("cancelled results=%#v", results)
	}
}
