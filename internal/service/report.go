package service

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"clashrev/internal/builder"
	"clashrev/internal/model"
	"clashrev/internal/region"
)

// Report is the health-check card used by the control panel and the CLI.
type Report struct {
	GeneratedAt time.Time      `json:"generated_at"`
	Score       int            `json:"score"`
	Grade       string         `json:"grade"`
	Overview    Overview       `json:"overview"`
	Sources     []SourceReport `json:"sources"`
	Profiles    []ProfileView  `json:"profiles"`
	Regions     []RegionReport `json:"regions"`
	Cemetery    CemeteryReport `json:"cemetery"`
	Warnings    []string       `json:"warnings"`
}

// SourceReport aggregates node quality and churn for one upstream source.
type SourceReport struct {
	ID              string     `json:"id"`
	Name            string     `json:"name"`
	Kind            string     `json:"kind"`
	Status          string     `json:"status"`
	Enabled         bool       `json:"enabled"`
	Rank            int        `json:"rank"`
	Score           int        `json:"score"`
	Grade           string     `json:"grade"`
	Nodes           int        `json:"nodes"`
	Alive           int        `json:"alive"`
	Dead            int        `json:"dead"`
	Unverified      int        `json:"unverified"`
	Pending         int        `json:"pending"`
	AliveRate       float64    `json:"alive_rate"`
	MedianLatencyMS int64      `json:"median_latency_ms"`
	P95LatencyMS    int64      `json:"p95_latency_ms"`
	Stability       float64    `json:"stability"`
	Added7d         int        `json:"added_7d"`
	Removed7d       int        `json:"removed_7d"`
	ExpiresAt       *time.Time `json:"expires_at,omitempty"`
	ExpireDays      int        `json:"expire_days,omitempty"`
	TrafficTotal    int64      `json:"traffic_total,omitempty"`
	TrafficUsed     int64      `json:"traffic_used,omitempty"`
	LastSuccessAt   *time.Time `json:"last_success_at,omitempty"`
	LastError       string     `json:"last_error,omitempty"`
	UsedBy          int        `json:"used_by"`
}

// RegionReport aggregates region coverage and average latency.
type RegionReport struct {
	Code         string `json:"code"`
	Name         string `json:"name"`
	Flag         string `json:"flag"`
	Total        int    `json:"total"`
	Alive        int    `json:"alive"`
	AvgLatencyMS int64  `json:"avg_latency_ms,omitempty"`
}

// CemeteryReport is the recent node graveyard and churn summary.
type CemeteryReport struct {
	Total    int              `json:"total"`
	Recent7d int              `json:"recent_7d"`
	Records  []CemeteryRecord `json:"records"`
}

// CemeteryRecord is one node that disappeared from its source.
type CemeteryRecord struct {
	Fingerprint   string        `json:"fingerprint"`
	Name          string        `json:"name"`
	SourceID      string        `json:"source_id"`
	SourceName    string        `json:"source_name"`
	Type          string        `json:"type"`
	Country       model.Country `json:"country"`
	FirstSeen     time.Time     `json:"first_seen"`
	LastSeen      time.Time     `json:"last_seen"`
	LastAliveAt   *time.Time    `json:"last_alive_at,omitempty"`
	LastLatencyMS int64         `json:"last_latency_ms,omitempty"`
	DisappearedAt time.Time     `json:"disappeared_at"`
	AliveDays     int           `json:"alive_days"`
}

type sourceQuality struct {
	nodes, alive, dead, unverified, pending int
	latencies                               []int64
	stabilitySum                            float64
	stabilityCount                          int
}

