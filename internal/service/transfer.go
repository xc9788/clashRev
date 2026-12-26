package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"clashrev/internal/model"
	"clashrev/internal/parser"
)

const (
	// SourceBundleFormat identifies a portable ClashRev source backup.
	SourceBundleFormat = "clashrev-sources"
	// SourceBundleVersion is the schema version of SourceBundle.
	SourceBundleVersion = 1
	// maxBundleSources bounds one import request.
	maxBundleSources = 500
	// maxBundleErrors bounds the per-import error list returned to the UI.
	maxBundleErrors = 20
)

// SourceBundle is the JSON document downloaded by "export all sources". It
// contains the full configuration of URL sources and the parsed proxy snapshot
// of every source, so a fresh instance can restore without contacting upstream.
type SourceBundle struct {
	Format     string         `json:"format"`
	Version    int            `json:"version"`
	ExportedAt time.Time      `json:"exported_at"`
	Sources    []BundleSource `json:"sources"`
}

// BundleSource is one source inside a SourceBundle.
type BundleSource struct {
	Name            string            `json:"name"`
	Kind            string            `json:"kind"`
	Enabled         *bool             `json:"enabled,omitempty"`
	URL             string            `json:"url,omitempty"`
	FileName        string            `json:"file_name,omitempty"`
	RefreshPolicy   string            `json:"refresh_policy,omitempty"`
	IntervalMinutes int               `json:"interval_minutes,omitempty"`
	DailyAt         string            `json:"daily_at,omitempty"`
	Headers         map[string]string `json:"headers,omitempty"`
	Proxy           string            `json:"proxy,omitempty"`
	Proxies         []map[string]any  `json:"proxies,omitempty"`
	ProxyGroups     []map[string]any  `json:"proxy_groups,omitempty"`
}

// BundleImportResult summarizes a batch restore. Imported + Skipped + Failed
// always equals the number of sources in the bundle.
type BundleImportResult struct {
	Imported int      `json:"imported"`
	Skipped  int      `json:"skipped"`
	Failed   int      `json:"failed"`
	Errors   []string `json:"errors,omitempty"`
}

type preparedBundleSource struct {
	source   model.Source
	snapshot *model.Snapshot
}

// ExportSources returns a self-contained backup of every source, including
// subscription URLs, refresh policies and parsed node snapshots. The caller is
// responsible for serving it as an admin-only attachment: it contains secrets.
func (s *Service) ExportSources() SourceBundle {
	state, snapshots := s.snapshotState()
	bundle := SourceBundle{
		Format:     SourceBundleFormat,
		Version:    SourceBundleVersion,
		ExportedAt: s.now(),
		Sources:    make([]BundleSource, 0, len(state.Sources)),
	}
	for _, source := range state.Sources {
		enabled := source.Enabled
		entry := BundleSource{
			Name:            source.Name,
			Kind:            source.Kind,
			Enabled:         &enabled,
			URL:             source.URL,
			FileName:        source.FileName,
			RefreshPolicy:   source.RefreshPolicy,
			IntervalMinutes: source.IntervalMinutes,
			DailyAt:         source.DailyAt,
			Headers:         source.Headers,
			Proxy:           source.Proxy,
		}
		if entry.Kind == "" {
			entry.Kind = model.SourceKindURL
		}
		if snapshot := snapshots[source.ID]; snapshot != nil {
			entry.Proxies = snapshot.Proxies
			entry.ProxyGroups = snapshot.ProxyGroups
		}
		bundle.Sources = append(bundle.Sources, entry)
	}
	return bundle
}

// ImportSources restores a SourceBundle. URLs are validated and re-fetched in
// the background; file sources are restored directly from their embedded
// snapshots. Duplicate URLs and identical file snapshots are skipped.
func (s *Service) ImportSources(bundle SourceBundle) (BundleImportResult, error) {
	result := BundleImportResult{Errors: []string{}}
	if bundle.Format != SourceBundleFormat {
		return result, invalid("备份文件格式不正确，请选择 ClashRev 导出的 JSON 文件")
	}
	if bundle.Version != SourceBundleVersion {
		return result, invalid("不支持的备份版本 %d", bundle.Version)
	}
	if len(bundle.Sources) == 0 {
		return result, invalid("备份文件不包含订阅源")
	}
	if len(bundle.Sources) > maxBundleSources {
		return result, invalid("一次最多导入 %d 个订阅源", maxBundleSources)
	}

	now := s.now()
	prepared := make([]preparedBundleSource, 0, len(bundle.Sources))
	for index, entry := range bundle.Sources {
		item, err := s.prepareBundleSource(entry, now)
		if err != nil {
			result.Failed++
			if len(result.Errors) < maxBundleErrors {
				result.Errors = append(result.Errors, fmt.Sprintf("第 %d 项：%s", index+1, err.Error()))
			}
			continue
		}
		prepared = append(prepared, item)
	}
	if len(prepared) == 0 {
		return result, nil
	}

	s.mu.Lock()
	existingURLs := make(map[string]struct{}, len(s.state.Sources))
	existingFileHashes := make(map[string]struct{}, len(s.state.Sources))
	for _, source := range s.state.Sources {
		if source.IsFile() {
			if snapshot := s.snapshots[source.ID]; snapshot != nil {
				existingFileHashes[proxiesHash(snapshot.Proxies)] = struct{}{}
			}
			continue
		}
		if source.URL != "" {
			existingURLs[strings.TrimSpace(source.URL)] = struct{}{}
		}
	}

	var refreshIDs []string
	for _, item := range prepared {
		source := item.source
		if source.IsFile() {
			hash := proxiesHash(item.snapshot.Proxies)
			if _, exists := existingFileHashes[hash]; exists {
				result.Skipped++
				continue
			}
			existingFileHashes[hash] = struct{}{}
		} else {
			key := strings.TrimSpace(source.URL)
			if _, exists := existingURLs[key]; exists {
				result.Skipped++
				continue
			}
			existingURLs[key] = struct{}{}
			if source.Enabled {
				refreshIDs = append(refreshIDs, source.ID)
			}
		}
		if item.snapshot != nil {
			if err := s.store.SaveSnapshot(*item.snapshot); err != nil {
				result.Failed++
				if len(result.Errors) < maxBundleErrors {
					result.Errors = append(result.Errors, fmt.Sprintf("「%s」保存快照失败：%s", source.Name, err.Error()))
				}
				continue
			}
		}
		s.state.Sources = append(s.state.Sources, source)
		if item.snapshot != nil {
			s.snapshots[source.ID] = item.snapshot
		}
		result.Imported++
	}
	if result.Imported > 0 {
		level := "success"
		if result.Failed > 0 {
			level = "warn"
		}
		s.eventLocked(level, fmt.Sprintf("已批量导入订阅源：新增 %d 个，跳过 %d 个，失败 %d 个", result.Imported, result.Skipped, result.Failed), "", "")
	}
	s.pruneHealthLocked()
	s.persistLocked()
	s.mu.Unlock()

	if len(refreshIDs) > 0 {
		go s.refreshIDs(context.Background(), refreshIDs, true)
	}
	s.kickHealth()
	s.kickCore()
	return result, nil
}

