package service

import (
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"clashrev/internal/core"
	"clashrev/internal/device"
	"clashrev/internal/gateway"
)

func TestObserveTransparentRecordsClosedConnection(t *testing.T) {
	s := &Service{transparent: newTransparentMonitor()}
	start := time.Now().Add(-3 * time.Second)
	conns := []core.Connection{{
		ID:       "c1",
		Upload:   100,
		Download: 200,
		Start:    start,
		Metadata: core.ConnectionMetadata{
			SourceIP:        "192.168.2.23",
			Network:         "tcp",
			Host:            "example.com",
			DestinationPort: "443",
		},
		Chains: []string{"n1", "G"},
	}}
	s.observeTransparent(conns, "192.168.1.10", time.Now())
	active := s.transparent.logsCopy()
	if len(active) != 1 {
		t.Fatalf("active connection logs = %d, want 1", len(active))
	}
	if active[0].Status != "active" || active[0].Target != "example.com:443" {
		t.Fatalf("unexpected active log entry: %+v", active[0])
	}
	s.observeTransparent(nil, "192.168.1.10", time.Now())
	logs := s.transparent.logsCopy()
	if len(logs) != 1 {
		t.Fatalf("closed connection logs = %d, want 1", len(logs))
	}
	if logs[0].Status != "ok" {
		t.Fatalf("closed connection status = %q, want ok", logs[0].Status)
	}
	if logs[0].Source != "网关" || logs[0].Client != "192.168.2.23" || logs[0].Target != "example.com:443" {
		t.Fatalf("unexpected log entry: %+v", logs[0])
	}
	if logs[0].Up != 100 || logs[0].Down != 200 {
		t.Fatalf("unexpected bytes: %+v", logs[0])
	}
	if logs[0].Protocol != "HTTPS" || logs[0].Node != "n1" || logs[0].Group != "G" || logs[0].Chain != "G → n1" {
		t.Fatalf("unexpected protocol/node/chain: %+v", logs[0])
	}
	if snapshot := s.transparent.snapshot(); snapshot.Up != 100 || snapshot.Down != 200 || snapshot.Total != 1 {
		t.Fatalf("unexpected snapshot: %+v", snapshot)
	}
}

func TestObserveTransparentUpdatesActiveRow(t *testing.T) {
	s := &Service{transparent: newTransparentMonitor()}
	start := time.Now().Add(-2 * time.Second)
	base := core.Connection{
		ID:       "c1",
		Start:    start,
		Upload:   100,
		Download: 200,
		Metadata: core.ConnectionMetadata{
			SourceIP:        "192.168.2.23",
			Network:         "tcp",
			Host:            "example.com",
			DestinationPort: "443",
		},
		Chains: []string{"n1", "G"},
	}
	s.observeTransparent([]core.Connection{base}, "192.168.1.10", time.Now())
	base.Upload = 150
	base.Download = 260
	s.observeTransparent([]core.Connection{base}, "192.168.1.10", time.Now())

	logs := s.transparent.logsCopy()
	if len(logs) != 1 {
		t.Fatalf("active logs = %d, want 1", len(logs))
	}
	if logs[0].Status != "active" || logs[0].Up != 150 || logs[0].Down != 260 {
		t.Fatalf("active row was not updated in place: %+v", logs[0])
	}
}

func TestObserveTransparentSkipsLoopbackAndGateway(t *testing.T) {
	s := &Service{transparent: newTransparentMonitor()}
	conns := []core.Connection{
		{ID: "loop", Metadata: core.ConnectionMetadata{SourceIP: "127.0.0.1", Host: "a"}},
		{ID: "host", Metadata: core.ConnectionMetadata{SourceIP: "192.168.1.10", Host: "b"}},
		{ID: "lan", Metadata: core.ConnectionMetadata{SourceIP: "192.168.2.23", Host: "c"}},
	}
	s.observeTransparent(conns, "192.168.1.10", time.Now())
	if snapshot := s.transparent.snapshot(); snapshot.Active != 1 {
		t.Fatalf("active = %d, want 1", snapshot.Active)
	}
}

