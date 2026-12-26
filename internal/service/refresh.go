package service

import (
	"context"
	"fmt"

	"clashrev/internal/fetch"
	"clashrev/internal/model"
	"clashrev/internal/parser"
)

// RefreshSource fetches and parses one source. force bypasses the provider
// expiry guard so a user can recover a source whose old expiry metadata was
// wrong or whose token was just renewed.
func (s *Service) RefreshSource(ctx context.Context, id string, force bool) (model.Source, error) {
	lock := s.sourceLock(id)
	// Do not queue duplicate fetches behind the same source. A slow upstream
	// can hold the lock for minutes; a second click should get an immediate
	// "refreshing" answer instead of silently waiting and creating nothing in
	// the forwarding log.
	if !lock.TryLock() {
		return model.Source{}, conflict("订阅源正在刷新，请等待本次刷新完成")
	}
	defer lock.Unlock()
	s.markRefreshing(id)
	defer s.clearRefreshing(id)
	if err := ctx.Err(); err != nil {
		return model.Source{}, err
	}

	source, err := s.FindSource(id)
	if err != nil {
		return model.Source{}, err
	}
	if source.IsFile() {
		return source, invalid("本地文件订阅不支持在线刷新，请重新上传订阅文件")
	}
	if !source.Enabled {
		return source, invalid("订阅源已停用")
	}
	now := s.now()
	if source.Expired(now) && !force {
		s.markExpired(id)
		return source, invalid("订阅源已过期，请更新订阅地址后手动刷新")
	}

	result, fetchErr := s.fetcher.FetchWithProxy(ctx, source.URL, source.Headers, source.ETag, source.LastModified, source.Proxy)
	if fetchErr != nil {
		if ctx.Err() != nil {
			return source, ctx.Err()
		}
		return s.recordFailure(id, wrapUpstream(fetchErr))
	}

	if result.NotModified {
		return s.recordNotModified(id, source.URL, source.Proxy, result)
	}

	parsed, err := parser.Parse(result.Body)
	if err != nil {
		return s.recordFailure(id, wrapUpstream(err))
	}

	fetchedAt := s.now()
	sourceNow, stillExists := s.sourceAfterFetch(id)
	if !stillExists {
		return model.Source{}, notFound("订阅源在刷新期间已被删除")
	}
	if sourceNow.URL != source.URL || sourceNow.Proxy != source.Proxy {
		return sourceNow, invalid("订阅源在刷新期间被修改，本次拉取结果已丢弃")
	}

	snapshot := model.Snapshot{
		SourceID:    id,
		FetchedAt:   fetchedAt,
		Proxies:     parsed.Proxies,
		ProxyGroups: parsed.ProxyGroups,
	}
	if err := s.store.SaveSnapshot(snapshot); err != nil {
		return s.recordFailure(id, fmt.Errorf("保存节点快照失败: %w", err))
	}

	s.mu.Lock()
	current := s.findSourceLocked(id)
	if current == nil {
		s.mu.Unlock()
		return model.Source{}, notFound("订阅源在刷新期间已被删除")
	}
	if current.URL != source.URL || current.Proxy != source.Proxy {
		copied := *current
		s.mu.Unlock()
		return copied, invalid("订阅源在刷新期间被修改，本次拉取结果已丢弃")
	}
	current.LastFetchAt = &fetchedAt
	current.LastSuccessAt = &fetchedAt
	current.LastError = ""
	current.Failures = 0
	current.ProxyCount = len(parsed.Proxies)
	if result.ETag != "" {
		current.ETag = result.ETag
	}
	if result.LastModified != "" {
		current.LastModified = result.LastModified
	}
	if result.UserInfo != nil {
		current.UserInfo = result.UserInfo
	}
	if result.ExpiresAt != nil {
		current.ExpiresAt = result.ExpiresAt
		current.ExpiryNotified = false
	} else if current.Expired(fetchedAt) {
		// A successful forced refresh after token renewal may no longer send
		// the old header. Do not keep an obsolete expiry forever.
		current.ExpiresAt = nil
		current.ExpiryNotified = false
	}
	if result.UpdateHours > 0 {
		current.UpdateHours = result.UpdateHours
	}
	current.NextRefreshAt = s.computeNext(*current, fetchedAt, true)
	s.snapshots[id] = &snapshot
	s.recordSnapshotLocked(*current, parsed.Proxies, fetchedAt)
	s.pruneHealthLocked()
	s.eventLocked("success", fmt.Sprintf("已刷新「%s」：%d 个节点", current.Name, len(parsed.Proxies)), id, "")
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

func (s *Service) sourceAfterFetch(id string) (model.Source, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, source := range s.state.Sources {
		if source.ID == id {
			return source, true
		}
	}
	return model.Source{}, false
}

func (s *Service) recordNotModified(id, expectedURL, expectedProxy string, result *fetch.Result) (model.Source, error) {
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	source := s.findSourceLocked(id)
	if source == nil {
		return model.Source{}, notFound("订阅源不存在")
	}
	if source.URL != expectedURL || source.Proxy != expectedProxy {
		return *source, invalid("订阅源在刷新期间被修改，本次拉取结果已丢弃")
	}
	source.LastFetchAt = &now
	source.LastSuccessAt = &now
	source.LastError = ""
	source.Failures = 0
	if result.ETag != "" {
		source.ETag = result.ETag
	}
	if result.LastModified != "" {
		source.LastModified = result.LastModified
	}
	if result.UserInfo != nil {
		source.UserInfo = result.UserInfo
	}
	if result.ExpiresAt != nil {
		source.ExpiresAt = result.ExpiresAt
		source.ExpiryNotified = false
	}
	if result.UpdateHours > 0 {
		source.UpdateHours = result.UpdateHours
	}
	source.NextRefreshAt = s.computeNext(*source, now, true)
	updated := *source
	s.persistLocked()
	return updated, nil
}

func (s *Service) recordFailure(id string, failure error) (model.Source, error) {
	message := trimMessage(failure.Error())
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	source := s.findSourceLocked(id)
	if source == nil {
		return model.Source{}, notFound("订阅源不存在")
	}
	source.LastFetchAt = &now
	source.LastError = message
	source.Failures++
	source.NextRefreshAt = s.computeNext(*source, now, false)
	s.eventLocked("error", fmt.Sprintf("刷新「%s」失败：%s", source.Name, message), id, "")
	updated := *source
	s.persistLocked()
	return updated, failure
}
