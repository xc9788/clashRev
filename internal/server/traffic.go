package server

import (
	"context"
	"net/http"
	"strings"
	"time"

	"clashrev/internal/traffic"
)

func (s *Server) handleTrafficLogs(w http.ResponseWriter, r *http.Request) {
	from, to, days := trafficRange(r, 1)
	page, pageSize := pageParams(r, 50, 500)
	filter := traffic.Filter{
		IP:     strings.TrimSpace(r.URL.Query().Get("ip")),
		User:   strings.TrimSpace(r.URL.Query().Get("user")),
		Site:   strings.TrimSpace(r.URL.Query().Get("site")),
		Status: strings.TrimSpace(r.URL.Query().Get("status")),
		Query:  strings.TrimSpace(r.URL.Query().Get("q")),
		From:   from,
		To:     to,
		Offset: (page - 1) * pageSize,
		Limit:  pageSize,
	}
	logs, total, err := s.svc.TrafficLogs(filter)
	if err != nil {
		s.writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"logs":      logs,
		"days":      days,
		"from":      from,
		"to":        to,
		"total":     total,
		"page":      page,
		"page_size": pageSize,
		"count":     len(logs),
	})
}

func (s *Server) handleTrafficSummary(w http.ResponseWriter, r *http.Request) {
	from, to, days := trafficRange(r, 7)
	group := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("group_by")))
	if group == "" {
		group = "site"
	}
	items, err := s.svc.TrafficSummary(traffic.SummaryFilter{
		IP:    strings.TrimSpace(r.URL.Query().Get("ip")),
		Site:  strings.TrimSpace(r.URL.Query().Get("site")),
		From:  from,
		To:    to,
		Group: group,
	})
	if err != nil {
		s.writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"group_by": group,
		"days":     days,
		"from":     from,
		"to":       to,
		"items":    items,
	})
}

func (s *Server) handleTrafficSites(w http.ResponseWriter, r *http.Request) {
	cfg, err := s.svc.TrafficSites()
	if err != nil {
		s.writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"sites":         cfg.Sites,
		"remote_url":    cfg.RemoteURL,
		"refresh_hours": cfg.RefreshHours,
	})
}

func (s *Server) handleSaveTrafficSites(w http.ResponseWriter, r *http.Request) {
	var input traffic.SitesConfig
	if err := decodeJSON(w, r, &input); err != nil {
		writeDecodeError(w, err)
		return
	}
	if err := s.svc.SaveTrafficSites(input); err != nil {
		s.writeServiceError(w, err)
		return
	}
	cfg, err := s.svc.TrafficSites()
	if err != nil {
		s.writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"sites":         cfg.Sites,
		"remote_url":    cfg.RemoteURL,
		"refresh_hours": cfg.RefreshHours,
	})
}

func (s *Server) handleRefreshTrafficSites(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	if err := s.svc.RefreshTrafficSites(ctx); err != nil {
		s.writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleClearTraffic(w http.ResponseWriter, r *http.Request) {
	if err := s.svc.ClearTraffic(); err != nil {
		s.writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// trafficRange resolves the ?days / ?from / ?to window. days is clamped to the
// seven-day retention window; explicit from/to values are honoured when they
// parse as RFC3339.
func trafficRange(r *http.Request, defaultDays int) (time.Time, time.Time, int) {
	query := r.URL.Query()
	now := time.Now()
	days := queryInt(r, "days", defaultDays)
	if days <= 0 {
		days = defaultDays
	}
	if days > 7 {
		days = 7
	}
	from := now.Add(-time.Duration(days) * 24 * time.Hour)
	to := now
	if value := strings.TrimSpace(query.Get("from")); value != "" {
		if parsed, err := time.Parse(time.RFC3339, value); err == nil {
			from = parsed
		}
	}
	if value := strings.TrimSpace(query.Get("to")); value != "" {
		if parsed, err := time.Parse(time.RFC3339, value); err == nil {
			to = parsed
		}
	}
	if to.Before(from) {
		from, to = to, from
	}
	return from, to, days
}
