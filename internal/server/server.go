// Package server exposes the authenticated control API, stable subscription
// endpoints and the embedded web UI.
package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"clashrev/internal/config"
	"clashrev/internal/fetch"
	"clashrev/internal/gateway"
	"clashrev/internal/model"
	"clashrev/internal/service"
)

// Server is the HTTP front end.
type Server struct {
	cfg     config.Config
	svc     *service.Service
	log     *slog.Logger
	assets  fs.FS
	handler http.Handler

	localGeoMu sync.Mutex
	localGeoAt time.Time
	localGeo   *localGeoLocation
}

type localGeoLocation struct {
	Lat    float64 `json:"lat,omitempty"`
	Lon    float64 `json:"lon,omitempty"`
	Name   string  `json:"name"`
	IP     string  `json:"ip,omitempty"`
	Source string  `json:"source,omitempty"`
}

// New builds the HTTP handler. assets must contain index.html, app.js and
// styles.css.
func New(cfg config.Config, svc *service.Service, logger *slog.Logger, assets fs.FS) *Server {
	if logger == nil {
		logger = slog.Default()
	}
	s := &Server{cfg: cfg, svc: svc, log: logger, assets: assets}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.handleHealthz)
	mux.HandleFunc("GET /api/bootstrap", s.handleBootstrap)
	mux.HandleFunc("GET /api/local-location", s.handleLocalLocation)
	mux.HandleFunc("GET /api/events", s.handleEvents)
	mux.HandleFunc("GET /api/nodes", s.handleNodes)
	mux.HandleFunc("GET /api/report", s.handleReport)
	mux.HandleFunc("GET /api/core", s.handleCore)
	mux.HandleFunc("POST /api/core/reload", s.handleCoreReload)
	mux.HandleFunc("POST /api/core/version/check", s.handleCoreVersionCheck)
	mux.HandleFunc("POST /api/core/geo/check", s.handleCoreGeoCheck)
	mux.HandleFunc("POST /api/core/geo/update", s.handleCoreGeoUpdate)
	mux.HandleFunc("POST /api/core/upgrade", s.handleCoreUpgrade)
	mux.HandleFunc("GET /api/gateway", s.handleGateway)
	mux.HandleFunc("PUT /api/gateway", s.handleUpdateGateway)
	mux.HandleFunc("POST /api/gateway/apply", s.handleApplyGateway)
	mux.HandleFunc("GET /api/proxy/settings", s.handleProxySettings)
	mux.HandleFunc("PUT /api/proxy/settings", s.handleUpdateProxySettings)
	mux.HandleFunc("GET /api/proxy/stats", s.handleProxyStats)
	mux.HandleFunc("GET /api/proxy/groups", s.handleProxyGroups)
	mux.HandleFunc("PUT /api/proxy/groups/{name}", s.handleSelectProxyNode)
	mux.HandleFunc("POST /api/proxy/groups/{name}/test", s.handleTestProxyGroup)
	mux.HandleFunc("GET /api/proxy/logs", s.handleProxyLogs)
	mux.HandleFunc("DELETE /api/proxy/logs", s.handleClearProxyLogs)
	mux.HandleFunc("GET /api/proxy/traffic", s.handleTrafficLogs)
	mux.HandleFunc("GET /api/proxy/traffic/summary", s.handleTrafficSummary)
	mux.HandleFunc("DELETE /api/proxy/traffic", s.handleClearTraffic)
	mux.HandleFunc("GET /api/proxy/traffic/sites", s.handleTrafficSites)
	mux.HandleFunc("PUT /api/proxy/traffic/sites", s.handleSaveTrafficSites)
	mux.HandleFunc("POST /api/proxy/traffic/sites/refresh", s.handleRefreshTrafficSites)
	mux.HandleFunc("GET /api/proxy/users", s.handleProxyUsers)
	mux.HandleFunc("POST /api/proxy/users", s.handleCreateProxyUser)
	mux.HandleFunc("PUT /api/proxy/users/{username}", s.handleUpdateProxyUser)
	mux.HandleFunc("DELETE /api/proxy/users/{username}", s.handleDeleteProxyUser)
	mux.HandleFunc("POST /api/proxy/users/{username}/reset", s.handleResetProxyUser)
	mux.HandleFunc("POST /api/sources", s.handleCreateSource)
	mux.HandleFunc("GET /api/sources/export", s.handleExportSources)
	mux.HandleFunc("POST /api/sources/import", s.handleImportSource)
	mux.HandleFunc("POST /api/sources/import-bundle", s.handleImportSources)
	mux.HandleFunc("PUT /api/sources/{id}", s.handleUpdateSource)
	mux.HandleFunc("DELETE /api/sources/{id}", s.handleDeleteSource)
	mux.HandleFunc("POST /api/sources/{id}/file", s.handleReplaceSourceFile)
	mux.HandleFunc("POST /api/sources/{id}/refresh", s.handleRefreshSource)
	mux.HandleFunc("POST /api/sources/{id}/check", s.handleCheckSource)
	mux.HandleFunc("POST /api/sources/refresh-all", s.handleRefreshAll)
	mux.HandleFunc("POST /api/health/check", s.handleCheckAll)
	mux.HandleFunc("POST /api/health/check/stream", s.handleCheckStream)
	mux.HandleFunc("POST /api/profiles", s.handleCreateProfile)
	mux.HandleFunc("PUT /api/profiles/{id}", s.handleUpdateProfile)
	mux.HandleFunc("DELETE /api/profiles/{id}", s.handleDeleteProfile)
	mux.HandleFunc("POST /api/profiles/{id}/rotate-token", s.handleRotateToken)
	mux.HandleFunc("POST /api/profiles/{id}/refresh", s.handleRefreshProfile)
	mux.HandleFunc("GET /api/profiles/{id}/preview", s.handlePreview)
	mux.HandleFunc("POST /api/profiles/{id}/simulate", s.handleSimulate)
	mux.HandleFunc("GET /api/profiles/{id}/lucky", s.handleLucky)
	mux.HandleFunc("GET /api/profiles/{id}/config", s.handleConfig)
	mux.HandleFunc("GET /api/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", "接口不存在")
	})
	mux.HandleFunc("GET /sub/{token}", s.handleSubscription)
	mux.HandleFunc("GET /sub/{token}/meta", s.handleSubscriptionMeta)
	mux.HandleFunc("GET /sub/{token}/lucky", s.handleLuckySubscription)
	mux.HandleFunc("GET /sub/", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "subscription not found", http.StatusNotFound)
	})
	mux.HandleFunc("GET /", s.handleStatic)

	s.handler = s.securityHeaders(s.recoverer(s.logging(s.auth(mux))))
	return s
}

