package core

import (
	"cmp"
	"slices"
	"time"

	"clashrev/internal/model"
)

const (
	quicCandidateLimit  = 6
	quicFinalists       = 2
	quicFailureCooldown = 5 * time.Minute
)

// Delay history is an inexpensive screening signal. A failed health check
// costs one probe timeout, and a slow tail raises the cost of unstable nodes.
func candidateCost(history []delaySample, now time.Time) int64 {
	var delays []int64
	var failures int64
	for _, sample := range history[max(0, len(history)-5):] {
		if !sample.Time.IsZero() && now.Sub(sample.Time) > 15*time.Minute {
			continue
		}
		if sample.Delay <= 0 || sample.Delay >= 65535 {
			failures++
			continue
		}
		delays = append(delays, sample.Delay)
	}
	if len(delays) == 0 {
		return quicProbeTimeout.Milliseconds() * (1 + failures)
	}
	base := medianLatency(delays)
	jitter := (slices.Max(delays) - base) / 2
	return base + jitter + failures*quicProbeTimeout.Milliseconds()/(int64(len(delays))+failures)
}

// Rank only the overlap with the selected group. Its original smart order
// breaks close ties. A separate UDP exit is a last resort, never a TCP choice.
func quicCandidates(index map[string]proxyEntry, main mainSelection, last *QUICStatus, now time.Time) []string {
	udp := index[model.UDPGroupName]
	eligible := make(map[string]bool, len(udp.All))
	for _, name := range udp.All {
		alive := index[name].Alive
		if alive == nil || *alive {
			eligible[name] = true
		}
	}
	// A failed group health URL can mark every member down at once.
	// Keep the bounded, real protocol probes available for recovery.
	if len(eligible) == 0 {
		for _, name := range udp.All {
			eligible[name] = true
		}
	}
	members := []string{main.node}
	if main.group != "" {
		members = index[main.group].All
	}
	type candidate struct {
		name    string
		cost    int64
		cooling bool
	}
	var ranked []candidate
	for i, name := range members {
		if !eligible[name] {
			continue
		}
		// Bound the group-order preference so a fast member near the end
		// can still displace a slow one at the front.
		cost := candidateCost(index[name].History, now) + int64(50*i/len(members))
		if name == main.node {
			cost -= cost / 10
		}
		cooling := last != nil && last.failedUntil[name].After(now)
		ranked = append(ranked, candidate{name, cost, cooling})
	}
	slices.SortStableFunc(ranked, func(a, b candidate) int {
		if a.cooling != b.cooling {
			if a.cooling {
				return 1
			}
			return -1
		}
		return cmp.Compare(a.cost, b.cost)
	})
	out := make([]string, 0, quicCandidateLimit)
	// Compare an incumbent that actually passed both protocols with the
	// best challenger. A raw Fallback selection has no such guarantee.
	if last != nil && last.Shared && eligible[last.Node] && slices.Contains(members, last.Node) {
		out = append(out, last.Node)
	}
	for _, item := range ranked {
		if len(out) >= quicCandidateLimit-1 {
			break
		}
		if !slices.Contains(out, item.name) {
			out = append(out, item.name)
		}
	}
	add := func(name string) {
		if eligible[name] && len(out) < quicCandidateLimit && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	add(udp.Now)
	if len(ranked) >= quicCandidateLimit {
		add(ranked[quicCandidateLimit-1].name)
	}
	add(index[model.QUICRouteGroup].Now)
	for _, name := range udp.All {
		if len(out) == quicCandidateLimit {
			break
		}
		add(name)
	}
	return out
}

// A reliable pair wins over one that missed a request. For equally reliable
// paths, minimize the slower protocol's median and avoid small exit changes.
func betterSharedExit(next, current QUICSiteStatus, nextActive, currentActive bool) bool {
	nextHits := next.TCPHits + next.HTTP3Hits
	currentHits := current.TCPHits + current.HTTP3Hits
	if nextHits != currentHits {
		return nextHits > currentHits
	}
	nextMS := max(next.TCPMS, next.HTTP3MS)
	currentMS := max(current.TCPMS, current.HTTP3MS)
	if nextActive != currentActive {
		if nextActive {
			return currentMS*100 >= nextMS*85
		}
		return nextMS*100 < currentMS*85
	}
	return nextMS < currentMS
}
