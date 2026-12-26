package service

import (
	"fmt"
	"path"
	"strings"
	"unicode"
	"unicode/utf8"

	"clashrev/internal/model"
	"clashrev/internal/parser"
)

// FileSourceInput is the request body for importing or replacing a local
// subscription file. Content is the raw text of a Clash/Mihomo YAML document;
// a base64-wrapped YAML document is accepted as well. The file itself is not
// persisted, only the parsed proxy snapshot.
type FileSourceInput struct {
	Name     string `json:"name"`
	FileName string `json:"filename"`
	Content  string `json:"content"`
	Enabled  *bool  `json:"enabled,omitempty"`
}

// ImportSource parses an uploaded subscription file and stores it as a
// file-backed source. File sources are manual snapshots: they have no URL, no
// expiry metadata and are never refreshed by the scheduler.
func (s *Service) ImportSource(input FileSourceInput) (model.Source, error) {
	content, fileName, err := s.validateFileContent(input.Content, input.FileName)
	if err != nil {
		return model.Source{}, err
	}
	parsed, err := parser.Parse([]byte(content))
	if err != nil {
		return model.Source{}, invalid("订阅文件解析失败：%s", err.Error())
	}

	name := strings.TrimSpace(input.Name)
	if name == "" {
		name = nameFromFile(fileName)
	}
	if len([]rune(name)) > 80 {
		return model.Source{}, invalid("订阅源名称不能超过 80 个字符")
	}
	enabled := true
	if input.Enabled != nil {
		enabled = *input.Enabled
	}

	now := s.now()
	source := model.Source{
		ID:              randomID(8),
		Name:            name,
		Kind:            model.SourceKindFile,
		FileName:        fileName,
		Enabled:         enabled,
		RefreshPolicy:   model.RefreshManual,
		IntervalMinutes: 0,
		DailyAt:         "",
		Headers:         map[string]string{},
		CreatedAt:       now,
		UpdatedAt:       now,
		LastFetchAt:     &now,
		LastSuccessAt:   &now,
		ProxyCount:      len(parsed.Proxies),
	}
	snapshot := model.Snapshot{
		SourceID:    source.ID,
		FetchedAt:   now,
		Proxies:     parsed.Proxies,
		ProxyGroups: parsed.ProxyGroups,
	}
	if err := s.store.SaveSnapshot(snapshot); err != nil {
		return model.Source{}, fmt.Errorf("保存订阅文件快照失败: %w", err)
	}

	s.mu.Lock()
	s.state.Sources = append(s.state.Sources, source)
	s.snapshots[source.ID] = &snapshot
	s.recordSnapshotLocked(source, parsed.Proxies, now)
	s.eventLocked("success", fmt.Sprintf("已导入订阅文件「%s」：%d 个节点", source.Name, len(parsed.Proxies)), source.ID, "")
	s.persistLocked()
	s.mu.Unlock()

	s.kickHealth()
	s.kickCore()
	return source, nil
}