// Handler returns the complete middleware-wrapped handler.
func (s *Server) Handler() http.Handler { return s.handler }

func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "version": s.svc.Version()})
}

func (s *Server) handleBootstrap(w http.ResponseWriter, r *http.Request) {
	data := s.svc.BootstrapData()
	if data.Settings.PublicBaseURL == "" && s.cfg.TrustProxy {
		if proto := firstHeader(r, "X-Forwarded-Proto"); proto == "http" || proto == "https" {
			data.Settings.PublicBaseURL = proto + "://" + r.Host
		}
	}
	writeJSON(w, http.StatusOK, data)
}

const localGeoTTL = 6 * time.Hour

func (s *Server) handleLocalLocation(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 14*time.Second)
	defer cancel()
	location, err := s.resolveLocalLocation(ctx)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"available": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"available": true, "location": location})
}

func (s *Server) resolveLocalLocation(ctx context.Context) (localGeoLocation, error) {
	s.localGeoMu.Lock()
	defer s.localGeoMu.Unlock()
	if s.localGeo != nil && time.Since(s.localGeoAt) < localGeoTTL {
		return *s.localGeo, nil
	}
	location, err := s.fetchLocalLocation(ctx)
	if err != nil {
		return localGeoLocation{}, err
	}
	s.localGeo = &location
	s.localGeoAt = time.Now()
	return location, nil
}

