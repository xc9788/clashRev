package core

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/metacubex/mihomo/component/geodata"
	_ "github.com/metacubex/mihomo/component/geodata/standard"
	"github.com/metacubex/mihomo/component/mmdb"
	C "github.com/metacubex/mihomo/constant"

	"clashrev/internal/model"
)

type geoAsset struct {
	key  string
	name string
	path func() string
	url  string
}

func (e *Engine) geoAssets() []geoAsset {
	return []geoAsset{
		{key: "mmdb", name: "GeoIP MMDB", path: C.Path.MMDB, url: e.opts.GeoMMDBURL},
		{key: "geoip", name: "GeoIP.dat", path: C.Path.GeoIP, url: e.opts.GeoIPURL},
		{key: "geosite", name: "GeoSite.dat", path: C.Path.GeoSite, url: e.opts.GeoSiteURL},
		{key: "asn", name: "ASN.mmdb", path: C.Path.ASN, url: e.opts.GeoASNURL},
	}
}

func (e *Engine) geoFiles() []model.GeoFile {
	if !e.opts.Enabled {
		return nil
	}
	e.geoMu.Lock()
	remote := make(map[string]int64, len(e.geo.remote))
	for key, size := range e.geo.remote {
		remote[key] = size
	}
	e.geoMu.Unlock()

	assets := e.geoAssets()
	out := make([]model.GeoFile, 0, len(assets))
	for _, asset := range assets {
		item := model.GeoFile{Key: asset.key, Name: asset.name}
		info, err := os.Stat(asset.path())
		if err == nil {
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

// CheckGeo compares local geodata file sizes with the configured mirrors.
// The comparison is intentionally cheap (HEAD/Range) and only a hint; the
// update path still validates the downloaded database.
func (e *Engine) CheckGeo(ctx context.Context) error {
	if !e.opts.Enabled {
		return errors.New("mihomo 内核未启用")
	}
	client := &http.Client{Timeout: 15 * time.Second}
	remote := make(map[string]int64)
	var errs []string
	for _, asset := range e.geoAssets() {
		if strings.TrimSpace(asset.url) == "" {
			continue
		}
		size, err := remoteSize(ctx, client, asset.url)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", asset.name, err))
			continue
		}
		if size > 0 {
			remote[asset.key] = size
		}
	}
	e.geoMu.Lock()
	e.geo.remote = remote
	now := time.Now()
	e.geo.checked = &now
	if len(errs) > 0 {
		e.geo.err = strings.Join(errs, "; ")
	} else {
		e.geo.err = ""
	}
	e.geoMu.Unlock()
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "; "))
	}
	return nil
}

// UpdateGeo downloads and validates the geodata files. It is serialized so a
// file is never written by two requests at once.
func (e *Engine) UpdateGeo(ctx context.Context) error {
	if !e.opts.Enabled {
		return errors.New("mihomo 内核未启用")
	}
	e.geoRunMu.Lock()
	defer e.geoRunMu.Unlock()

	e.geoMu.Lock()
	if e.geo.updating {
		e.geoMu.Unlock()
		return errors.New("GEO 数据正在更新")
	}
	e.geo.updating = true
	e.geo.err = ""
	e.geoMu.Unlock()

	var errs []error
	client := &http.Client{Timeout: 15 * time.Second}
	for _, asset := range e.geoAssets() {
		if strings.TrimSpace(asset.url) == "" {
			continue
		}
		if info, err := os.Stat(asset.path()); err == nil {
			if remote, err := remoteSize(ctx, client, asset.url); err == nil && remote > 0 && remote == info.Size() {
				continue
			}
		}
		if err := e.downloadGeoAsset(ctx, asset); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", asset.name, err))
		}
	}
	err := errors.Join(errs...)

	e.geoMu.Lock()
	e.geo.updating = false
	now := time.Now()
	e.geo.checked = &now
	if err != nil {
		e.geo.err = err.Error()
	} else {
		e.geo.err = ""
	}
	e.geoMu.Unlock()
	if err == nil {
		_ = e.CheckGeo(ctx)
	}
	return err
}

// ensureGeo prepares the databases required by the generated rules. It is
// called before hub.Parse, so it must not use mihomo's internal HTTP client:
// once the hub is running that client routes requests through the selected
// proxy, which would make a broken node prevent geodata repair.
func (e *Engine) ensureGeo(ctx context.Context, needGeoSite, needASN bool) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	mmdbAsset := e.geoAssets()[0]
	if err := e.ensureGeoAsset(ctx, mmdbAsset); err != nil {
		return fmt.Errorf("GeoIP MMDB 不可用: %w", err)
	}
	for _, asset := range e.geoAssets() {
		if (asset.key == "geosite" && needGeoSite) || (asset.key == "asn" && needASN) {
			if err := e.ensureGeoAsset(ctx, asset); err != nil {
				return fmt.Errorf("%s 不可用: %w", asset.name, err)
			}
		}
	}
	return nil
}

func (e *Engine) ensureGeoAsset(ctx context.Context, asset geoAsset) error {
	path := asset.path()
	if _, err := os.Stat(path); err == nil {
		if err := verifyGeoAsset(asset.key, path); err == nil {
			return nil
		}
		e.log.Warn("GEO 文件校验失败，重新下载", "file", asset.name)
	}
	if strings.TrimSpace(asset.url) == "" {
		return errors.New("下载地址为空")
	}
	return e.downloadGeoAsset(ctx, asset)
}

func (e *Engine) downloadGeoAsset(ctx context.Context, asset geoAsset) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, asset.url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "clashrev")
	// Use a direct transport. Do not use mihomo's component/http here: it
	// dispatches through the running tunnel and can be blocked by a dead node.
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyFromEnvironment}, Timeout: 5 * time.Minute}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	dir := filepath.Dir(asset.path())
	tmp, err := os.CreateTemp(dir, ".geo-*")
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
	if err := os.Rename(tmpName, asset.path()); err != nil {
		// Windows cannot replace an existing file atomically. Keep the old
		// file if possible; this path is mainly for cross-platform tests.
		if removeErr := os.Remove(asset.path()); removeErr != nil && !os.IsNotExist(removeErr) {
			return err
		}
		if err := os.Rename(tmpName, asset.path()); err != nil {
			return err
		}
	}
	e.reloadGeo(asset.key)
	return nil
}

func verifyGeoAsset(key, path string) error {
	switch key {
	case "mmdb", "asn":
		if !mmdb.Verify(path) {
			return errors.New("不是有效的 MMDB 文件")
		}
		return nil
	case "geoip", "geosite":
		loader, err := geodata.GetGeoDataLoader("standard")
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if key == "geoip" {
			_, err = loader.LoadIPByBytes(data, "cn")
		} else {
			_, err = loader.LoadSiteByBytes(data, "cn")
		}
		return err
	default:
		return fmt.Errorf("未知 GEO 类型 %q", key)
	}
}

func (e *Engine) reloadGeo(key string) {
	switch key {
	case "mmdb":
		mmdb.ReloadIP()
	case "asn":
		mmdb.ReloadASN()
	case "geoip":
		geodata.ClearGeoIPCache()
	case "geosite":
		geodata.ClearGeoSiteCache()
	}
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
		if resp.StatusCode == http.StatusOK {
			if size := resp.ContentLength; size > 0 {
				return size, nil
			}
		}
	}
	// Some release CDNs reject HEAD. A one-byte ranged GET is a useful
	// fallback and keeps the request cheap.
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
