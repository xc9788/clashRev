// Package store persists application state and source snapshots using atomic
// file replacement. It intentionally has no external database dependency so
// ClashRev remains a single portable binary.
package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"clashrev/internal/model"
)

var idPattern = regexp.MustCompile(`^[a-zA-Z0-9_-]{4,80}$`)

// Store is a filesystem-backed state store.
type Store struct {
	dir       string
	snapDir   string
	statePath string
}

// Open ensures the data directory exists with private permissions.
func Open(dir string) (*Store, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("data directory is empty")
	}
	s := &Store{
		dir:       dir,
		snapDir:   filepath.Join(dir, "snapshots"),
		statePath: filepath.Join(dir, "state.json"),
	}
	if err := os.MkdirAll(s.snapDir, 0o700); err != nil {
		return nil, fmt.Errorf("create data directory: %w", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, fmt.Errorf("secure data directory: %w", err)
	}
	return s, nil
}

// Load reads state.json and all snapshots. A missing state file is treated as
// a fresh installation.
func (s *Store) Load() (model.State, map[string]*model.Snapshot, error) {
	state := model.State{
		Version: model.StateVersion,
		Health:  make(map[string]model.Health),
	}
	raw, err := os.ReadFile(s.statePath)
	switch {
	case err == nil:
		if err := json.Unmarshal(raw, &state); err != nil {
			return model.State{}, nil, fmt.Errorf("parse %s: %w", s.statePath, err)
		}
	case errors.Is(err, fs.ErrNotExist):
		// fresh install
	default:
		return model.State{}, nil, fmt.Errorf("read %s: %w", s.statePath, err)
	}
	if state.Version == 0 {
		state.Version = model.StateVersion
	}
	if state.Version > model.StateVersion {
		return model.State{}, nil, fmt.Errorf("state version %d is newer than supported version %d", state.Version, model.StateVersion)
	}
	if state.Health == nil {
		state.Health = make(map[string]model.Health)
	}
	if state.Sources == nil {
		state.Sources = []model.Source{}
	}
	if state.Profiles == nil {
		state.Profiles = []model.Profile{}
	}

	snapshots := make(map[string]*model.Snapshot)
	entries, err := os.ReadDir(s.snapDir)
	if err != nil {
		return model.State{}, nil, fmt.Errorf("read snapshots: %w", err)
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		id := strings.TrimSuffix(entry.Name(), ".json")
		if !idPattern.MatchString(id) {
			continue
		}
		path := filepath.Join(s.snapDir, entry.Name())
		raw, err := os.ReadFile(path)
		if err != nil {
			return model.State{}, nil, fmt.Errorf("read snapshot %s: %w", id, err)
		}
		var snap model.Snapshot
		if err := json.Unmarshal(raw, &snap); err != nil {
			// A corrupt snapshot should not prevent the control panel from
			// starting. The next refresh replaces it.
			continue
		}
		if snap.SourceID == "" || len(snap.Proxies) == 0 {
			continue
		}
		if snap.SourceID != id {
			snap.SourceID = id
		}
		normalizeSnapshot(&snap)
		snapshots[id] = &snap
	}
	return state, snapshots, nil
}

// normalizeSnapshot repairs numeric types that encoding/json decodes as
// float64. The in-memory proxy contract (used by the health checker and node
// inventory) expects a plain int port.
func normalizeSnapshot(snap *model.Snapshot) {
	for _, proxy := range snap.Proxies {
		if proxy == nil {
			continue
		}
		if raw, ok := proxy["port"]; ok {
			switch value := raw.(type) {
			case float64:
				if value == float64(int(value)) {
					proxy["port"] = int(value)
				}
			case int64:
				proxy["port"] = int(value)
			case uint64:
				proxy["port"] = int(value)
			}
		}
	}
}

// SaveState writes state atomically and fsyncs it before renaming.
func (s *Store) SaveState(state model.State) error {
	state.Version = model.StateVersion
	if state.UpdatedAt.IsZero() {
		state.UpdatedAt = time.Now()
	}
	return writeJSONAtomic(s.statePath, state, 0o600)
}

// SaveSnapshot writes one source snapshot atomically.
func (s *Store) SaveSnapshot(snap model.Snapshot) error {
	if !idPattern.MatchString(snap.SourceID) {
		return fmt.Errorf("invalid source id %q", snap.SourceID)
	}
	return writeJSONAtomic(filepath.Join(s.snapDir, snap.SourceID+".json"), snap, 0o600)
}

// DeleteSnapshot removes a snapshot, ignoring a missing file.
func (s *Store) DeleteSnapshot(sourceID string) error {
	if !idPattern.MatchString(sourceID) {
		return fmt.Errorf("invalid source id %q", sourceID)
	}
	err := os.Remove(filepath.Join(s.snapDir, sourceID+".json"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// SnapshotIDs lists persisted snapshots, primarily for maintenance tooling.
func (s *Store) SnapshotIDs() ([]string, error) {
	entries, err := os.ReadDir(s.snapDir)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		ids = append(ids, strings.TrimSuffix(entry.Name(), ".json"))
	}
	sort.Strings(ids)
	return ids, nil
}

// Dir reports the data directory path.
func (s *Store) Dir() string { return s.dir }

func writeJSONAtomic(path string, value any, mode fs.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".clashrev-*")
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)

	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return fmt.Errorf("chmod temp file: %w", err)
	}
	enc := json.NewEncoder(tmp)
	enc.SetIndent("", "  ")
	if err := enc.Encode(value); err != nil {
		tmp.Close()
		return fmt.Errorf("encode json: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("sync temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp file: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("replace %s: %w", path, err)
	}
	// Best effort directory fsync for crash consistency.
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}
