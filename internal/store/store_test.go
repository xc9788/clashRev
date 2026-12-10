package store

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"clashrev/internal/model"
)

func TestSaveLoadStateAndSnapshot(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	state := model.State{
		Version: model.StateVersion,
		Sources: []model.Source{{
			ID: "abcd1234", Name: "test", URL: "https://example.com/sub?token=secret",
			Enabled: true, RefreshPolicy: model.RefreshInterval, IntervalMinutes: 60,
		}},
		Profiles: []model.Profile{{ID: "profile1", Name: "p", Token: "token", Enabled: true, SourceIDs: []string{"abcd1234"}}},
		Health:   map[string]model.Health{"fp": {Alive: true, LatencyMS: 12, CheckedAt: ptrTime(time.Now())}},
	}
	if err := st.SaveState(state); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("state mode=%o", info.Mode().Perm())
	}
	snapshot := model.Snapshot{SourceID: "abcd1234", FetchedAt: time.Now(), Proxies: []map[string]any{{"name": "n", "type": "ss", "server": "1.1.1.1", "port": 443}}}
	if err := st.SaveSnapshot(snapshot); err != nil {
		t.Fatal(err)
	}
	loaded, snapshots, err := st.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.Sources) != 1 || loaded.Sources[0].URL != state.Sources[0].URL {
		t.Fatalf("loaded state=%#v", loaded)
	}
	if len(snapshots) != 1 || len(snapshots["abcd1234"].Proxies) != 1 {
		t.Fatalf("snapshots=%#v", snapshots)
	}
	if port, ok := snapshots["abcd1234"].Proxies[0]["port"].(int); !ok || port != 443 {
		t.Fatalf("snapshot port was not normalized: %#v", snapshots["abcd1234"].Proxies[0]["port"])
	}
	if err := st.DeleteSnapshot("abcd1234"); err != nil {
		t.Fatal(err)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "snapshots", "abcd1234.json")); !os.IsNotExist(statErr) {
		t.Fatalf("snapshot still exists: %v", statErr)
	}
	if err := st.SaveSnapshot(model.Snapshot{SourceID: "../escape"}); err == nil {
		t.Fatal("expected invalid id error")
	}
}

func TestOpenMissingState(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	state, snapshots, err := st.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(state.Sources) != 0 || len(snapshots) != 0 {
		t.Fatalf("fresh state=%#v snapshots=%#v", state, snapshots)
	}
}

func ptrTime(value time.Time) *time.Time { return &value }