func (s *Server) fetchLocalLocation(ctx context.Context) (localGeoLocation, error) {
	raw, err := s.fetchExternalJSON(ctx, "https://myip.ipip.net/json")
	if err != nil {
		return localGeoLocation{}, fmt.Errorf("国内 IP 出口查询失败：%w", err)
	}
	var domestic struct {
		Ret  string `json:"ret"`
		Data struct {
			IP       string   `json:"ip"`
			Location []string `json:"location"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &domestic); err != nil {
		return localGeoLocation{}, fmt.Errorf("国内 IP 出口响应解析失败：%w", err)
	}
	ip := strings.TrimSpace(domestic.Data.IP)
	if ip == "" || len(domestic.Data.Location) == 0 {
		return localGeoLocation{}, fmt.Errorf("国内 IP 出口未返回有效位置")
	}
	country := strings.TrimSpace(domestic.Data.Location[0])
	province := ""
	city := ""
	if len(domestic.Data.Location) > 1 {
		province = strings.TrimSpace(domestic.Data.Location[1])
	}
	if len(domestic.Data.Location) > 2 {
		city = strings.TrimSpace(domestic.Data.Location[2])
	}
	name := city
	if name == "" {
		name = province
	}
	if name == "" {
		name = country
	}
	if name == "" {
		name = "本地"
	}
	location := localGeoLocation{Name: name, IP: ip, Source: "ipip"}
	if lat, lon, ok := s.lookupIPCoordinates(ctx, ip); ok {
		location.Lat = lat
		location.Lon = lon
	} else if country == "中国" {
		location.Lat = 35.86
		location.Lon = 104.2
	}
	return location, nil
}

func (s *Server) lookupIPCoordinates(ctx context.Context, ip string) (float64, float64, bool) {
	if raw, err := s.fetchExternalJSON(ctx, "https://ipwho.is/"+url.PathEscape(ip)); err == nil {
		var geo struct {
			Success   bool    `json:"success"`
			Latitude  float64 `json:"latitude"`
			Longitude float64 `json:"longitude"`
		}
		if json.Unmarshal(raw, &geo) == nil && geo.Success && (geo.Latitude != 0 || geo.Longitude != 0) {
			return geo.Latitude, geo.Longitude, true
		}
	}
	if raw, err := s.fetchExternalJSON(ctx, "https://ipinfo.io/"+url.PathEscape(ip)+"/json"); err == nil {
		var info struct {
			Loc string `json:"loc"`
		}
		if json.Unmarshal(raw, &info) == nil {
			parts := strings.Split(info.Loc, ",")
			if len(parts) == 2 {
				lat, latErr := strconv.ParseFloat(strings.TrimSpace(parts[0]), 64)
				lon, lonErr := strconv.ParseFloat(strings.TrimSpace(parts[1]), 64)
				if latErr == nil && lonErr == nil {
					return lat, lon, true
				}
			}
		}
	}
	return 0, 0, false
}

func (s *Server) fetchExternalJSON(ctx context.Context, target string) ([]byte, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("User-Agent", s.cfg.UserAgent)
	client := &http.Client{Timeout: 6 * time.Second}
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d", response.StatusCode)
	}
	return io.ReadAll(io.LimitReader(response.Body, 1<<20))
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	limit := queryInt(r, "limit", 50)
	if limit > 200 {
		limit = 200
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": s.svc.Events(limit)})
}

func (s *Server) handleReport(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.svc.Report())
}

func (s *Server) handleCore(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"core": s.svc.CoreStatus()})
}

func (s *Server) handleGateway(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"gateway":  s.svc.GatewayStatus(),
		"settings": s.svc.GatewaySettings(),
	})
}

func (s *Server) handleUpdateGateway(w http.ResponseWriter, r *http.Request) {
	var input service.GatewaySettingsInput
	if r.Body != nil {
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&input); err != nil {
			writeError(w, http.StatusBadRequest, "invalid", "网关设置 JSON 无效")
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	settings, err := s.svc.UpdateGatewaySettings(ctx, input)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"gateway":  settings.Status,
			"settings": settings,
			"error":    map[string]string{"code": "gateway", "message": err.Error()},
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"gateway":  settings.Status,
		"settings": settings,
	})
}

func (s *Server) handleApplyGateway(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	if err := s.svc.ApplyGateway(ctx); err != nil {
		writeError(w, http.StatusConflict, "gateway", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"gateway":  s.svc.GatewayStatus(),
		"settings": s.svc.GatewaySettings(),
	})
}

func (s *Server) handleCoreReload(w http.ResponseWriter, r *http.Request) {
	s.svc.CoreReload()
	writeJSON(w, http.StatusAccepted, map[string]any{"core": s.svc.CoreStatus()})
}

func (s *Server) handleCoreVersionCheck(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	status, err := s.svc.CoreCheckVersion(ctx)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"core":  status,
			"error": map[string]string{"code": "core_version", "message": err.Error()},
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"core": status})
}

func (s *Server) handleCoreGeoCheck(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	status, err := s.svc.CoreCheckGeo(ctx)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"core":  status,
			"error": map[string]string{"code": "core_geo", "message": err.Error()},
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"core": status})
}

func (s *Server) handleCoreGeoUpdate(w http.ResponseWriter, r *http.Request) {
	if err := s.svc.CoreUpdateGeo(); err != nil {
		writeError(w, http.StatusConflict, "core_geo", err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"core": s.svc.CoreStatus()})
}

func (s *Server) handleCoreUpgrade(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Version string `json:"version"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&input)
	}
	if err := s.svc.CoreUpgrade(strings.TrimSpace(input.Version)); err != nil {
		writeError(w, http.StatusConflict, "core_upgrade", err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"core": s.svc.CoreStatus()})
}

func (s *Server) handleProxySettings(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"proxy": s.svc.ProxySettings()})
}

