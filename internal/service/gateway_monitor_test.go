package service

import (
	"testing"
	"time"

	"clashrev/internal/core"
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
			Host:            "example.com",
			DestinationPort: "443",
		},
	}}
	s.observeTransparent(conns, "192.168.1.10", time.Now())
	if got := len(s.transparent.logsCopy()); got != 0 {
		t.Fatalf("active connection should not be logged yet, got %d", got)
	}
	s.observeTransparent(nil, "192.168.1.10", time.Now())
	logs := s.transparent.logsCopy()
	if len(logs) != 1 {
		t.Fatalf("closed connection logs = %d, want 1", len(logs))
	}
	if logs[0].Source != "网关" || logs[0].Client != "192.168.2.23" || logs[0].Target != "example.com:443" {
		t.Fatalf("unexpected log entry: %+v", logs[0])
	}
	if logs[0].Up != 100 || logs[0].Down != 200 {
		t.Fatalf("unexpected bytes: %+v", logs[0])
	}
	if snapshot := s.transparent.snapshot(); snapshot.Up != 100 || snapshot.Down != 200 || snapshot.Total != 1 {
		t.Fatalf("unexpected snapshot: %+v", snapshot)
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
	got := filterProxyLogs(logs, gateway.LogFilter{Limit: 10, Query: "b.example"})
	if len(got) != 1 || got[0].Source != "网关" {
		t.Fatalf("unexpected filtered logs: %+v", got)
	}
}
