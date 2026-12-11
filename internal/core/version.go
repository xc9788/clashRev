package core

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	C "github.com/metacubex/mihomo/constant"
)

const mihomoModulePath = "github.com/metacubex/mihomo"

type versionCheck struct {
	latest    string
	available bool
	err       string
	url       string
	checked   *time.Time
}

type releaseInfo struct {
	TagName string `json:"tag_name"`
	HTMLURL string `json:"html_url"`
}

// moduleVersion prefers the version recorded by the Go module system. The
// mihomo source tree carries a placeholder constant unless its own release
// build injects one, so the module version is the reliable value when the
// library is embedded.
func moduleVersion() string {
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, dep := range info.Deps {
			if dep.Path == mihomoModulePath {
				return normalizeVersion(dep.Version)
			}
			if dep.Replace != nil && dep.Replace.Path == mihomoModulePath {
				return normalizeVersion(dep.Replace.Version)
			}
		}
	}
	if C.Version != "" {
		return normalizeVersion(C.Version)
	}
	return "unknown"
}

// CheckLatestVersion asks the GitHub releases API for the newest mihomo tag.
// Embedding a library means an upgrade always requires rebuilding ClashRev;
// this method only detects and surfaces the newer tag.
func (e *Engine) CheckLatestVersion(ctx context.Context) error {
	if !e.opts.VersionCheck {
		return fmt.Errorf("版本检测已关闭")
	}
	latest, releaseURL, err := e.latestRelease(ctx)
	if err != nil {
		e.setVersionError(err)
		return err
	}
	now := time.Now()
	e.versionMu.Lock()
	e.versionInfo = versionCheck{
		latest:    latest,
		available: compareVersions(latest, moduleVersion()) > 0,
		url:       releaseURL,
		checked:   &now,
	}
	e.versionMu.Unlock()
	return nil
}

func (e *Engine) latestRelease(ctx context.Context) (string, string, error) {
	var latest, releaseURL string
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.github.com/repos/MetaCubeX/mihomo/releases/latest", nil)
	if err == nil {
		req.Header.Set("Accept", "application/vnd.github+json")
		req.Header.Set("User-Agent", "clashrev")
		client := &http.Client{Timeout: 12 * time.Second}
		if resp, apiErr := client.Do(req); apiErr == nil {
			func() {
				defer resp.Body.Close()
				if resp.StatusCode != http.StatusOK {
					return
				}
				var release releaseInfo
				if json.NewDecoder(resp.Body).Decode(&release) != nil {
					return
				}
				if release.TagName != "" {
					latest = normalizeVersion(release.TagName)
					releaseURL = release.HTMLURL
				}
			}()
			if latest != "" {
				return latest, releaseURL, nil
			}
		}
	}

	// GitHub's API is rate-limited aggressively for unauthenticated clients.
	// The release redirect does not use the API and exposes the tag in the
	// final Location header, so use it as a fallback.
	req, err = http.NewRequestWithContext(ctx, http.MethodGet, "https://github.com/MetaCubeX/mihomo/releases/latest", nil)
	if err != nil {
		return "", "", err
	}
	req.Header.Set("User-Agent", "clashrev")
	client := &http.Client{
		Timeout:       12 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	location := resp.Header.Get("Location")
	if location == "" {
		return "", "", fmt.Errorf("GitHub 返回 HTTP %d，且没有版本跳转", resp.StatusCode)
	}
	idx := strings.Index(location, "/releases/tag/")
	if idx < 0 {
		return "", "", fmt.Errorf("无法从跳转地址解析版本: %s", location)
	}
	tag := normalizeVersion(location[idx+len("/releases/tag/"):])
	if tag == "" {
		return "", "", fmt.Errorf("无法从跳转地址解析版本: %s", location)
	}
	releaseURL = location
	if strings.HasPrefix(location, "/") {
		releaseURL = "https://github.com" + location
	}
	return tag, releaseURL, nil
}

func (e *Engine) setVersionError(err error) {
	now := time.Now()
	e.versionMu.Lock()
	e.versionInfo.err = err.Error()
	e.versionInfo.checked = &now
	e.versionMu.Unlock()
}

func normalizeVersion(raw string) string {
	raw = strings.TrimSpace(raw)
	raw = strings.TrimPrefix(raw, "v")
	return raw
}

// compareVersions compares dotted numeric versions. Pre-release suffixes are
// ignored: this is a "is there a newer release" hint, not a package manager.
func compareVersions(a, b string) int {
	parse := func(raw string) []int {
		raw = normalizeVersion(raw)
		if idx := strings.IndexAny(raw, "-+"); idx >= 0 {
			raw = raw[:idx]
		}
		parts := strings.Split(raw, ".")
		out := make([]int, 0, len(parts))
		for _, part := range parts {
			n, _ := strconv.Atoi(strings.TrimSpace(part))
			out = append(out, n)
		}
		return out
	}
	aParts, bParts := parse(a), parse(b)
	for i := 0; i < len(aParts) || i < len(bParts); i++ {
		var av, bv int
		if i < len(aParts) {
			av = aParts[i]
		}
		if i < len(bParts) {
			bv = bParts[i]
		}
		if av > bv {
			return 1
		}
		if av < bv {
			return -1
		}
	}
	return 0
}
