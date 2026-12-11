package core

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"clashrev/internal/model"
)

const (
	geoCheckDirectTimeout  = 6 * time.Second
	geoCheckProxyTimeout   = 10 * time.Second
	geoDownloadDirectLimit = 2 * time.Minute
	geoDownloadProxyLimit  = 5 * time.Minute
)

type geoAttempt struct {
	name    string
	proxy   *url.URL
	env     bool
	timeout time.Duration
}

type geoAsset struct {
	key  string
	name string
	path string
	url  string
}

func (m *Manager) geoAssets() []geoAsset {
	return []geoAsset{
		{key: "mmdb", name: "GeoIP MMDB", path: filepath.Join(m.home, "geoip.metadb"), url: m.opts.GeoMMDBURL},
		{key: "geoip", name: "GeoIP.dat", path: filepath.Join(m.home, "GeoIP.dat"), url: m.opts.GeoIPURL},
		{key: "geosite", name: "GeoSite.dat", path: filepath.Join(m.home, "GeoSite.dat"), url: m.opts.GeoSiteURL},
		{key: "asn", name: "ASN.mmdb", path: filepath.Join(m.home, "ASN.mmdb"), url: m.opts.GeoASNURL},
	}
}

func (m *Manager) geoFiles(remote map[string]int64) []model.GeoFile {
	if !m.opts.Enabled {
		return nil
	}
	assets := m.geoAssets()
	out := make([]model.GeoFile, 0, len(assets))
	for _, asset := range assets {
		item := model.GeoFile{Key: asset.key, Name: asset.name}
		if info, err := os.Stat(asset.path); err == nil {
			item.Exists = true
			item.Size = info.Size()
			modified := info.ModTime()
			item.ModifiedAt = &modified
		}
		if size := remote[asset.key]; size > 0 {
			item.RemoteSize = size
			if !item.Exists || item.Size != size {
				item.UpdateAvailable = true
			}
		}
		out = append(out, item)
	}
	return out
}

func hasEnvProxy() bool {
	for _, key := range []string{"HTTPS_PROXY", "HTTP_PROXY", "https_proxy", "http_proxy"} {
		if strings.TrimSpace(os.Getenv(key)) != "" {
			return true
		}
	}
	return false
}

// geoLocalProxy returns the loopback mixed port of the managed kernel when it
// is actually listening. GEO downloads try the local network first; this proxy
// is the first compensation path when a direct request is blocked.
func (m *Manager) geoLocalProxy() *url.URL {
	if !m.opts.Enabled || !m.isRunning() {
		return nil
	}
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(m.opts.InternalPort))
	conn, err := net.DialTimeout("tcp", addr, 300*time.Millisecond)
	if err != nil {
		return nil
	}
	_ = conn.Close()
	return &url.URL{Scheme: "http", Host: addr}
}

func (m *Manager) geoAttempts(download bool) []geoAttempt {
	directTimeout := geoCheckDirectTimeout
	proxyTimeout := geoCheckProxyTimeout
	if download {
		directTimeout = geoDownloadDirectLimit
		proxyTimeout = geoDownloadProxyLimit
	}
	attempts := []geoAttempt{{name: "本地直连", timeout: directTimeout}}
	if proxyURL := m.geoLocalProxy(); proxyURL != nil {
		attempts = append(attempts, geoAttempt{
			name:    "本地代理 " + proxyURL.Host,
			proxy:   proxyURL,
			timeout: proxyTimeout,
		})
	}
	if hasEnvProxy() {
		attempts = append(attempts, geoAttempt{name: "环境代理", env: true, timeout: proxyTimeout})
	}
	return attempts
}

