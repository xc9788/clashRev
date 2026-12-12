package device

import (
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func TestParseARP(t *testing.T) {
	data := []byte(`IP address       HW type     Flags       HW address            Mask     Device
192.168.1.23     0x1         0x2         aa:bb:cc:dd:ee:ff     *        eth0
192.168.1.24     0x1         0x0         00:00:00:00:00:00     *        eth0
192.168.1.25     0x1         0x2         not-a-mac             *        eth0
not-an-ip        0x1         0x2         11:22:33:44:55:66     *        eth0
`)
	got := parseARP(data)
	if len(got) != 1 || got["192.168.1.23"] != "aa:bb:cc:dd:ee:ff" {
		t.Fatalf("parseARP = %v", got)
	}
}

func TestParseDnsmasqLeases(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	data := []byte(`1700000500 aa:bb:cc:dd:ee:ff 192.168.1.23 phone 01:aa
1600000000 11:22:33:44:55:66 192.168.1.24 expired *
0 22:33:44:55:66:77 192.168.1.25 nas 01:bb
`)
	byIP, byMAC := parseDnsmasqLeases(data, now)
	if byIP["192.168.1.23"].name != "phone" || byIP["192.168.1.23"].mac != "aa:bb:cc:dd:ee:ff" {
		t.Fatalf("lease 192.168.1.23 = %+v", byIP["192.168.1.23"])
	}
	if _, ok := byIP["192.168.1.24"]; ok {
		t.Fatal("expired lease must be skipped")
	}
	if byIP["192.168.1.25"].name != "nas" {
		t.Fatalf("lease 192.168.1.25 = %+v", byIP["192.168.1.25"])
	}
	if byMAC["22:33:44:55:66:77"] != "nas" {
		t.Fatalf("byMAC = %v", byMAC)
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func arpFile(t *testing.T, entries string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "arp")
	writeFile(t, path, "IP address HW type Flags HW address Mask Device\n"+entries)
	return path
}

func testSubnets() []*net.IPNet {
	return []*net.IPNet{{
		IP:   net.IPv4(192, 168, 1, 0).To4(),
		Mask: net.CIDRMask(24, 32),
	}}
}

func TestResolveReadsARPAndCaches(t *testing.T) {
	path := arpFile(t, "192.168.1.23 0x1 0x2 aa:bb:cc:dd:ee:ff * eth0\n")
	now := time.Unix(1_700_000_000, 0)
	resolver := New(Options{
		ARPPath: path,
		Now:     func() time.Time { return now },
		Subnets: testSubnets,
	})
	got := resolver.Resolve("192.168.1.23")
	if got.IP != "192.168.1.23" || got.MAC != "aa:bb:cc:dd:ee:ff" || !got.LAN {
		t.Fatalf("Resolve = %+v", got)
	}

	// Cached result must survive a rewritten table until the TTL expires.
	writeFile(t, path, "IP address HW type Flags HW address Mask Device\n")
	if got := resolver.Resolve("192.168.1.23"); got.MAC != "aa:bb:cc:dd:ee:ff" {
		t.Fatalf("cached Resolve = %+v", got)
	}
	now = now.Add(2 * time.Minute)
	if got := resolver.Resolve("192.168.1.23"); got.MAC != "" {
		t.Fatalf("expired Resolve = %+v", got)
	}
}

func TestResolveUsesLeaseMACWhenARPIsMissing(t *testing.T) {
	dir := t.TempDir()
	leases := filepath.Join(dir, "leases")
	writeFile(t, leases, "0 aa:bb:cc:dd:ee:ff 192.168.1.40 tablet 01:aa\n")
	resolver := New(Options{
		ARPPath:    filepath.Join(dir, "missing-arp"),
		LeasePaths: []string{leases},
		Subnets:    testSubnets,
	})
	got := resolver.Resolve("192.168.1.40")
	if got.MAC != "aa:bb:cc:dd:ee:ff" || got.Name != "tablet" || !got.LAN {
		t.Fatalf("Resolve = %+v", got)
	}
}

func TestResolveProbesUnknownLocalClientOnce(t *testing.T) {
	path := arpFile(t, "")
	var probes atomic.Int32
	probed := make(chan string, 4)
	resolver := New(Options{
		ARPPath: path,
		Subnets: testSubnets,
		Probe: func(ip string) {
			probes.Add(1)
			probed <- ip
			_ = os.WriteFile(path, []byte("IP address HW type Flags HW address Mask Device\n192.168.1.77 0x1 0x2 11:22:33:44:55:66 * eth0\n"), 0o600)
		},
	})
	if got := resolver.Resolve("192.168.1.77"); got.MAC != "" {
		t.Fatalf("first Resolve should miss: %+v", got)
	}
	if got := resolver.Resolve("192.168.1.77"); got.MAC != "" {
		t.Fatalf("second Resolve before probe settles should miss: %+v", got)
	}
	select {
	case ip := <-probed:
		if ip != "192.168.1.77" {
			t.Fatalf("probed %q", ip)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("probe was not scheduled")
	}
	if probes.Load() != 1 {
		t.Fatalf("probes = %d, want 1 (rate limited)", probes.Load())
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if got := resolver.Resolve("192.168.1.77"); got.MAC == "11:22:33:44:55:66" {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("probe result never appeared in the resolver")
}

func TestResolveRemoteClientDoesNotProbe(t *testing.T) {
	var probes atomic.Int32
	resolver := New(Options{
		ARPPath: filepath.Join(t.TempDir(), "arp"),
		Subnets: testSubnets,
		Probe: func(string) {
			probes.Add(1)
		},
	})
	got := resolver.Resolve("10.1.2.3")
	if got.LAN || got.MAC != "" {
		t.Fatalf("remote Resolve = %+v", got)
	}
	time.Sleep(100 * time.Millisecond)
	if probes.Load() != 0 {
		t.Fatalf("probes = %d, want 0 for a remote client", probes.Load())
	}
}

func TestResolveReverseLookup(t *testing.T) {
	names := make(chan string, 1)
	resolver := New(Options{
		ARPPath: filepath.Join(t.TempDir(), "arp"),
		Subnets: testSubnets,
		LookupAddr: func(ip string) (string, error) {
			names <- ip
			return "phone", nil
		},
	})
	resolver.Resolve("192.168.1.90")
	select {
	case ip := <-names:
		if ip != "192.168.1.90" {
			t.Fatalf("lookup ip = %q", ip)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("reverse lookup was not scheduled")
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if got := resolver.Resolve("192.168.1.90"); got.Name == "phone" {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("reverse lookup result never appeared")
}

func TestResolveLoopbackAndHostPort(t *testing.T) {
	resolver := New(Options{Subnets: testSubnets})
	got := resolver.Resolve("127.0.0.1:54321")
	if got.IP != "127.0.0.1" || !got.LAN || got.Name != "本机" || got.MAC != "" {
		t.Fatalf("loopback Resolve = %+v", got)
	}
	if got := resolver.Resolve(""); got.IP != "" {
		t.Fatalf("empty Resolve = %+v", got)
	}
	if got := resolver.Resolve("not-an-ip"); got.IP != "" {
		t.Fatalf("invalid Resolve = %+v", got)
	}
}
