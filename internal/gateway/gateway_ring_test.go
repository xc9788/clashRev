package gateway

import (
	"testing"
	"time"
)

func logTestEntry() *connInfo {
	info := &connInfo{
		start:    time.Now(),
		client:   "127.0.0.1:12345",
		user:     "alice",
		target:   "example.test:443",
		protocol: "HTTPS",
		status:   "ok",
	}
	info.up.Add(1)
	info.down.Add(1)
	return info
}

func TestLogRingKeepsNewestEntries(t *testing.T) {
	server := New(Options{}, nil)
	total := maxGatewayLogs + 500
	for i := 1; i <= total; i++ {
		server.finishConnection(logTestEntry())
	}

	logs := server.Logs(LogFilter{Limit: 5000}) // clamped to maxGatewayLogs
	if len(logs) != maxGatewayLogs {
		t.Fatalf("len(logs) = %d, want %d", len(logs), maxGatewayLogs)
	}
	if logs[0].ID != int64(total) {
		t.Fatalf("newest id = %d, want %d", logs[0].ID, total)
	}
	if want := int64(total - maxGatewayLogs + 1); logs[len(logs)-1].ID != want {
		t.Fatalf("oldest id = %d, want %d", logs[len(logs)-1].ID, want)
	}
	for i := 1; i < len(logs); i++ {
		if logs[i].ID != logs[i-1].ID-1 {
			t.Fatalf("logs not strictly descending at %d: %d then %d", i, logs[i-1].ID, logs[i].ID)
		}
	}
}

func TestLogRingPartiallyFilled(t *testing.T) {
	server := New(Options{}, nil)
	for i := 1; i <= 3; i++ {
		server.finishConnection(logTestEntry())
	}
	logs := server.Logs(LogFilter{Limit: 10})
	if len(logs) != 3 {
		t.Fatalf("len(logs) = %d, want 3", len(logs))
	}
	for i, want := range []int64{3, 2, 1} {
		if logs[i].ID != want {
			t.Fatalf("logs[%d].ID = %d, want %d", i, logs[i].ID, want)
		}
	}
	if filtered := server.Logs(LogFilter{Limit: 10, User: "bob"}); len(filtered) != 0 {
		t.Fatalf("user filter returned %d entries", len(filtered))
	}
}

func TestLogRingClearResetsOrder(t *testing.T) {
	server := New(Options{}, nil)
	for i := 1; i <= maxGatewayLogs+10; i++ {
		server.finishConnection(logTestEntry())
	}
	server.ClearLogs()
	if logs := server.Logs(LogFilter{Limit: 10}); len(logs) != 0 {
		t.Fatalf("logs after clear = %d", len(logs))
	}
	server.finishConnection(logTestEntry())
	logs := server.Logs(LogFilter{Limit: 10})
	if len(logs) != 1 {
		t.Fatalf("len(logs) after reset = %d, want 1", len(logs))
	}
	if logs[0].ID != int64(maxGatewayLogs+11) {
		t.Fatalf("id after reset = %d", logs[0].ID)
	}
}
