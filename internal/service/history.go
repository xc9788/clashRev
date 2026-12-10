package service

import (
	"sort"
	"time"

	"clashrev/internal/builder"
	"clashrev/internal/model"
	"clashrev/internal/region"
)

const (
	healthHistoryRetention = 7 * 24 * time.Hour
	nodeHistoryRetention   = 180 * 24 * time.Hour
	nodeHistoryLimit       = 5000
)

// recordSnapshotLocked updates the cross-refresh node ledger. It must be called
// with s.mu held. Nodes that disappeared from this source are marked rather
// than deleted so the UI can show churn and a graveyard.
func (s *Service) recordSnapshotLocked(source model.Source, proxies []map[string]any, now time.Time) {
	if s.state.NodeHistory == nil {
		s.state.NodeHistory = make(map[string]model.NodeRecord)
	}
	current := make(map[string]struct{}, len(proxies))
	for _, proxy := range proxies {
		fingerprint := builder.Fingerprint(proxy)
		current[fingerprint] = struct{}{}
		name, _ := proxy["name"].(string)
		typ, _ := proxy["type"].(string)
		server, _ := proxy["server"].(string)
		port, _ := proxy["port"].(int)
		record := s.state.NodeHistory[fingerprint]
		if record.FirstSeen.IsZero() {
			record.FirstSeen = now
		}
		record.Fingerprint = fingerprint
		record.Name = name
		record.SourceID = source.ID
		record.SourceName = source.Name
		record.Type = typ
		record.Server = server
		record.Port = port
		record.Country = region.Infer(name)
		record.LastSeen = now
		record.DisappearedAt = nil
		s.state.NodeHistory[fingerprint] = record
	}
	liveElsewhere := s.liveNodeSourcesLocked()
	for fingerprint, record := range s.state.NodeHistory {
		if record.SourceID != source.ID {
			continue
		}
		if _, ok := current[fingerprint]; ok {
			continue
		}
		if live, ok := liveElsewhere[fingerprint]; ok {
			// The same wire endpoint is still present in another source. Move
			// the ledger entry there instead of declaring it dead.
			record.SourceID = live.ID
			record.SourceName = live.Name
			s.state.NodeHistory[fingerprint] = record
			continue
		}
		if record.DisappearedAt == nil {
			at := now
			record.DisappearedAt = &at
			s.state.NodeHistory[fingerprint] = record
		}
	}
	s.pruneNodeHistoryLocked(now)
}

// recordHealthLocked remembers the last successful probe per node.
// seedNodeHistoryLocked backfills the ledger from existing snapshots when an
// installation is upgraded from a version without node history.
func (s *Service) seedNodeHistoryLocked(now time.Time) bool {
	if s.state.NodeHistory == nil {
		s.state.NodeHistory = make(map[string]model.NodeRecord)
	}
	changed := false
	for _, source := range s.state.Sources {
		snapshot := s.snapshots[source.ID]
		if snapshot == nil {
			continue
		}
		seenAt := snapshot.FetchedAt
		if seenAt.IsZero() {
			seenAt = now
		}
		for _, proxy := range snapshot.Proxies {
			fingerprint := builder.Fingerprint(proxy)
			if _, ok := s.state.NodeHistory[fingerprint]; ok {
				continue
			}
			name, _ := proxy["name"].(string)
			typ, _ := proxy["type"].(string)
			server, _ := proxy["server"].(string)
			port, _ := proxy["port"].(int)
			record := model.NodeRecord{
				Fingerprint: fingerprint,
				Name:        name,
				SourceID:    source.ID,
				SourceName:  source.Name,
				Type:        typ,
				Server:      server,
				Port:        port,
				Country:     region.Infer(name),
				FirstSeen:   seenAt,
				LastSeen:    seenAt,
			}
			if health, ok := s.state.Health[fingerprint]; ok && health.Alive {
				record.LastAliveAt = health.CheckedAt
				record.LastLatencyMS = health.LatencyMS
			}
			s.state.NodeHistory[fingerprint] = record
			changed = true
		}
	}
	return changed
}

func (s *Service) recordHealthLocked(fingerprint string, health model.Health) {
	if !health.Alive || health.CheckedAt == nil {
		return
	}
	record, ok := s.state.NodeHistory[fingerprint]
	if !ok {
		return
	}
	at := *health.CheckedAt
	record.LastAliveAt = &at
	record.LastLatencyMS = health.LatencyMS
	s.state.NodeHistory[fingerprint] = record
}

// markSourceNodesGoneLocked marks every node from a deleted source as gone.
func (s *Service) markSourceNodesGoneLocked(sourceID string, now time.Time) {
	live := s.liveNodeSourcesLocked()
	for fingerprint, record := range s.state.NodeHistory {
		if record.SourceID != sourceID || record.DisappearedAt != nil {
			continue
		}
		if liveSource, ok := live[fingerprint]; ok {
			record.SourceID = liveSource.ID
			record.SourceName = liveSource.Name
			s.state.NodeHistory[fingerprint] = record
			continue
		}
		at := now
		record.DisappearedAt = &at
		s.state.NodeHistory[fingerprint] = record
	}
}

func (s *Service) liveNodeSourcesLocked() map[string]model.Source {
	sources := make(map[string]model.Source, len(s.state.Sources))
	for _, source := range s.state.Sources {
		sources[source.ID] = source
	}
	live := make(map[string]model.Source)
	for _, snapshot := range s.snapshots {
		if snapshot == nil {
			continue
		}
		source := sources[snapshot.SourceID]
		for _, proxy := range snapshot.Proxies {
			fingerprint := builder.Fingerprint(proxy)
			if _, ok := live[fingerprint]; !ok {
				live[fingerprint] = source
			}
		}
	}
	return live
}

func (s *Service) pruneNodeHistoryLocked(now time.Time) {
	for fingerprint, record := range s.state.NodeHistory {
		if record.DisappearedAt != nil && now.Sub(*record.DisappearedAt) > nodeHistoryRetention {
			delete(s.state.NodeHistory, fingerprint)
		}
	}
	if len(s.state.NodeHistory) <= nodeHistoryLimit {
		return
	}
	type entry struct {
		fingerprint string
		lastSeen    time.Time
	}
	entries := make([]entry, 0, len(s.state.NodeHistory))
	for fingerprint, record := range s.state.NodeHistory {
		entries = append(entries, entry{fingerprint: fingerprint, lastSeen: record.LastSeen})
	}
	sort.Slice(entries, func(i, j int) bool {
		return entries[i].lastSeen.Before(entries[j].lastSeen)
	})
	for _, item := range entries[:len(entries)-nodeHistoryLimit] {
		delete(s.state.NodeHistory, item.fingerprint)
	}
}