// Report builds one consistent snapshot of subscription health, node quality,
// churn and the recent graveyard without touching the network.
func (s *Service) Report() Report {
	now := s.now()
	bootstrap := s.BootstrapData()
	state, snapshots := s.snapshotState()

	sources := make([]SourceReport, 0, len(bootstrap.Sources))
	for _, view := range bootstrap.Sources {
		quality := analyzeSourceQuality(snapshots[view.ID], state.Health)
		report := SourceReport{
			ID:              view.ID,
			Name:            view.Name,
			Kind:            view.Kind,
			Status:          view.Status,
			Enabled:         view.Enabled,
			Nodes:           quality.nodes,
			Alive:           quality.alive,
			Dead:            quality.dead,
			Unverified:      quality.unverified,
			Pending:         quality.pending,
			MedianLatencyMS: percentileLatency(quality.latencies, 0.5),
			P95LatencyMS:    percentileLatency(quality.latencies, 0.95),
			ExpiresAt:       view.ExpiresAt,
			LastSuccessAt:   view.LastSuccessAt,
			LastError:       view.LastError,
			UsedBy:          view.UsedBy,
		}
		if quality.nodes > 0 {
			report.AliveRate = float64(quality.alive) / float64(quality.nodes)
		}
		if quality.stabilityCount > 0 {
			report.Stability = quality.stabilitySum / float64(quality.stabilityCount)
		}
		if view.UserInfo != nil {
			report.TrafficTotal = view.UserInfo.Total
			report.TrafficUsed = view.UserInfo.Upload + view.UserInfo.Download
		}
		if view.ExpiresAt != nil {
			report.ExpireDays = int(view.ExpiresAt.Sub(now).Hours() / 24)
		}
		report.Added7d, report.Removed7d = sourceChurn(state.NodeHistory, view.ID, now)
		report.Score = sourceScore(report, now)
		report.Grade = gradeFor(report.Score)
		sources = append(sources, report)
	}
	sort.SliceStable(sources, func(i, j int) bool {
		if sources[i].Score != sources[j].Score {
			return sources[i].Score > sources[j].Score
		}
		if sources[i].Alive != sources[j].Alive {
			return sources[i].Alive > sources[j].Alive
		}
		return sources[i].Name < sources[j].Name
	})
	for index := range sources {
		sources[index].Rank = index + 1
	}

	report := Report{
		GeneratedAt: now,
		Overview:    bootstrap.Overview,
		Sources:     sources,
		Profiles:    bootstrap.Profiles,
		Regions:     buildRegionReports(snapshots, state.Health),
		Warnings:    []string{},
	}
	report.Score = reportScore(sources)
	report.Grade = gradeFor(report.Score)
	report.Cemetery = buildCemetery(state.NodeHistory, now)
	report.Warnings = reportWarnings(sources, bootstrap.Profiles, report.Overview, now)
	if gw := s.GatewayStatus(); gw.Enabled && len(gw.IPv6) > 0 && !gw.IPv6Block {
		report.Warnings = append(report.Warnings, fmt.Sprintf(
			"透明网关只接管 IPv4，但入口网卡 %s 上检测到 IPv6（%s）。下游设备访问支持 IPv6 的国内站点（B 站/淘宝/抖音等）会绕过网关直连，建议开启「阻断局域网 IPv6」或关闭下游路由器的 IPv6。",
			gw.Interface, strings.Join(gw.IPv6, "、")))
	}
	return report
}

func analyzeSourceQuality(snapshot *model.Snapshot, healthMap map[string]model.Health) sourceQuality {
	if snapshot == nil {
		return sourceQuality{}
	}
	seen := make(map[string]struct{}, len(snapshot.Proxies))
	quality := sourceQuality{}
	for _, proxy := range snapshot.Proxies {
		fingerprint := builder.Fingerprint(proxy)
		if _, ok := seen[fingerprint]; ok {
			continue
		}
		seen[fingerprint] = struct{}{}
		quality.nodes++
		health, ok := healthMap[fingerprint]
		switch {
		case !ok || !health.Checked():
			quality.pending++
		case health.Alive:
			quality.alive++
		case health.Unverified:
			quality.unverified++
		default:
			quality.dead++
		}
		if health.Checked() && !health.Unverified {
			quality.stabilitySum += health.SuccessRate()
			quality.stabilityCount++
		}
		if health.Alive && health.LatencyMS > 0 {
			quality.latencies = append(quality.latencies, health.LatencyMS)
		}
	}
	return quality
}

func percentileLatency(values []int64, percentile float64) int64 {
	if len(values) == 0 {
		return 0
	}
	copied := append([]int64(nil), values...)
	sort.Slice(copied, func(i, j int) bool { return copied[i] < copied[j] })
	index := int(percentile * float64(len(copied)))
	if index >= len(copied) {
		index = len(copied) - 1
	}
	return copied[index]
}

func sourceScore(report SourceReport, now time.Time) int {
	if report.Nodes == 0 {
		return 0
	}
	score := report.AliveRate * 45
	score += report.Stability * 25
	latencyScore := 1 - float64(report.MedianLatencyMS)/500
	if latencyScore < 0 {
		latencyScore = 0
	}
	if report.MedianLatencyMS <= 0 {
		latencyScore = 0
	}
	score += latencyScore * 20
	if report.LastSuccessAt != nil {
		age := now.Sub(*report.LastSuccessAt)
		switch {
		case age <= 24*time.Hour:
			score += 10
		case age <= 72*time.Hour:
			score += 7
		case age <= 7*24*time.Hour:
			score += 4
		}
	}
	if report.Status == "expired" {
		score -= 20
	}
	if report.Status == "error" {
		score -= 10
	}
	if score < 0 {
		score = 0
	}
	if score > 100 {
		score = 100
	}
	return int(score)
}

func reportScore(sources []SourceReport) int {
	total := 0
	count := 0
	for _, source := range sources {
		if !source.Enabled {
			continue
		}
		total += source.Score
		count++
	}
	if count == 0 {
		return 0
	}
	return total / count
}

func gradeFor(score int) string {
	switch {
	case score >= 90:
		return "A"
	case score >= 75:
		return "B"
	case score >= 60:
		return "C"
	case score >= 40:
		return "D"
	default:
		return "E"
	}
}