func TestMergeTrafficSamples(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	left := []gateway.TrafficSample{{At: now, Up: 1, Down: 2, Connections: 1}}
	right := []gateway.TrafficSample{{At: now, Up: 3, Down: 4, Connections: 2}}
	merged := mergeTrafficSamples(left, right)
	if len(merged) != 1 || merged[0].Up != 4 || merged[0].Down != 6 || merged[0].Connections != 3 {
		t.Fatalf("unexpected merged samples: %+v", merged)
	}
}

func TestFilterProxyLogsBySourceAndQuery(t *testing.T) {
	logs := []gateway.LogEntry{
		{ID: 1, At: time.Now(), Source: "代理", User: "alice", Target: "a.example:443", Status: "ok"},
		{ID: 2, At: time.Now().Add(time.Second), Source: "网关", User: "网关", Target: "b.example:443", Status: "ok"},
	}
	got, total := filterProxyLogs(logs, gateway.LogFilter{Limit: 10, Query: "b.example"})
	if len(got) != 1 || got[0].Source != "网关" || total != 1 {
		t.Fatalf("unexpected filtered logs: %+v total=%d", got, total)
	}
	got, total = filterProxyLogs(logs, gateway.LogFilter{Limit: 10, Source: "代理"})
	if len(got) != 1 || got[0].Source != "代理" || total != 1 {
		t.Fatalf("unexpected source-filtered logs: %+v total=%d", got, total)
	}
}

func TestObserveRoutesIndexesLoopbackChains(t *testing.T) {
	s := &Service{transparent: newTransparentMonitor()}
	now := time.Now()
	s.transparent.observeRoutes([]core.Connection{{
		ID: "loop",
		Metadata: core.ConnectionMetadata{
			SourceIP:        "127.0.0.1",
			Network:         "tcp",
			Host:            "example.com",
			DestinationPort: "443",
		},
		Chains: []string{"🇯🇵 日本 01", "Proxy"},
	}}, now)

	entry := gateway.LogEntry{Target: "example.com:443"}
	if !s.enrichLogRoute(&entry) {
		t.Fatal("enrichLogRoute did not find the observed route")
	}
	if entry.Node != "🇯🇵 日本 01" || entry.Group != "Proxy" || entry.Chain != "Proxy → 🇯🇵 日本 01" || entry.Protocol != "HTTPS" {
		t.Fatalf("enriched route = %+v", entry)
	}
	if _, ok := s.transparent.lookupRoute("other.example:443"); ok {
		t.Fatal("unexpected route for unknown host")
	}
}

func TestChainSummaryTrimsEmptyHops(t *testing.T) {
	node, group, chain := chainSummary([]string{" n1 ", "", "G"})
	if node != "n1" || group != "G" || chain != "G → n1" {
		t.Fatalf("chain summary = %q / %q / %q", node, group, chain)
	}
	if node, group, chain := chainSummary(nil); node != "" || group != "" || chain != "" {
		t.Fatalf("empty chain summary = %q / %q / %q", node, group, chain)
	}
}

func TestChainSummaryKeepsFullMultiLevelPath(t *testing.T) {
	node, group, chain := chainSummary([]string{"🇭🇰 香港 01", "🇭🇰 香港", "🚀 节点选择"})
	if node != "🇭🇰 香港 01" || group != "🚀 节点选择" {
		t.Fatalf("node/group = %q / %q", node, group)
	}
	if chain != "🚀 节点选择 → 🇭🇰 香港 → 🇭🇰 香港 01" {
		t.Fatalf("full chain = %q", chain)
	}
}