func (s *Server) handleUpdateProxySettings(w http.ResponseWriter, r *http.Request) {
	var input service.ProxySettingsInput
	if err := decodeJSON(w, r, &input); err != nil {
		writeDecodeError(w, err)
		return
	}
	settings, err := s.svc.UpdateProxySettings(input)
	if err != nil {
		s.writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"proxy": settings})
}

func (s *Server) handleProxyGroups(w http.ResponseWriter, r *http.Request) {
	groups, err := s.svc.ProxyGroups(r.Context())
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "proxy_groups", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"groups": groups})
}

func (s *Server) handleSelectProxyNode(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Node string `json:"node"`
	}
	if err := decodeJSON(w, r, &input); err != nil {
		writeDecodeError(w, err)
		return
	}
	if strings.TrimSpace(input.Node) == "" {
		writeError(w, http.StatusBadRequest, "invalid", "node 不能为空")
		return
	}
	if err := s.svc.SelectProxyNode(r.Context(), r.PathValue("name"), input.Node); err != nil {
		writeError(w, http.StatusBadGateway, "proxy_select", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleTestProxyGroup(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 70*time.Second)
	defer cancel()
	delays, err := s.svc.TestProxyGroup(ctx, r.PathValue("name"))
	if err != nil {
		writeError(w, http.StatusBadGateway, "proxy_test", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"delays": delays})
}

func (s *Server) handleProxyStats(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"stats": s.svc.ProxyStats()})
}

func (s *Server) handleProxyLogs(w http.ResponseWriter, r *http.Request) {
	page, pageSize := pageParams(r, 50, 200)
	offset := (page - 1) * pageSize
	filter := gateway.LogFilter{
		Offset: offset,
		Limit:  pageSize,
		Source: strings.TrimSpace(r.URL.Query().Get("source")),
		User:   strings.TrimSpace(r.URL.Query().Get("user")),
		Status: strings.TrimSpace(r.URL.Query().Get("status")),
		Query:  strings.TrimSpace(r.URL.Query().Get("q")),
	}
	logs, total := s.svc.ProxyLogs(filter)
	writeJSON(w, http.StatusOK, map[string]any{
		"logs":      logs,
		"total":     total,
		"page":      page,
		"page_size": pageSize,
		"count":     len(logs),
	})
}

func (s *Server) handleClearProxyLogs(w http.ResponseWriter, r *http.Request) {
	s.svc.ClearProxyLogs()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleProxyUsers(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"users": s.svc.ProxyUsers()})
}

func (s *Server) handleCreateProxyUser(w http.ResponseWriter, r *http.Request) {
	var input service.ProxyUserInput
	if err := decodeJSON(w, r, &input); err != nil {
		writeDecodeError(w, err)
		return
	}
	user, err := s.svc.CreateProxyUser(input)
	if err != nil {
		s.writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"user": user})
}

func (s *Server) handleUpdateProxyUser(w http.ResponseWriter, r *http.Request) {
	var input service.ProxyUserInput
	if err := decodeJSON(w, r, &input); err != nil {
		writeDecodeError(w, err)
		return
	}
	user, err := s.svc.UpdateProxyUser(r.PathValue("username"), input)
	if err != nil {
		s.writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"user": user})
}

func (s *Server) handleDeleteProxyUser(w http.ResponseWriter, r *http.Request) {
	if err := s.svc.DeleteProxyUser(r.PathValue("username")); err != nil {
		s.writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleResetProxyUser(w http.ResponseWriter, r *http.Request) {
	user, err := s.svc.ResetProxyUsage(r.PathValue("username"))
	if err != nil {
		s.writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"user": user})
}

func (s *Server) handleNodes(w http.ResponseWriter, r *http.Request) {
	filter := service.NodeFilter{
		SourceID: strings.TrimSpace(r.URL.Query().Get("source_id")),
		Country:  strings.TrimSpace(r.URL.Query().Get("country")),
		Status:   strings.TrimSpace(r.URL.Query().Get("status")),
		Query:    strings.TrimSpace(r.URL.Query().Get("q")),
		Limit:    queryInt(r, "limit", 500),
	}
	writeJSON(w, http.StatusOK, s.svc.Nodes(filter))
}

func (s *Server) handleCreateSource(w http.ResponseWriter, r *http.Request) {
	var input service.SourceInput
	if err := decodeJSON(w, r, &input); err != nil {
		writeDecodeError(w, err)
		return
	}
	source, err := s.svc.CreateSource(input)
	if err != nil {
		s.writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"source": source})
}

func (s *Server) handleExportSources(w http.ResponseWriter, r *http.Request) {
	bundle := s.svc.ExportSources()
	filename := "clashrev-sources-" + time.Now().Format("20060102-150405") + ".json"
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Disposition", contentDisposition("attachment", filename))
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(bundle)
}