// ReplaceSourceFile replaces the snapshot of an existing file-backed source.
// Name and Enabled are optional; an empty FileName keeps the previous one.
func (s *Service) ReplaceSourceFile(id string, input FileSourceInput) (model.Source, error) {
	source, err := s.FindSource(id)
	if err != nil {
		return model.Source{}, err
	}
	if !source.IsFile() {
		return model.Source{}, invalid("只有本地导入的订阅文件支持替换；在线订阅请使用刷新")
	}
	content, fileName, err := s.validateFileContent(input.Content, input.FileName)
	if err != nil {
		return model.Source{}, err
	}
	parsed, err := parser.Parse([]byte(content))
	if err != nil {
		return model.Source{}, invalid("订阅文件解析失败：%s", err.Error())
	}
	requestedName := strings.TrimSpace(input.Name)
	if len([]rune(requestedName)) > 80 {
		return model.Source{}, invalid("订阅源名称不能超过 80 个字符")
	}

	// Serialize with other file operations on the same source. The state lock
	// is acquired only after the (potentially large) snapshot is written.
	lock := s.sourceLock(id)
	lock.Lock()
	defer lock.Unlock()

	now := s.now()
	snapshot := model.Snapshot{
		SourceID:    id,
		FetchedAt:   now,
		Proxies:     parsed.Proxies,
		ProxyGroups: parsed.ProxyGroups,
	}
	if err := s.store.SaveSnapshot(snapshot); err != nil {
		return model.Source{}, fmt.Errorf("保存订阅文件快照失败: %w", err)
	}

	s.mu.Lock()
	current := s.findSourceLocked(id)
	if current == nil {
		s.mu.Unlock()
		_ = s.store.DeleteSnapshot(id)
		return model.Source{}, notFound("订阅源不存在")
	}
	if !current.IsFile() {
		s.mu.Unlock()
		_ = s.store.DeleteSnapshot(id)
		return model.Source{}, invalid("只有本地导入的订阅文件支持替换")
	}
	name := requestedName
	if name == "" {
		name = current.Name
	}
	if fileName == "" {
		fileName = current.FileName
	}
	if input.Enabled != nil {
		current.Enabled = *input.Enabled
	}
	current.Name = name
	current.FileName = fileName
	current.LastFetchAt = &now
	current.LastSuccessAt = &now
	current.LastError = ""
	current.Failures = 0
	current.ProxyCount = len(parsed.Proxies)
	current.NextRefreshAt = nil
	current.UpdatedAt = now
	s.snapshots[id] = &snapshot
	s.recordSnapshotLocked(*current, parsed.Proxies, now)
	s.pruneHealthLocked()
	s.eventLocked("success", fmt.Sprintf("已重新导入订阅文件「%s」：%d 个节点", current.Name, len(parsed.Proxies)), id, "")
	if parsed.Skipped > 0 {
		s.eventLocked("warn", fmt.Sprintf("「%s」有 %d 个节点被跳过", current.Name, parsed.Skipped), id, "")
	}
	updated := *current
	s.persistLocked()
	s.mu.Unlock()

	s.kickHealth()
	s.kickCore()
	return updated, nil
}

// updateFileSourceLocked edits metadata of a file source. It is called with
// s.mu held by UpdateSource.
func (s *Service) updateFileSourceLocked(existing *model.Source, input SourceInput) (model.Source, error) {
	if strings.TrimSpace(input.URL) != "" {
		return model.Source{}, invalid("本地导入的订阅文件没有订阅地址；如需改为在线订阅，请新建一个订阅源")
	}
	if strings.TrimSpace(input.Proxy) != "" {
		return model.Source{}, invalid("本地导入的订阅文件不发起网络请求，不能设置拉取代理")
	}
	name := strings.TrimSpace(input.Name)
	if name == "" {
		name = existing.Name
	}
	if len([]rune(name)) > 80 {
		return model.Source{}, invalid("订阅源名称不能超过 80 个字符")
	}
	if input.Enabled != nil {
		existing.Enabled = *input.Enabled
	}
	existing.Name = name
	existing.RefreshPolicy = model.RefreshManual
	existing.NextRefreshAt = nil
	existing.UpdatedAt = s.now()
	s.eventLocked("info", fmt.Sprintf("已更新订阅源「%s」", existing.Name), existing.ID, "")
	s.persistLocked()
	return *existing, nil
}

func (s *Service) validateFileContent(content, rawName string) (string, string, error) {
	content = strings.TrimSpace(content)
	if content == "" {
		return "", "", invalid("订阅文件内容不能为空")
	}
	if int64(len(content)) > s.cfg.MaxBodyBytes {
		return "", "", invalid("订阅文件超过 %d MiB 限制", s.cfg.MaxBodyBytes>>20)
	}
	return content, cleanFileName(rawName), nil
}

func cleanFileName(raw string) string {
	raw = strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/")
	raw = path.Base(raw)
	raw = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, raw)
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "." || raw == ".." || raw == "/" {
		return ""
	}
	if utf8.RuneCountInString(raw) > 120 {
		raw = string([]rune(raw)[:120])
	}
	return raw
}

func nameFromFile(fileName string) string {
	base := strings.TrimSuffix(fileName, path.Ext(fileName))
	base = strings.TrimSpace(base)
	if base == "" {
		return "导入的订阅"
	}
	if utf8.RuneCountInString(base) > 80 {
		base = string([]rune(base)[:80])
	}
	return base
}
