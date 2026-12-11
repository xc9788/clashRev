package traffic

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	remoteCacheName = "traffic-sites.remote.json"
	remoteETagName  = "traffic-sites.remote.etag"
	maxConfigSize   = 4 << 20
	maxSiteDomains  = 20000
)

var siteIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,39}$`)

// Site is one traffic category (for example douyin or bilibili). Domains are
// matched as suffixes by default; prefix a value with "=" for an exact match or
// "*.", which is also treated as a suffix.
type Site struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Disabled bool     `json:"disabled,omitempty"`
	Domains  []string `json:"domains,omitempty"`
	GeoSite  string   `json:"geosite,omitempty"`
}

// SitesConfig is the on-disk and API representation of site rules.
type SitesConfig struct {
	Version      int    `json:"version"`
	RemoteURL    string `json:"remote_url,omitempty"`
	RefreshHours int    `json:"refresh_hours,omitempty"`
	Sites        []Site `json:"sites"`
}

var defaultSites = []Site{
	{ID: "douyin", Name: "抖音", GeoSite: "DOUYIN", Domains: []string{
		"douyin.com", "douyinvod.com", "douyinpic.com", "douyinstatic.com",
		"amemv.com", "amemv.cn", "snssdk.com", "bytecdn.cn", "byteimg.com",
		"ixigua.com", "douyinact.com", "douyinact.net",
	}},
	{ID: "bilibili", Name: "哔哩哔哩", GeoSite: "BILIBILI", Domains: []string{
		"bilibili.com", "bilibili.tv", "bilivideo.com", "bilivideo.cn",
		"hdslb.com", "b23.tv", "bili2233.cn", "acgvideo.com", "biligame.com",
	}},
	{ID: "tencent", Name: "腾讯", GeoSite: "TENCENT", Domains: []string{
		"qq.com", "qqmusic.com", "gtimg.com", "qpic.cn", "qcloud.com",
		"myqcloud.com", "tencent.com", "tencentcloud.com", "weiyun.com",
	}},
	{ID: "wechat", Name: "微信", GeoSite: "WECHAT", Domains: []string{
		"weixin.qq.com", "wechat.com", "servicewechat.com", "weixinbridge.com",
	}},
	{ID: "taobao", Name: "淘宝/天猫", Domains: []string{
		"taobao.com", "tmall.com", "alicdn.com", "alipay.com", "alipayobjects.com",
		"aliyun.com", "aliyuncs.com", "1688.com", "mmstat.com",
	}},
	{ID: "jd", Name: "京东", Domains: []string{
		"jd.com", "360buyimg.com", "jdcloud.com", "jd.hk",
	}},
	{ID: "baidu", Name: "百度", Domains: []string{
		"baidu.com", "bdstatic.com", "bdimg.com", "baidupcs.com",
	}},
	{ID: "google", Name: "Google", Domains: []string{
		"google.com", "googleapis.com", "gstatic.com", "googleusercontent.com",
		"ggpht.com", "gmail.com", "googlemail.com", "withgoogle.com",
	}},
	{ID: "youtube", Name: "YouTube", Domains: []string{
		"youtube.com", "youtu.be", "ytimg.com", "googlevideo.com", "youtube-nocookie.com",
	}},
	{ID: "github", Name: "GitHub", Domains: []string{
		"github.com", "githubusercontent.com", "githubassets.com", "github.io",
		"githubapp.com",
	}},
	{ID: "apple", Name: "Apple", Domains: []string{
		"apple.com", "icloud.com", "mzstatic.com", "cdn-apple.com", "apple-cloudkit.com",
	}},
	{ID: "microsoft", Name: "微软", Domains: []string{
		"microsoft.com", "live.com", "office.com", "office365.com",
		"windowsupdate.com", "msn.com", "bing.com", "azure.com",
	}},
	{ID: "netflix", Name: "Netflix", Domains: []string{
		"netflix.com", "nflxvideo.net", "nflximg.net", "nflxext.com", "nflxso.net",
	}},
	{ID: "telegram", Name: "Telegram", Domains: []string{
		"telegram.org", "t.me", "telegram.me", "tdesktop.com", "telesco.pe",
	}},
	{ID: "x", Name: "X / Twitter", Domains: []string{
		"x.com", "twitter.com", "twimg.com", "t.co",
	}},
	{ID: "steam", Name: "Steam", Domains: []string{
		"steampowered.com", "steamcommunity.com", "steamstatic.com", "steamcontent.com",
	}},
	{ID: "spotify", Name: "Spotify", Domains: []string{
		"spotify.com", "scdn.co", "spotifycdn.com", "spotify.link",
	}},
}

type siteRulesOptions struct {
	configPath  string
	geoSitePath string
	logger      *slog.Logger
	client      *http.Client
}

type siteRules struct {
	opts siteRulesOptions
	mu   sync.RWMutex

	local       SitesConfig
	remote      SitesConfig
	remoteETag  string
	remoteAt    time.Time
	effective   []Site
	names       map[string]string
	suffix      map[string]string
	exact       map[string]string
	sitesByCode map[string][]string
	configMod   time.Time
	configSize  int64
	geoMod      time.Time
	geoSize     int64
	geoCodeKey  string
	geoRules    map[string][]string
}

func newSiteRules(opts siteRulesOptions) *siteRules {
	if opts.logger == nil {
		opts.logger = slog.Default()
	}
	if opts.client == nil {
		opts.client = &http.Client{Timeout: 30 * time.Second}
	}
	return &siteRules{opts: opts}
}

func (r *siteRules) load() error {
	if err := r.ensureConfigFile(); err != nil {
		return err
	}
	local, mod, size, err := readSitesConfig(r.opts.configPath)
	if err != nil {
		return err
	}
	r.mu.Lock()
	r.local = local
	r.configMod = mod
	r.configSize = size
	r.mu.Unlock()

	if remote, mod, _, err := readSitesConfig(filepath.Join(filepath.Dir(r.opts.configPath), remoteCacheName)); err == nil {
		r.mu.Lock()
		r.remote = remote
		r.remoteAt = mod
		r.mu.Unlock()
	}
	if etag, err := os.ReadFile(filepath.Join(filepath.Dir(r.opts.configPath), remoteETagName)); err == nil {
		r.mu.Lock()
		r.remoteETag = strings.TrimSpace(string(etag))
		r.mu.Unlock()
	}
	return r.rebuild()
}

func (r *siteRules) ensureConfigFile() error {
	if _, err := os.Stat(r.opts.configPath); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	cfg := SitesConfig{Version: 1, RefreshHours: 24, Sites: []Site{}}
	return writeSitesConfig(r.opts.configPath, cfg)
}

func readSitesConfig(path string) (SitesConfig, time.Time, int64, error) {
	info, err := os.Stat(path)
	if err != nil {
		return SitesConfig{}, time.Time{}, 0, err
	}
	if info.Size() > maxConfigSize {
		return SitesConfig{}, time.Time{}, 0, fmt.Errorf("站点规则文件超过 %d 字节", maxConfigSize)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return SitesConfig{}, time.Time{}, 0, err
	}
	var cfg SitesConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return SitesConfig{}, time.Time{}, 0, fmt.Errorf("解析站点规则 %s: %w", path, err)
	}
	if cfg.Version == 0 {
		cfg.Version = 1
	}
	return cfg, info.ModTime(), info.Size(), nil
}

func writeSitesConfig(path string, cfg SitesConfig) error {
	if cfg.Version == 0 {
		cfg.Version = 1
	}
	if cfg.Sites == nil {
		cfg.Sites = []Site{}
	}
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".traffic-sites-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}

func cloneSites(in []Site) []Site {
	out := make([]Site, len(in))
	for i, site := range in {
		out[i] = site
		out[i].Domains = append([]string(nil), site.Domains...)
	}
	return out
}

func mergeSite(base, over Site) Site {
	if over.Name != "" {
		base.Name = over.Name
	}
	if over.Domains != nil {
		base.Domains = append([]string(nil), over.Domains...)
	}
	if over.GeoSite != "" {
		base.GeoSite = over.GeoSite
	}
	if over.Disabled {
		base.Disabled = true
	}
	return base
}

func (r *siteRules) rebuild() error {
	r.mu.Lock()
	local := cloneSites(r.local.Sites)
	remote := cloneSites(r.remote.Sites)
	r.mu.Unlock()

	merged := make(map[string]Site, len(defaultSites)+len(local)+len(remote))
	order := make([]string, 0, len(defaultSites)+len(local)+len(remote))
	add := func(site Site, override bool) {
		id := strings.ToLower(strings.TrimSpace(site.ID))
		if id == "" {
			return
		}
		site.ID = id
		if current, ok := merged[id]; ok {
			if override {
				merged[id] = mergeSite(current, site)
			}
			return
		}
		if site.Name == "" {
			site.Name = id
		}
		merged[id] = site
		order = append(order, id)
	}
	for _, site := range defaultSites {
		add(site, false)
	}
	for _, site := range local {
		add(site, true)
	}
	for _, site := range remote {
		add(site, true)
	}

	effective := make([]Site, 0, len(order))
	names := make(map[string]string, len(order)+1)
	suffix := make(map[string]string, len(order)*8)
	exact := make(map[string]string)
	codes := make(map[string][]string)
	for _, id := range order {
		site := merged[id]
		if site.Disabled {
			continue
		}
		effective = append(effective, site)
		names[site.ID] = site.Name
		for _, domain := range site.Domains {
			addDomainRule(suffix, exact, site.ID, domain)
		}
		code := strings.ToUpper(strings.TrimSpace(site.GeoSite))
		if code == "" {
			code = strings.ToUpper(site.ID)
		}
		if code != "" {
			codes[code] = append(codes[code], site.ID)
		}
	}
	names["other"] = "其他"

	if len(codes) > 0 && r.opts.geoSitePath != "" {
		if info, err := os.Stat(r.opts.geoSitePath); err == nil {
			key := geoCodeKey(codes)
			r.mu.RLock()
			needParse := !info.ModTime().Equal(r.geoMod) || info.Size() != r.geoSize || key != r.geoCodeKey || r.geoRules == nil
			r.mu.RUnlock()
			if needParse {
				geo, err := loadGeoSite(r.opts.geoSitePath, codes)
				if err != nil {
					r.opts.logger.Warn("解析 GeoSite.dat 失败，仅使用内置站点规则", "error", err)
				} else {
					r.mu.Lock()
					r.geoRules = geo
					r.geoMod = info.ModTime()
					r.geoSize = info.Size()
					r.geoCodeKey = key
					r.mu.Unlock()
				}
			}
			r.mu.RLock()
			geo := r.geoRules
			r.mu.RUnlock()
			for id, domains := range geo {
				if _, ok := names[id]; !ok {
					continue
				}
				for _, domain := range domains {
					addDomainRule(suffix, exact, id, domain)
				}
			}
		}
	}

	r.mu.Lock()
	r.effective = effective
	r.names = names
	r.suffix = suffix
	r.exact = exact
	r.sitesByCode = codes
	r.mu.Unlock()
	return nil
}

func geoCodeKey(codes map[string][]string) string {
	keys := make([]string, 0, len(codes))
	for code := range codes {
		keys = append(keys, code)
	}
	sort.Strings(keys)
	return strings.Join(keys, ",")
}

func addDomainRule(suffix, exact map[string]string, siteID, raw string) {
	value := strings.ToLower(strings.TrimSpace(raw))
	if value == "" {
		return
	}
	if strings.HasPrefix(value, "=") {
		value = strings.TrimPrefix(value, "=")
		value = strings.TrimPrefix(value, ".")
		if validDomain(value) {
			exact[value] = siteID
		}
		return
	}
	value = strings.TrimPrefix(value, "*.")
	value = strings.TrimPrefix(value, ".")
	value = strings.TrimSuffix(value, ".")
	if !validDomain(value) {
		return
	}
	suffix[value] = siteID
}

func validDomain(value string) bool {
	if value == "" || len(value) > 253 {
		return false
	}
	if strings.ContainsAny(value, " /:\\*?|") {
		return false
	}
	return strings.Contains(value, ".")
}

func (r *siteRules) classify(host string) string {
	host = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if host == "" || host == "—" {
		return "other"
	}
	if parseIP(host).IsValid() {
		return "other"
	}
	r.mu.RLock()
	exact := r.exact
	suffix := r.suffix
	if id, ok := exact[host]; ok {
		r.mu.RUnlock()
		return id
	}
	for cursor := host; cursor != ""; {
		if id, ok := suffix[cursor]; ok {
			r.mu.RUnlock()
			return id
		}
		index := strings.IndexByte(cursor, '.')
		if index < 0 {
			break
		}
		cursor = cursor[index+1:]
	}
	r.mu.RUnlock()
	return "other"
}

func (r *siteRules) name(site string) string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if name, ok := r.names[site]; ok {
		return name
	}
	if site == "" || site == "other" {
		return "其他"
	}
	return site
}

func (r *siteRules) config() SitesConfig {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return SitesConfig{
		Version:      1,
		RemoteURL:    r.local.RemoteURL,
		RefreshHours: r.local.RefreshHours,
		Sites:        cloneSites(r.effective),
	}
}

func (r *siteRules) save(input SitesConfig) error {
	cleaned, err := validateSitesConfig(input)
	if err != nil {
		return err
	}
	if err := writeSitesConfig(r.opts.configPath, cleaned); err != nil {
		return err
	}
	info, err := os.Stat(r.opts.configPath)
	if err == nil {
		r.mu.Lock()
		r.configMod = info.ModTime()
		r.configSize = info.Size()
		r.mu.Unlock()
	}
	r.mu.Lock()
	previousRemote := r.local.RemoteURL
	r.local = cleaned
	r.mu.Unlock()
	if previousRemote != cleaned.RemoteURL {
		_ = os.Remove(filepath.Join(filepath.Dir(r.opts.configPath), remoteETagName))
		r.mu.Lock()
		r.remoteETag = ""
		r.mu.Unlock()
	}
	if err := r.rebuild(); err != nil {
		return err
	}
	if cleaned.RemoteURL != "" {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
			defer cancel()
			_ = r.refreshRemote(ctx)
		}()
	}
	return nil
}

func validateSitesConfig(input SitesConfig) (SitesConfig, error) {
	out := SitesConfig{Version: 1, RemoteURL: strings.TrimSpace(input.RemoteURL), RefreshHours: input.RefreshHours, Sites: []Site{}}
	if out.RemoteURL != "" {
		parsed, err := url.Parse(out.RemoteURL)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
			return SitesConfig{}, errors.New("远端规则地址必须是 http(s) URL")
		}
	}
	if out.RefreshHours <= 0 {
		out.RefreshHours = 24
	}
	if out.RefreshHours < 1 {
		out.RefreshHours = 1
	}
	if out.RefreshHours > 168 {
		out.RefreshHours = 168
	}
	seen := make(map[string]bool)
	for _, site := range input.Sites {
		site.ID = strings.ToLower(strings.TrimSpace(site.ID))
		site.Name = strings.TrimSpace(site.Name)
		if !siteIDPattern.MatchString(site.ID) {
			return SitesConfig{}, fmt.Errorf("站点 id %q 无效（仅支持小写字母、数字、- 和 _）", site.ID)
		}
		if site.ID == "other" {
			return SitesConfig{}, errors.New(`站点 id "other" 是内置的未分类站点，不能占用`)
		}
		if seen[site.ID] {
			return SitesConfig{}, fmt.Errorf("站点 id %q 重复", site.ID)
		}
		seen[site.ID] = true
		if site.Name == "" {
			site.Name = site.ID
		}
		if len(site.Domains) > maxSiteDomains {
			return SitesConfig{}, fmt.Errorf("站点 %q 的域名数量超过 %d", site.ID, maxSiteDomains)
		}
		domains := make([]string, 0, len(site.Domains))
		for _, domain := range site.Domains {
			domain = strings.TrimSpace(domain)
			if domain != "" {
				domains = append(domains, domain)
			}
		}
		site.Domains = domains
		out.Sites = append(out.Sites, site)
	}
	return out, nil
}

func (r *siteRules) reloadIfChanged() {
	info, err := os.Stat(r.opts.configPath)
	if err != nil {
		return
	}
	r.mu.RLock()
	changed := !info.ModTime().Equal(r.configMod) || info.Size() != r.configSize
	r.mu.RUnlock()
	if changed {
		cfg, mod, size, err := readSitesConfig(r.opts.configPath)
		if err != nil {
			r.opts.logger.Warn("重新读取流量站点规则失败", "error", err)
			return
		}
		r.mu.Lock()
		r.local = cfg
		r.configMod = mod
		r.configSize = size
		r.mu.Unlock()
		_ = r.rebuild()
		return
	}
	if remote, mod, _, err := readSitesConfig(filepath.Join(filepath.Dir(r.opts.configPath), remoteCacheName)); err == nil {
		r.mu.RLock()
		remoteChanged := !mod.Equal(r.remoteAt)
		r.mu.RUnlock()
		if remoteChanged {
			r.mu.Lock()
			r.remote = remote
			r.remoteAt = mod
			r.mu.Unlock()
			_ = r.rebuild()
			return
		}
	}
	// GeoSite.dat is refreshed by the core loop; rebuild when its mtime moves.
	if r.opts.geoSitePath != "" {
		if geo, err := os.Stat(r.opts.geoSitePath); err == nil {
			r.mu.RLock()
			geoChanged := !geo.ModTime().Equal(r.geoMod) || geo.Size() != r.geoSize
			r.mu.RUnlock()
			if geoChanged {
				_ = r.rebuild()
			}
		}
	}
}

func remoteHost(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" {
		return "remote"
	}
	return parsed.Host
}

func (r *siteRules) refreshRemoteIfDue(ctx context.Context) error {
	r.mu.RLock()
	remoteURL := strings.TrimSpace(r.local.RemoteURL)
	hours := r.local.RefreshHours
	last := r.remoteAt
	r.mu.RUnlock()
	if remoteURL == "" {
		return nil
	}
	if hours <= 0 {
		hours = 24
	}
	if !last.IsZero() && time.Since(last) < time.Duration(hours)*time.Hour {
		return nil
	}
	return r.refreshRemote(ctx)
}

func (r *siteRules) refreshRemote(ctx context.Context) error {
	r.mu.RLock()
	remoteURL := strings.TrimSpace(r.local.RemoteURL)
	etag := r.remoteETag
	r.mu.RUnlock()
	if remoteURL == "" {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, remoteURL, nil)
	if err != nil {
		return err
	}
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	req.Header.Set("User-Agent", "ClashRev traffic-sites/1")
	resp, err := r.opts.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotModified {
		r.mu.Lock()
		r.remoteAt = time.Now()
		r.mu.Unlock()
		return nil
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("远端规则返回 HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxConfigSize+1))
	if err != nil {
		return err
	}
	if len(raw) > maxConfigSize {
		return fmt.Errorf("远端规则超过 %d 字节", maxConfigSize)
	}
	var cfg SitesConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return fmt.Errorf("解析远端规则: %w", err)
	}
	cfg, err = validateSitesConfig(cfg)
	if err != nil {
		return fmt.Errorf("远端规则无效: %w", err)
	}
	dir := filepath.Dir(r.opts.configPath)
	if err := writeSitesConfig(filepath.Join(dir, remoteCacheName), cfg); err != nil {
		return err
	}
	etagPath := filepath.Join(dir, remoteETagName)
	if resp.Header.Get("ETag") != "" {
		_ = os.WriteFile(etagPath, []byte(resp.Header.Get("ETag")), 0o600)
	} else {
		_ = os.Remove(etagPath)
	}
	r.mu.Lock()
	r.remote = cfg
	r.remoteETag = resp.Header.Get("ETag")
	r.remoteAt = time.Now()
	r.mu.Unlock()
	if err := r.rebuild(); err != nil {
		return err
	}
	r.opts.logger.Info("流量站点规则已从远端更新", "sites", len(cfg.Sites), "host", remoteHost(remoteURL))
	return nil
}