func (s *Server) handleImportSources(w http.ResponseWriter, r *http.Request) {
	var bundle service.SourceBundle
	if err := decodeJSONLimit(w, r, &bundle, s.bundleBodyLimit()); err != nil {
		writeDecodeError(w, err)
		return
	}
	result, err := s.svc.ImportSources(bundle)
	if err != nil {
		s.writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) bundleBodyLimit() int64 {
	limit := s.cfg.MaxBodyBytes * 8
	if limit < 64<<20 {
		limit = 64 << 20
	}
	if limit > 512<<20 {
		limit = 512 << 20
	}
	return limit
}

func (s *Server) handleImportSource(w http.ResponseWriter, r *http.Request) {
	var input service.FileSourceInput
	if err := decodeJSONLimit(w, r, &input, s.importBodyLimit()); err != nil {
		writeDecodeError(w, err)
		return
	}
	source, err := s.svc.ImportSource(input)
	if err != nil {
		s.writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"source": source})
}

func (s *Server) handleReplaceSourceFile(w http.ResponseWriter, r *http.Request) {
	var input service.FileSourceInput
	if err := decodeJSONLimit(w, r, &input, s.importBodyLimit()); err != nil {
		writeDecodeError(w, err)
		return
	}
	source, err := s.svc.ReplaceSourceFile(r.PathValue("id"), input)
	if err != nil {
		s.writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"source": source})
}

func (s *Server) importBodyLimit() int64 {
	// The JSON representation may escape quotes and newlines from the YAML
	// document, so allow roughly twice the configured payload size.
	limit := s.cfg.MaxBodyBytes*2 + (1 << 20)
	if limit < 2<<20 {
		limit = 2 << 20
	}
	return limit
}

func (s *Server) handleUpdateSource(w http.ResponseWriter, r *http.Request) {
	var input service.SourceInput
	if err := decodeJSON(w, r, &input); err != nil {
		writeDecodeError(w, err)
		return
	}
	source, err := s.svc.UpdateSource(r.PathValue("id"), input)
	if err != nil {
		s.writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"source": source})
}

func (s *Server) handleDeleteSource(w http.ResponseWriter, r *http.Request) {
	if err := s.svc.DeleteSource(r.PathValue("id")); err != nil {
		s.writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleRefreshSource(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), s.cfg.FetchTimeout+10*time.Second)
	defer cancel()
	source, err := s.svc.RefreshSource(ctx, r.PathValue("id"), true)
	if err != nil {
		s.writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"source": source})
}

func (s *Server) handleCheckSource(w http.ResponseWriter, r *http.Request) {
	count, err := s.svc.CheckSource(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"queued": count})
}

func (s *Server) handleRefreshAll(w http.ResponseWriter, r *http.Request) {
	count := s.svc.TriggerRefreshAll(context.Background())
	writeJSON(w, http.StatusAccepted, map[string]any{"queued": count})
}

func (s *Server) handleCheckStream(w http.ResponseWriter, r *http.Request) {
	var filter service.NodeFilter
	if r.ContentLength != 0 {
		if err := decodeJSON(w, r, &filter); err != nil {
			writeDecodeError(w, err)
			return
		}
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming_unsupported", "当前服务器不支持流式响应")
		return
	}
	w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	// A large filtered check can legitimately outlive the server-wide write
	// timeout. Extend only this streaming response.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(10 * time.Minute))
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	encoder := json.NewEncoder(w)
	var writeErr error
	emit := func(event service.CheckStreamEvent) {
		if writeErr != nil {
			return
		}
		if err := encoder.Encode(event); err != nil {
			writeErr = err
			cancel()
			return
		}
		flusher.Flush()
	}
	if _, err := s.svc.CheckFilterStream(ctx, filter, emit); err != nil && writeErr == nil && ctx.Err() == nil {
		emit(service.CheckStreamEvent{Type: "error", Error: err.Error()})
	}
}

func (s *Server) handleCheckAll(w http.ResponseWriter, r *http.Request) {
	type checkRequest struct {
		SourceID string `json:"source_id"`
	}
	var request checkRequest
	if r.ContentLength != 0 {
		if err := decodeJSON(w, r, &request); err != nil {
			writeDecodeError(w, err)
			return
		}
	}
	if request.SourceID != "" {
		count, err := s.svc.CheckSource(r.Context(), request.SourceID)
		if err != nil {
			s.writeServiceError(w, err)
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"queued": count})
		return
	}
	count := s.svc.CheckAll(context.Background())
	writeJSON(w, http.StatusAccepted, map[string]any{"queued": count})
}