func TestObserveTransparentFillsGroupWhenChainExpands(t *testing.T) {
	s := &Service{transparent: newTransparentMonitor()}
	conn := core.Connection{
		ID:    "c1",
		Start: time.Now().Add(-time.Second),
		Metadata: core.ConnectionMetadata{
			SourceIP:        "192.168.2.23",
			Network:         "tcp",
			Host:            "example.com",
			DestinationPort: "443",
		},
		Chains: []string{"n1"},
	}
	s.observeTransparent([]core.Connection{conn}, "192.168.1.10", time.Now())
	conn.Chains = []string{"n1", "G"}
	s.observeTransparent([]core.Connection{conn}, "192.168.1.10", time.Now())
	logs := s.transparent.logsCopy()
	if len(logs) != 1 || logs[0].Node != "n1" || logs[0].Group != "G" || logs[0].Chain != "G → n1" {
		t.Fatalf("expanded chain was not applied: %+v", logs)
	}
}

func TestFilterProxyLogsPaginates(t *testing.T) {
	logs := []gateway.LogEntry{
		{ID: 1, At: time.Now().Add(-3 * time.Second), User: "alice", Status: "ok"},
		{ID: 2, At: time.Now().Add(-2 * time.Second), User: "alice", Status: "ok"},
		{ID: 3, At: time.Now().Add(-time.Second), User: "alice", Status: "ok"},
	}
	first, total := filterProxyLogs(logs, gateway.LogFilter{Offset: 0, Limit: 2})
	if total != 3 || len(first) != 2 || first[0].ID != 3 || first[1].ID != 2 {
		t.Fatalf("first page = %+v total=%d", first, total)
	}
	second, total := filterProxyLogs(logs, gateway.LogFilter{Offset: 2, Limit: 2})
	if total != 3 || len(second) != 1 || second[0].ID != 1 {
		t.Fatalf("second page = %+v total=%d", second, total)
	}
	if _, total := filterProxyLogs(logs, gateway.LogFilter{Offset: 9, Limit: 2}); total != 3 {
		t.Fatalf("offset past end total=%d", total)
	}
}

func TestObserveTransparentEnrichesDeviceIdentity(t *testing.T) {
	arp := filepath.Join(t.TempDir(), "arp")
	if err := os.WriteFile(arp, []byte("IP address HW type Flags HW address Mask Device\n192.168.2.23 0x1 0x2 aa:bb:cc:dd:ee:ff * eth0\n"), 0o600); err != nil {
		t.Fatalf("write arp: %v", err)
	}
	resolver := device.New(device.Options{
		ARPPath: arp,
		Subnets: func() []*net.IPNet {
			return []*net.IPNet{{IP: net.IPv4(192, 168, 2, 0).To4(), Mask: net.CIDRMask(24, 32)}}
		},
	})
	s := &Service{transparent: newTransparentMonitor(), devices: resolver}
	start := time.Now().Add(-2 * time.Second)
	s.observeTransparent([]core.Connection{{
		ID:     "c1",
		Start:  start,
		Upload: 10, Download: 20,
		Metadata: core.ConnectionMetadata{SourceIP: "192.168.2.23", Host: "example.com", DestinationPort: "443"},
	}}, "192.168.1.10", time.Now())
	s.observeTransparent(nil, "192.168.1.10", time.Now())

	logs := s.transparent.logsCopy()
	if len(logs) != 1 {
		t.Fatalf("logs = %d", len(logs))
	}
	if logs[0].ClientMAC != "aa:bb:cc:dd:ee:ff" || logs[0].ClientScope != "lan" {
		t.Fatalf("device fields = %+v", logs[0])
	}
}

func TestEnrichLogIdentityStripsPort(t *testing.T) {
	arp := filepath.Join(t.TempDir(), "arp")
	if err := os.WriteFile(arp, []byte("IP address HW type Flags HW address Mask Device\n192.168.2.30 0x1 0x2 11:22:33:44:55:66 * eth0\n"), 0o600); err != nil {
		t.Fatalf("write arp: %v", err)
	}
	s := &Service{devices: device.New(device.Options{ARPPath: arp, Subnets: func() []*net.IPNet { return nil }})}
	entry := gateway.LogEntry{Client: "192.168.2.30:51234"}
	s.enrichLogIdentity(&entry)
	if entry.ClientMAC != "11:22:33:44:55:66" || entry.ClientScope != "wan" {
		t.Fatalf("enriched entry = %+v", entry)
	}
}