func (s *Service) prepareBundleSource(entry BundleSource, now time.Time) (preparedBundleSource, error) {
	kind := strings.TrimSpace(entry.Kind)
	if kind == "" {
		if strings.TrimSpace(entry.URL) != "" {
			kind = model.SourceKindURL
		} else {
			kind = model.SourceKindFile
		}
	}
	enabled := true
	if entry.Enabled != nil {
		enabled = *entry.Enabled
	}

	switch kind {
	case model.SourceKindURL:
		source, err := s.normalizeSource(model.Source{}, SourceInput{
			Name:            entry.Name,
			URL:             entry.URL,
			Enabled:         &enabled,
			RefreshPolicy:   entry.RefreshPolicy,
			IntervalMinutes: entry.IntervalMinutes,
			DailyAt:         entry.DailyAt,
			Headers:         entry.Headers,
			Proxy:           entry.Proxy,
		}, true)
		if err != nil {
			return preparedBundleSource{}, err
		}
		source.ID = randomID(8)
		source.Kind = model.SourceKindURL
		source.CreatedAt = now
		source.UpdatedAt = now
		source.NextRefreshAt = s.initialNext(source, now)

		item := preparedBundleSource{source: source}
		// A URL source can still be restored immediately from the embedded
		// snapshot; a later background refresh will replace it on success.
		if len(entry.Proxies) > 0 {
			if parsed, err := parseBundleSnapshot(entry.Proxies, entry.ProxyGroups); err == nil && parsed != nil && len(parsed.Proxies) > 0 {
				item.snapshot = &model.Snapshot{SourceID: source.ID, FetchedAt: now, Proxies: parsed.Proxies, ProxyGroups: parsed.ProxyGroups}
				item.source.ProxyCount = len(parsed.Proxies)
				item.source.LastFetchAt = &now
				item.source.LastSuccessAt = &now
			}
		}
		return item, nil

	case model.SourceKindFile:
		fileName := cleanFileName(entry.FileName)
		name := strings.TrimSpace(entry.Name)
		if name == "" {
			name = nameFromFile(fileName)
		}
		if len([]rune(name)) > 80 {
			return preparedBundleSource{}, invalid("订阅源名称不能超过 80 个字符")
		}
		parsed, err := parseBundleSnapshot(entry.Proxies, entry.ProxyGroups)
		if err != nil {
			return preparedBundleSource{}, invalid("节点快照无效：%s", err.Error())
		}
		if parsed == nil {
			return preparedBundleSource{}, invalid("节点快照无效：订阅源没有节点")
		}
		proxies := parsed.Proxies
		if len(proxies) == 0 {
			return preparedBundleSource{}, invalid("本地文件源没有节点快照")
		}
		source := model.Source{
			ID:              randomID(8),
			Name:            name,
			Kind:            model.SourceKindFile,
			FileName:        fileName,
			Enabled:         enabled,
			RefreshPolicy:   model.RefreshManual,
			IntervalMinutes: 0,
			Headers:         map[string]string{},
			CreatedAt:       now,
			UpdatedAt:       now,
			LastFetchAt:     &now,
			LastSuccessAt:   &now,
			ProxyCount:      len(proxies),
		}
		return preparedBundleSource{
			source:   source,
			snapshot: &model.Snapshot{SourceID: source.ID, FetchedAt: now, Proxies: proxies, ProxyGroups: parsed.ProxyGroups},
		}, nil

	default:
		return preparedBundleSource{}, invalid("未知的订阅源类型 %q", kind)
	}
}

func parseBundleProxies(proxies []map[string]any) ([]map[string]any, error) {
	parsed, err := parseBundleSnapshot(proxies, nil)
	if err != nil {
		return nil, err
	}
	if parsed == nil {
		return nil, nil
	}
	return parsed.Proxies, nil
}

func parseBundleSnapshot(proxies, proxyGroups []map[string]any) (*parser.Result, error) {
	if len(proxies) == 0 {
		return nil, nil
	}
	document, err := yaml.Marshal(map[string]any{"proxies": proxies, "proxy-groups": proxyGroups})
	if err != nil {
		return nil, err
	}
	parsed, err := parser.Parse(document)
	if err != nil {
		return nil, err
	}
	return parsed, nil
}

func proxiesHash(proxies []map[string]any) string {
	raw, _ := json.Marshal(proxies)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