func (s *Server) handleCreateProfile(w http.ResponseWriter, r *http.Request) {
	var input service.ProfileInput
	if err := decodeJSON(w, r, &input); err != nil {
		writeDecodeError(w, err)
		return
	}
	profile, err := s.svc.CreateProfile(input)
	if err != nil {
		s.writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"profile": profile})
}

func (s *Server) handleUpdateProfile(w http.ResponseWriter, r *http.Request) {
	var input service.ProfileInput
	if err := decodeJSON(w, r, &input); err != nil {
		writeDecodeError(w, err)
		return
	}
	profile, err := s.svc.UpdateProfile(r.PathValue("id"), input)
	if err != nil {
		s.writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"profile": profile})
}

func (s *Server) handleDeleteProfile(w http.ResponseWriter, r *http.Request) {
	if err := s.svc.DeleteProfile(r.PathValue("id")); err != nil {
		s.writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleRotateToken(w http.ResponseWriter, r *http.Request) {
	profile, err := s.svc.RotateToken(r.PathValue("id"))
	if err != nil {
		s.writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"profile": profile})
}

func (s *Server) handleRefreshProfile(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	count, err := s.svc.RefreshProfile(ctx, r.PathValue("id"))
	if err != nil {
		s.writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"refreshed": count})
}

func (s *Server) handlePreview(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	preview, err := s.svc.PreviewProfile(ctx, r.PathValue("id"))
	if err != nil {
		s.writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, preview)
}