func sourceChurn(history map[string]model.NodeRecord, sourceID string, now time.Time) (added, removed int) {
	cutoff := now.Add(-7 * 24 * time.Hour)
	for _, record := range history {
		if record.SourceID != sourceID {
			continue
		}
		if record.FirstSeen.After(cutoff) {
			added++
		}
		if record.DisappearedAt != nil && record.DisappearedAt.After(cutoff) {
			removed++
		}
	}
	return added, removed
}

func buildRegionReports(snapshots map[string]*model.Snapshot, healthMap map[string]model.Health) []RegionReport {
	type accumulator struct {
		report RegionReport
		sum    int64
		count  int
	}
	seen := make(map[string]struct{})
	regions := make(map[string]*accumulator)
	for _, snapshot := range snapshots {
		for _, proxy := range snapshot.Proxies {
			fingerprint := builder.Fingerprint(proxy)
			if _, ok := seen[fingerprint]; ok {
				continue
			}
			seen[fingerprint] = struct{}{}
			name, _ := proxy["name"].(string)
			country := region.Infer(name)
			acc, ok := regions[country.Code]
			if !ok {
				acc = &accumulator{report: RegionReport{Code: country.Code, Name: country.Name, Flag: country.Flag}}
				regions[country.Code] = acc
			}
			acc.report.Total++
			health := healthMap[fingerprint]
			if health.Alive {
				acc.report.Alive++
				if health.LatencyMS > 0 {
					acc.sum += health.LatencyMS
					acc.count++
				}
			}
		}
	}
	out := make([]RegionReport, 0, len(regions))
	for _, acc := range regions {
		if acc.count > 0 {
			acc.report.AvgLatencyMS = acc.sum / int64(acc.count)
		}
		out = append(out, acc.report)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Alive != out[j].Alive {
			return out[i].Alive > out[j].Alive
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func buildCemetery(history map[string]model.NodeRecord, now time.Time) CemeteryReport {
	report := CemeteryReport{Records: []CemeteryRecord{}}
	cutoff := now.Add(-7 * 24 * time.Hour)
	records := make([]CemeteryRecord, 0)
	for fingerprint, record := range history {
		if record.DisappearedAt == nil {
			continue
		}
		report.Total++
		if record.DisappearedAt.After(cutoff) {
			report.Recent7d++
		}
		records = append(records, CemeteryRecord{
			Fingerprint:   fingerprint,
			Name:          record.Name,
			SourceID:      record.SourceID,
			SourceName:    record.SourceName,
			Type:          record.Type,
			Country:       record.Country,
			FirstSeen:     record.FirstSeen,
			LastSeen:      record.LastSeen,
			LastAliveAt:   record.LastAliveAt,
			LastLatencyMS: record.LastLatencyMS,
			DisappearedAt: *record.DisappearedAt,
			AliveDays:     record.AliveDays(now),
		})
	}
	sort.SliceStable(records, func(i, j int) bool {
		return records[i].DisappearedAt.After(records[j].DisappearedAt)
	})
	if len(records) > 30 {
		records = records[:30]
	}
	report.Records = records
	return report
}

func reportWarnings(sources []SourceReport, profiles []ProfileView, overview Overview, now time.Time) []string {
	warnings := make([]string, 0, 8)
	if overview.Sources == 0 {
		return append(warnings, "还没有订阅源，先添加一个 Clash 订阅地址或导入文件。")
	}
	if overview.Alive == 0 {
		warnings = append(warnings, "当前没有可用节点，输出配置会退回仅直连的兜底配置。")
	}
	for _, source := range sources {
		if source.Status == "error" {
			warnings = append(warnings, fmt.Sprintf("「%s」最近一次拉取失败：%s", source.Name, trimMessage(source.LastError)))
		}
		if source.Status == "expired" {
			warnings = append(warnings, fmt.Sprintf("「%s」订阅已过期，自动刷新已暂停。", source.Name))
		}
		if source.Enabled && source.Nodes > 0 && source.AliveRate < 0.5 {
			warnings = append(warnings, fmt.Sprintf("「%s」存活率只有 %.0f%%，建议检查节点或机场状态。", source.Name, source.AliveRate*100))
		}
		if source.ExpireDays > 0 && source.ExpireDays <= 3 {
			warnings = append(warnings, fmt.Sprintf("「%s」将在 %d 天内到期。", source.Name, source.ExpireDays))
		}
		if source.Removed7d > 0 && source.Nodes > 0 && source.Removed7d*2 > source.Nodes {
			warnings = append(warnings, fmt.Sprintf("「%s」近 7 天消失 %d 个节点，机场可能正在换血。", source.Name, source.Removed7d))
		}
	}
	for _, profile := range profiles {
		if profile.Enabled && !profile.Ready {
			warnings = append(warnings, fmt.Sprintf("输出订阅「%s」当前没有可输出的节点。", profile.Name))
		}
	}
	return warnings
}