func geoTransport(attempt geoAttempt) *http.Transport {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	switch {
	case attempt.env:
		transport.Proxy = http.ProxyFromEnvironment
	case attempt.proxy != nil:
		transport.Proxy = http.ProxyURL(attempt.proxy)
	default:
		transport.Proxy = nil
	}
	transport.DialContext = (&net.Dialer{Timeout: 8 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	transport.TLSHandshakeTimeout = 10 * time.Second
	transport.ResponseHeaderTimeout = 20 * time.Second
	transport.IdleConnTimeout = 30 * time.Second
	return transport
}

// withGeoNetwork runs a complete request against each available network path
// until one succeeds: direct first, then the local mihomo mixed port, then an
// environment proxy if one is configured. The callback must fully consume the
// response body so the per-attempt timeout can be released.
func (m *Manager) withGeoNetwork(ctx context.Context, asset geoAsset, download bool, fn func(context.Context, *http.Client) error) error {
	var errs []error
	for index, attempt := range m.geoAttempts(download) {
		if err := ctx.Err(); err != nil {
			return err
		}
		attemptCtx, cancel := context.WithTimeout(ctx, attempt.timeout)
		client := &http.Client{Transport: geoTransport(attempt), Timeout: attempt.timeout}
		err := fn(attemptCtx, client)
		cancel()
		client.CloseIdleConnections()
		if err == nil {
			if index > 0 {
				m.log.Info("GEO 请求已通过备用路径完成", "asset", asset.name, "attempt", attempt.name)
			}
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		errs = append(errs, fmt.Errorf("%s: %w", attempt.name, err))
		m.log.Warn("GEO 网络请求失败，尝试下一条路径", "asset", asset.name, "attempt", attempt.name, "error", err)
	}
	return errors.Join(errs...)
}

func (m *Manager) remoteSizeOf(ctx context.Context, asset geoAsset) (int64, error) {
	var size int64
	err := m.withGeoNetwork(ctx, asset, false, func(attemptCtx context.Context, client *http.Client) error {
		value, err := remoteSize(attemptCtx, client, asset.url)
		if err != nil {
			return err
		}
		size = value
		return nil
	})
	return size, err
}

// CheckGeo compares local file sizes with the configured mirrors.
func (m *Manager) CheckGeo(ctx context.Context) error {
	if !m.opts.Enabled {
		return errors.New("mihomo 内核未启用")
	}
	assets := make([]geoAsset, 0, len(m.geoAssets()))
	for _, asset := range m.geoAssets() {
		if strings.TrimSpace(asset.url) == "" {
			continue
		}
		assets = append(assets, asset)
	}
	type checkResult struct {
		index int
		size  int64
		err   error
	}
	results := make([]checkResult, len(assets))
	done := make(chan checkResult, len(assets))
	for index, asset := range assets {
		go func(index int, asset geoAsset) {
			size, err := m.remoteSizeOf(ctx, asset)
			done <- checkResult{index: index, size: size, err: err}
		}(index, asset)
	}
	for range assets {
		result := <-done
		results[result.index] = result
	}
	remote := make(map[string]int64)
	var errs []string
	for index, result := range results {
		asset := assets[index]
		if result.err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", asset.name, result.err))
			continue
		}
		if result.size > 0 {
			remote[asset.key] = result.size
		}
	}
	m.geoMu.Lock()
	m.geo.remote = remote
	now := time.Now()
	m.geo.checked = &now
	if len(errs) > 0 {
		m.geo.err = strings.Join(errs, "; ")
	} else {
		m.geo.err = ""
	}
	m.geoMu.Unlock()
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "; "))
	}
	return nil
}

// UpdateGeo downloads and replaces geodata, then hot-restarts the kernel so
// new files are loaded. The public gateway listener is owned elsewhere and is
// unaffected by this restart.
func (m *Manager) UpdateGeo(ctx context.Context) error {
	if !m.opts.Enabled {
		return errors.New("mihomo 内核未启用")
	}
	m.geoRunMu.Lock()
	defer m.geoRunMu.Unlock()
	m.geoMu.Lock()
	if m.geo.updating {
		m.geoMu.Unlock()
		return errors.New("GEO 数据正在更新")
	}
	m.geo.updating = true
	m.geo.err = ""
	m.geoMu.Unlock()

	var errs []error
	for _, asset := range m.geoAssets() {
		if strings.TrimSpace(asset.url) == "" {
			continue
		}
		if info, err := os.Stat(asset.path); err == nil {
			if remote, err := m.remoteSizeOf(ctx, asset); err == nil && remote > 0 && remote == info.Size() {
				continue
			}
		}
		if err := m.downloadGeoAsset(ctx, asset); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", asset.name, err))
		}
	}
	err := errors.Join(errs...)

	m.geoMu.Lock()
	m.geo.updating = false
	now := time.Now()
	m.geo.checked = &now
	if err != nil {
		m.geo.err = err.Error()
	} else {
		m.geo.err = ""
	}
	m.geoMu.Unlock()
	if err == nil {
		_ = m.CheckGeo(ctx)
		m.restartForGeo()
	}
	return err
}