func (s *Server) handleSimulate(w http.ResponseWriter, r *http.Request) {
	var query model.RuleQuery
	if err := decodeJSON(w, r, &query); err != nil {
		writeDecodeError(w, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	simulation, err := s.svc.SimulateProfile(ctx, r.PathValue("id"), query)
	if err != nil {
		s.writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, simulation)
}

func (s *Server) handleLucky(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	lucky, err := s.svc.LuckyNodeForProfile(ctx, r.PathValue("id"))
	if err != nil {
		s.writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, lucky)
}

func (s *Server) handleConfig(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	body, profile, err := s.svc.ConfigYAML(ctx, r.PathValue("id"))
	if err != nil {
		s.writeServiceError(w, err)
		return
	}
	filename := safeFilename(profile.Name) + ".yaml"
	w.Header().Set("Content-Type", "text/yaml; charset=utf-8")
	w.Header().Set("Content-Disposition", contentDisposition("inline", filename))
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(body)
}

func (s *Server) handleSubscription(w http.ResponseWriter, r *http.Request) {
	target := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("target")))
	if target != "" && target != "clash" && target != "mihomo" {
		http.Error(w, "unsupported target, only clash/mihomo YAML is available", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	subscription, err := s.svc.SubscriptionByToken(ctx, r.PathValue("token"))
	if err != nil {
		if errors.Is(err, service.ErrNotFound) {
			http.Error(w, "subscription not found", http.StatusNotFound)
			return
		}
		s.log.Error("生成订阅失败", "error", err)
		http.Error(w, "subscription temporarily unavailable", http.StatusServiceUnavailable)
		return
	}
	profile := subscription.Profile
	result := subscription.Result
	w.Header().Set("Content-Type", "text/yaml; charset=utf-8")
	w.Header().Set("Content-Disposition", contentDisposition("attachment", safeFilename(profile.Name)+".yaml"))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Profile-Update-Interval", strconv.Itoa(profile.ClientUpdateHours))
	w.Header().Set("X-ClashRev-Nodes", strconv.Itoa(len(result.Nodes)))
	w.Header().Set("X-ClashRev-Regions", strconv.Itoa(result.Regions))
	if info := service.FormatUserInfo(subscription.UserInfo); info != "" {
		w.Header().Set("Subscription-Userinfo", info)
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(subscription.Body)
}

func (s *Server) handleLuckySubscription(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	subscription, lucky, err := s.svc.LuckySubscriptionByToken(ctx, r.PathValue("token"))
	if err != nil {
		switch {
		case errors.Is(err, service.ErrNotFound):
			http.Error(w, "subscription not found", http.StatusNotFound)
		case errors.Is(err, service.ErrInvalid):
			http.Error(w, "no healthy node available for lucky subscription", http.StatusServiceUnavailable)
		default:
			s.log.Error("生成幸运订阅失败", "error", err)
			http.Error(w, "subscription temporarily unavailable", http.StatusServiceUnavailable)
		}
		return
	}
	profile := subscription.Profile
	result := subscription.Result
	w.Header().Set("Content-Type", "text/yaml; charset=utf-8")
	w.Header().Set("Content-Disposition", contentDisposition("attachment", safeFilename(profile.Name)+"-lucky.yaml"))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Profile-Update-Interval", strconv.Itoa(profile.ClientUpdateHours))
	w.Header().Set("X-ClashRev-Nodes", strconv.Itoa(len(result.Nodes)))
	w.Header().Set("X-ClashRev-Regions", strconv.Itoa(result.Regions))
	w.Header().Set("X-ClashRev-Lucky-Date", lucky.Date)
	if info := service.FormatUserInfo(subscription.UserInfo); info != "" {
		w.Header().Set("Subscription-Userinfo", info)
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(subscription.Body)
}

func (s *Server) handleSubscriptionMeta(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	subscription, err := s.svc.SubscriptionByToken(ctx, r.PathValue("token"))
	if err != nil {
		if errors.Is(err, service.ErrNotFound) {
			http.Error(w, "subscription not found", http.StatusNotFound)
			return
		}
		http.Error(w, "subscription temporarily unavailable", http.StatusServiceUnavailable)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"name":     subscription.Profile.Name,
		"nodes":    len(subscription.Result.Nodes),
		"regions":  subscription.Result.Regions,
		"warnings": subscription.Result.Warnings,
		"groups":   subscription.Result.Groups,
	})
}

func (s *Server) handleStatic(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/api/") {
		writeError(w, http.StatusNotFound, "not_found", "接口不存在")
		return
	}
	requestPath := path.Clean("/" + r.URL.Path)
	if requestPath == "/" {
		requestPath = "/index.html"
	}
	name := strings.TrimPrefix(requestPath, "/")
	if name == "" || strings.Contains(name, "..") || !fs.ValidPath(name) {
		http.NotFound(w, r)
		return
	}
	raw, err := fs.ReadFile(s.assets, name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	switch {
	case strings.HasSuffix(name, ".html"):
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
	case strings.HasSuffix(name, ".js"):
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	case strings.HasSuffix(name, ".css"):
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
	case strings.HasSuffix(name, ".svg"):
		w.Header().Set("Content-Type", "image/svg+xml")
	case strings.HasSuffix(name, ".png"):
		w.Header().Set("Content-Type", "image/png")
	case strings.HasSuffix(name, ".json"):
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
	default:
		w.Header().Set("Content-Type", "application/octet-stream")
	}
	w.Header().Set("Cache-Control", "no-cache")
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(raw))
}

func (s *Server) auth(next http.Handler) http.Handler {
	if s.cfg.AdminToken == "" {
		return next
	}
	expected := sha256.Sum256([]byte(s.cfg.AdminToken))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/api/") {
			next.ServeHTTP(w, r)
			return
		}
		token := strings.TrimSpace(r.Header.Get("X-Admin-Token"))
		if token == "" {
			authHeader := r.Header.Get("Authorization")
			if strings.HasPrefix(strings.ToLower(authHeader), "bearer ") {
				token = strings.TrimSpace(authHeader[7:])
			}
		}
		actual := sha256.Sum256([]byte(token))
		if token == "" || subtle.ConstantTimeCompare(actual[:], expected[:]) != 1 {
			w.Header().Set("WWW-Authenticate", `Bearer realm="ClashRev"`)
			writeError(w, http.StatusUnauthorized, "unauthorized", "需要管理令牌")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) logging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		recorder := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(recorder, r)
		if r.URL.Path == "/healthz" {
			return
		}
		s.log.Info("http",
			"method", r.Method,
			"path", redactPath(r.URL.Path),
			"status", recorder.status,
			"bytes", recorder.bytes,
			"duration_ms", time.Since(start).Milliseconds(),
		)
	})
}

func (s *Server) recoverer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if recovered := recover(); recovered != nil {
				s.log.Error("HTTP panic", "panic", recovered, "path", redactPath(r.URL.Path))
				writeError(w, http.StatusInternalServerError, "internal", "服务器内部错误")
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func (s *Server) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; font-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'")
		next.ServeHTTP(w, r)
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
	bytes  int
}

func (r *statusRecorder) WriteHeader(status int) {
	r.status = status
	r.ResponseWriter.WriteHeader(status)
}

func (r *statusRecorder) Write(data []byte) (int, error) {
	n, err := r.ResponseWriter.Write(data)
	r.bytes += n
	return n, err
}

// Flush keeps streaming handlers working through the logging wrapper.
func (r *statusRecorder) Flush() {
	if flusher, ok := r.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

// Unwrap allows http.NewResponseController to reach the underlying writer.
func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

func (s *Server) writeServiceError(w http.ResponseWriter, err error) {
	var upstream *fetch.UpstreamError
	switch {
	case errors.Is(err, service.ErrInvalid):
		writeError(w, http.StatusBadRequest, "invalid", err.Error())
	case errors.Is(err, service.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, service.ErrConflict):
		writeError(w, http.StatusConflict, "conflict", err.Error())
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		writeError(w, http.StatusGatewayTimeout, "timeout", "操作超时，请稍后重试")
	case errors.As(err, &upstream):
		// The provider answered with a non-2xx status: report its status and
		// sanitized body verbatim instead of a misleading "internal error".
		s.log.Warn("上游返回错误", "status", upstream.Status, "error", upstream.Error())
		writeError(w, http.StatusBadGateway, "upstream_error", upstream.Error())
	case errors.Is(err, service.ErrUpstream):
		// Transport, timeout or parsing failures caused by the provider. The
		// service wrapper keeps the original message.
		s.log.Warn("上游错误", "error", err)
		writeError(w, http.StatusBadGateway, "upstream_error", err.Error())
	default:
		s.log.Error("API 失败", "error", err)
		writeError(w, http.StatusInternalServerError, "internal", "服务器内部错误")
	}
}

func decodeJSON(w http.ResponseWriter, r *http.Request, destination any) error {
	return decodeJSONLimit(w, r, destination, 1<<20)
}

func decodeJSONLimit(w http.ResponseWriter, r *http.Request, destination any, limit int64) error {
	contentType := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	if !strings.HasPrefix(contentType, "application/json") {
		return fmt.Errorf("%w: Content-Type 必须是 application/json", errUnsupportedMediaType)
	}
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	defer r.Body.Close()
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(destination); err != nil {
		if errors.Is(err, io.EOF) {
			return errors.New("请求体不能为空")
		}
		return fmt.Errorf("请求 JSON 无效: %w", err)
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return errors.New("请求体只能包含一个 JSON 对象")
	}
	return nil
}

var errUnsupportedMediaType = errors.New("unsupported media type")

func writeDecodeError(w http.ResponseWriter, err error) {
	status := http.StatusBadRequest
	code := "bad_json"
	message := err.Error()
	if errors.Is(err, errUnsupportedMediaType) {
		status = http.StatusUnsupportedMediaType
		code = "unsupported_media_type"
		message = "Content-Type 必须是 application/json"
	}
	writeError(w, status, code, message)
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	encoder := json.NewEncoder(w)
	encoder.SetEscapeHTML(true)
	_ = encoder.Encode(value)
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]any{
		"error": map[string]string{
			"code":    code,
			"message": message,
		},
	})
}

func redactPath(input string) string {
	parts := strings.Split(strings.TrimPrefix(input, "/"), "/")
	if len(parts) >= 2 && parts[0] == "sub" {
		parts[1] = "[redacted]"
		return "/" + strings.Join(parts, "/")
	}
	return input
}

func queryInt(r *http.Request, key string, fallback int) int {
	raw := strings.TrimSpace(r.URL.Query().Get(key))
	if raw == "" {
		return fallback
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value < 0 {
		return fallback
	}
	return value
}

// pageParams resolves the shared ?page / ?page_size pagination parameters.
// Invalid values fall back to the first page / default size; page_size is
// capped so a client cannot request the whole retention window at once.
func pageParams(r *http.Request, defaultSize, maxSize int) (page, size int) {
	page = queryInt(r, "page", 1)
	if page < 1 {
		page = 1
	}
	size = queryInt(r, "page_size", defaultSize)
	if size <= 0 {
		size = defaultSize
	}
	if size > maxSize {
		size = maxSize
	}
	return page, size
}

func safeFilename(name string) string {
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || strings.ContainsRune(`/\\:*?"<>|`, r) {
			return '-'
		}
		return r
	}, name)
	name = strings.Trim(name, "-_ .")
	if name == "" {
		return "clashrev"
	}
	if len([]rune(name)) > 60 {
		name = string([]rune(name)[:60])
	}
	return name
}

func contentDisposition(disposition, filename string) string {
	ext := path.Ext(filename)
	base := strings.TrimSuffix(filename, ext)
	asciiBase := strings.Map(func(r rune) rune {
		if r < 0x20 || r > 0x7e || r == '"' || r == '\\' {
			return '-'
		}
		return r
	}, base)
	if strings.Trim(asciiBase, "-_ .") == "" {
		asciiBase = "clashrev"
	}
	asciiExt := strings.Map(func(r rune) rune {
		if r < 0x20 || r > 0x7e || r == '"' || r == '\\' {
			return '-'
		}
		return r
	}, ext)
	ascii := asciiBase + asciiExt
	return fmt.Sprintf("%s; filename=%q; filename*=UTF-8''%s", disposition, ascii, url.PathEscape(filename))
}

func firstHeader(r *http.Request, key string) string {
	values := r.Header.Values(key)
	if len(values) == 0 {
		return ""
	}
	return strings.TrimSpace(strings.Split(values[0], ",")[0])
}