func (m *Manager) restartForGeo() {
	m.applyMu.Lock()
	defer m.applyMu.Unlock()
	if !m.isRunning() {
		return
	}
	_ = m.stopLocked()
	if err := m.startLocked(context.Background()); err != nil {
		m.setError(err)
	}
}

func needsGeo(raw []byte) (geoIP, geoSite, asn bool) {
	var cfg map[string]any
	if yaml.Unmarshal(raw, &cfg) != nil {
		return false, false, false
	}
	rules, _ := cfg["rules"].([]any)
	for _, item := range rules {
		rule, _ := item.(string)
		upper := strings.ToUpper(strings.TrimSpace(rule))
		if strings.HasPrefix(upper, "GEOIP,") {
			geoIP = true
		}
		if strings.HasPrefix(upper, "IP-ASN,") {
			asn = true
		}
		if strings.HasPrefix(upper, "GEOSITE,") {
			geoSite = true
		}
	}
	return geoIP, geoSite, asn
}

func (m *Manager) ensureGeo(ctx context.Context, needGeoSite, needASN bool) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	for _, asset := range m.geoAssets() {
		required := asset.key == "mmdb" || (asset.key == "geosite" && needGeoSite) || (asset.key == "asn" && needASN)
		if !required {
			continue
		}
		if info, err := os.Stat(asset.path); err == nil && info.Size() > 1024 {
			if verifyGeoAsset(asset.key, asset.path) == nil {
				continue
			}
		}
		if strings.TrimSpace(asset.url) == "" {
			return fmt.Errorf("%s 缺失且下载地址为空", asset.name)
		}
		if err := m.downloadGeoAsset(ctx, asset); err != nil {
			return fmt.Errorf("%s 不可用: %w", asset.name, err)
		}
	}
	return nil
}

func (m *Manager) downloadGeoAsset(ctx context.Context, asset geoAsset) error {
	return m.withGeoNetwork(ctx, asset, true, func(attemptCtx context.Context, client *http.Client) error {
		return m.downloadGeoAssetOnce(attemptCtx, client, asset)
	})
}

func (m *Manager) downloadGeoAssetOnce(ctx context.Context, client *http.Client, asset geoAsset) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, asset.url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "clashrev")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	tmp, err := os.CreateTemp(m.home, ".geo-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := io.Copy(tmp, io.LimitReader(resp.Body, 512<<20)); err != nil {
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
	if err := verifyGeoAsset(asset.key, tmpName); err != nil {
		return fmt.Errorf("下载文件校验失败: %w", err)
	}
	if err := os.Rename(tmpName, asset.path); err != nil {
		if removeErr := os.Remove(asset.path); removeErr != nil && !os.IsNotExist(removeErr) {
			return err
		}
		return os.Rename(tmpName, asset.path)
	}
	return nil
}

func verifyGeoAsset(key, path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if info.Size() < 1024 {
		return errors.New("文件过小")
	}
	if key == "mmdb" || key == "asn" {
		file, err := os.Open(path)
		if err != nil {
			return err
		}
		defer file.Close()
		if _, err := file.Seek(-minInt64(info.Size(), 128<<10), io.SeekEnd); err != nil {
			return err
		}
		tail, err := io.ReadAll(io.LimitReader(file, 128<<10))
		if err != nil {
			return err
		}
		if !bytes.Contains(tail, []byte("\xab\xcd\xefMaxMind.com")) {
			return errors.New("不是有效的 MMDB 文件")
		}
	}
	return nil
}

func remoteSize(ctx context.Context, client *http.Client, rawURL string) (int64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, rawURL, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("User-Agent", "clashrev")
	resp, err := client.Do(req)
	if err == nil {
		defer resp.Body.Close()
		if resp.StatusCode == http.StatusOK && resp.ContentLength > 0 {
			return resp.ContentLength, nil
		}
	}
	req, err = http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("User-Agent", "clashrev")
	req.Header.Set("Range", "bytes=0-0")
	resp, err = client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 8))
	if resp.StatusCode != http.StatusPartialContent && resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	if total := resp.Header.Get("Content-Range"); total != "" {
		if idx := strings.LastIndex(total, "/"); idx >= 0 {
			if size, err := strconv.ParseInt(total[idx+1:], 10, 64); err == nil {
				return size, nil
			}
		}
	}
	return resp.ContentLength, nil
}

func minInt64(a, b int64) int64 {
	if a < b {
		return a
	}
	return b
}
