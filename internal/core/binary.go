package core

import (
	"archive/zip"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

type releaseAsset struct {
	Name               string `json:"name"`
	Digest             string `json:"digest"`
	BrowserDownloadURL string `json:"browser_download_url"`
}

type releaseInfo struct {
	TagName string         `json:"tag_name"`
	HTMLURL string         `json:"html_url"`
	Assets  []releaseAsset `json:"assets"`
}

type releaseCheck struct {
	latest    string
	available bool
	err       string
	url       string
	checked   *time.Time
}

var versionPattern = regexp.MustCompile(`(?i)v?(\d+\.\d+\.\d+)`)
var tagPattern = regexp.MustCompile(`^v?[0-9]+\.[0-9]+\.[0-9]+([-.][0-9A-Za-z.-]+)?$`)

func binaryVersion(path string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", errors.New("mihomo 路径为空")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, path, "-v").CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("执行 mihomo -v 失败: %w", err)
	}
	match := versionPattern.FindStringSubmatch(string(out))
	if len(match) < 2 {
		return "", fmt.Errorf("无法识别 mihomo 版本: %s", strings.TrimSpace(string(out)))
	}
	return match[1], nil
}

func (m *Manager) ensureBinary(ctx context.Context) error {
	m.mu.RLock()
	bin := m.bin
	m.mu.RUnlock()
	if info, err := os.Stat(bin); err == nil && !info.IsDir() {
		if version, err := binaryVersion(bin); err == nil {
			m.mu.Lock()
			m.status.Version = version
			m.mu.Unlock()
			return nil
		}
	}
	// Images published by the project bundle mihomo at /usr/local/bin/mihomo.
	// Seed it into the writable data directory so offline deployments start
	// without GitHub access, while runtime upgrades still target the data copy.
	if bundled := findBundledBinary(bin); bundled != "" {
		target := filepath.Join(m.home, "bin", "mihomo")
		if err := copyExecutable(bundled, target); err == nil {
			if version, err := binaryVersion(target); err == nil {
				m.mu.Lock()
				m.bin = target
				m.status.Version = version
				m.mu.Unlock()
				m.log.Info("已使用镜像内置的 mihomo 二进制", "source", bundled, "target", target, "version", version)
				return nil
			}
			_ = os.Remove(target)
		} else {
			m.log.Warn("复制内置 mihomo 失败，尝试直接使用内置二进制", "source", bundled, "error", err)
			if version, err := binaryVersion(bundled); err == nil {
				m.mu.Lock()
				m.bin = bundled
				m.status.Version = version
				m.mu.Unlock()
				return nil
			}
		}
	}
	if !m.opts.AutoDownload {
		return fmt.Errorf("找不到可用的 mihomo 可执行文件 %s；请设置 CLASHREV_MIHOMO_BIN、放入 data/mihomo/bin/mihomo，或使用内置内核镜像", bin)
	}
	tag, err := m.latestTag(ctx)
	if err != nil {
		return fmt.Errorf("查询 mihomo 最新版本失败: %w", err)
	}
	target := filepath.Join(m.home, "bin", "mihomo")
	m.setUpgrade(true, "正在下载 mihomo "+tag)
	newBin, version, err := m.downloadBinary(ctx, tag, target)
	m.setUpgrade(false, "")
	if err != nil {
		return err
	}
	m.mu.Lock()
	m.bin = newBin
	m.status.Version = version
	m.mu.Unlock()
	return nil
}

func findBundledBinary(configured string) string {
	candidates := []string{"/usr/local/bin/mihomo", "/usr/bin/mihomo", "/opt/mihomo/mihomo"}
	if path, err := exec.LookPath("mihomo"); err == nil {
		candidates = append(candidates, path)
	}
	seen := map[string]struct{}{filepath.Clean(configured): {}}
	for _, path := range candidates {
		clean := filepath.Clean(path)
		if _, exists := seen[clean]; exists {
			continue
		}
		seen[clean] = struct{}{}
		if info, err := os.Stat(clean); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return clean
		}
	}
	return ""
}

func copyExecutable(source, target string) error {
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(target), ".mihomo-copy-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := io.Copy(tmp, in); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o755); err != nil {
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
	return os.Rename(tmpName, target)
}

// CheckLatestVersion checks GitHub for the newest release.
func (m *Manager) CheckLatestVersion(ctx context.Context) error {
	if !m.opts.VersionCheck {
		return errors.New("版本检测已关闭")
	}
	release, err := m.fetchLatestRelease(ctx)
	if err != nil {
		m.versionMu.Lock()
		m.versionInfo.err = err.Error()
		now := time.Now()
		m.versionInfo.checked = &now
		m.versionMu.Unlock()
		return err
	}
	latest := normalizeVersion(release.TagName)
	current := m.currentVersion()
	m.versionMu.Lock()
	m.versionInfo = releaseCheck{
		latest:    latest,
		available: compareVersions(latest, current) > 0,
		url:       release.HTMLURL,
		checked:   func() *time.Time { now := time.Now(); return &now }(),
	}
	m.versionMu.Unlock()
	return nil
}

// Upgrade downloads, verifies and atomically switches to a newer mihomo
// binary, then restarts only the kernel process. The public gateway listener
// lives in another package and stays bound during the restart.
func (m *Manager) Upgrade(ctx context.Context, target string) error {
	m.upgradeMu.Lock()
	defer m.upgradeMu.Unlock()

	m.setUpgrade(true, "准备升级 mihomo")
	defer m.setUpgrade(false, "")
	if strings.TrimSpace(target) == "" {
		tag, err := m.latestTag(ctx)
		if err != nil {
			m.setUpgradeError(err)
			return err
		}
		target = tag
	}
	target = strings.TrimSpace(target)
	if !tagPattern.MatchString(target) {
		err := fmt.Errorf("无效的 mihomo 版本号 %q", target)
		m.setUpgradeError(err)
		return err
	}
	m.setUpgrade(true, "正在下载 mihomo "+target)
	newBin, version, err := m.downloadBinary(ctx, target, "")
	if err != nil {
		m.setUpgradeError(err)
		return err
	}
	m.setUpgrade(true, "正在切换 mihomo "+version)

	m.mu.Lock()
	oldBin := m.bin
	m.mu.Unlock()
	managed := filepath.Join(m.home, "bin", "mihomo")
	backup := managed + ".bak"

	m.applyMu.Lock()
	_ = m.stopLocked()
	_ = os.Remove(backup)
	hadOld := false
	if _, err := os.Stat(managed); err == nil {
		if err := os.Rename(managed, backup); err != nil {
			m.applyMu.Unlock()
			m.setUpgradeError(err)
			return fmt.Errorf("备份旧 mihomo 失败: %w", err)
		}
		hadOld = true
	}
	if err := os.Rename(newBin, managed); err != nil {
		if hadOld {
			_ = os.Rename(backup, managed)
		}
		m.applyMu.Unlock()
		m.setUpgradeError(err)
		return fmt.Errorf("替换 mihomo 失败: %w", err)
	}
	_ = os.Chmod(managed, 0o755)
	m.mu.Lock()
	m.bin = managed
	m.mu.Unlock()
	startErr := m.startLocked(ctx)
	m.applyMu.Unlock()
	if startErr != nil {
		// Roll back to the previous binary and try to restore service.
		m.mu.Lock()
		m.bin = oldBin
		m.mu.Unlock()
		if hadOld {
			_ = os.Remove(managed)
			_ = os.Rename(backup, managed)
			m.applyMu.Lock()
			_ = m.startLocked(ctx)
			m.applyMu.Unlock()
		}
		m.setUpgradeError(startErr)
		return fmt.Errorf("新 mihomo 启动失败，已回滚: %w", startErr)
	}
	m.mu.Lock()
	m.status.Version = version
	m.status.Upgrading = false
	m.status.UpgradeError = ""
	m.mu.Unlock()
	m.log.Info("mihomo 内核升级完成", "version", version)
	return nil
}

func (m *Manager) currentVersion() string {
	m.mu.RLock()
	version := m.status.Version
	m.mu.RUnlock()
	return normalizeVersion(version)
}

func (m *Manager) setUpgrade(active bool, progress string) {
	m.mu.Lock()
	m.status.Upgrading = active
	m.status.UpgradeProgress = progress
	if active {
		m.status.UpgradeError = ""
	}
	m.mu.Unlock()
}

func (m *Manager) setUpgradeError(err error) {
	m.mu.Lock()
	m.status.Upgrading = false
	m.status.UpgradeProgress = ""
	m.status.UpgradeError = err.Error()
	m.mu.Unlock()
	m.log.Error("mihomo 升级失败", "error", err)
}

func (m *Manager) latestTag(ctx context.Context) (string, error) {
	release, err := m.fetchLatestRelease(ctx)
	if err != nil {
		return "", err
	}
	if release.TagName == "" {
		return "", errors.New("GitHub 未返回版本号")
	}
	return release.TagName, nil
}

func (m *Manager) fetchLatestRelease(ctx context.Context) (releaseInfo, error) {
	var release releaseInfo
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.github.com/repos/MetaCubeX/mihomo/releases/latest", nil)
	if err == nil {
		req.Header.Set("Accept", "application/vnd.github+json")
		req.Header.Set("User-Agent", "clashrev")
		client := &http.Client{Timeout: 15 * time.Second}
		if resp, apiErr := client.Do(req); apiErr == nil {
			func() {
				defer resp.Body.Close()
				if resp.StatusCode != http.StatusOK {
					return
				}
				_ = json.NewDecoder(resp.Body).Decode(&release)
			}()
			if release.TagName != "" {
				return release, nil
			}
		}
	}
	// The API is rate-limited; the release redirect contains the tag even
	// when the asset list is unavailable.
	req, err = http.NewRequestWithContext(ctx, http.MethodGet, "https://github.com/MetaCubeX/mihomo/releases/latest", nil)
	if err != nil {
		return releaseInfo{}, err
	}
	req.Header.Set("User-Agent", "clashrev")
	client := &http.Client{
		Timeout:       15 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err != nil {
		return releaseInfo{}, err
	}
	defer resp.Body.Close()
	location := resp.Header.Get("Location")
	idx := strings.Index(location, "/releases/tag/")
	if idx < 0 {
		return releaseInfo{}, fmt.Errorf("无法解析 mihomo 最新版本（HTTP %d）", resp.StatusCode)
	}
	tag := location[idx+len("/releases/tag/"):]
	if tag == "" {
		return releaseInfo{}, errors.New("无法解析 mihomo 版本号")
	}
	url := location
	if strings.HasPrefix(url, "/") {
		url = "https://github.com" + url
	}
	return releaseInfo{TagName: tag, HTMLURL: url}, nil
}

func (m *Manager) fetchRelease(ctx context.Context, tag string) (releaseInfo, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.github.com/repos/MetaCubeX/mihomo/releases/tags/"+tag, nil)
	if err != nil {
		return releaseInfo{}, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "clashrev")
	client := &http.Client{Timeout: 20 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return releaseInfo{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return releaseInfo{}, fmt.Errorf("GitHub API 返回 HTTP %d", resp.StatusCode)
	}
	var release releaseInfo
	if err := json.NewDecoder(resp.Body).Decode(&release); err != nil {
		return releaseInfo{}, err
	}
	return release, nil
}

func (m *Manager) downloadBinary(ctx context.Context, tag, target string) (string, string, error) {
	release, err := m.fetchRelease(ctx, tag)
	if err != nil {
		// Mirrors and rate-limited API calls may only expose the conventional
		// download path. Verification is skipped in this fallback.
		release = releaseInfo{TagName: tag}
	}
	assetName, format := m.assetName(tag)
	var asset releaseAsset
	for _, candidate := range release.Assets {
		if candidate.Name == assetName {
			asset = candidate
			break
		}
	}
	downloadURL := asset.BrowserDownloadURL
	if downloadURL == "" {
		downloadURL = strings.TrimRight(m.opts.DownloadBase, "/") + "/" + tag + "/" + assetName
	}
	dir := filepath.Join(m.home, "bin")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", "", err
	}
	tmpDownload, err := os.CreateTemp(dir, ".mihomo-download-*")
	if err != nil {
		return "", "", err
	}
	downloadPath := tmpDownload.Name()
	defer os.Remove(downloadPath)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, downloadURL, nil)
	if err != nil {
		tmpDownload.Close()
		return "", "", err
	}
	req.Header.Set("User-Agent", "clashrev")
	client := &http.Client{Timeout: 10 * time.Minute}
	resp, err := client.Do(req)
	if err != nil {
		tmpDownload.Close()
		return "", "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		tmpDownload.Close()
		return "", "", fmt.Errorf("下载 mihomo 返回 HTTP %d", resp.StatusCode)
	}
	hasher := sha256.New()
	if _, err := io.Copy(tmpDownload, io.TeeReader(resp.Body, hasher)); err != nil {
		tmpDownload.Close()
		return "", "", err
	}
	if err := tmpDownload.Close(); err != nil {
		return "", "", err
	}
	if asset.Digest != "" {
		expected := strings.TrimPrefix(strings.ToLower(asset.Digest), "sha256:")
		if actual := hex.EncodeToString(hasher.Sum(nil)); actual != expected {
			return "", "", fmt.Errorf("mihomo 下载校验失败: got %s want %s", actual, expected)
		}
	}
	binPath, err := os.CreateTemp(dir, ".mihomo-bin-*")
	if err != nil {
		return "", "", err
	}
	binName := binPath.Name()
	binPath.Close()
	if err := extractBinary(downloadPath, binName, format); err != nil {
		os.Remove(binName)
		return "", "", err
	}
	_ = os.Chmod(binName, 0o755)
	version, err := binaryVersion(binName)
	if err != nil {
		os.Remove(binName)
		return "", "", fmt.Errorf("校验新 mihomo 可执行文件失败: %w", err)
	}
	if target != "" {
		if err := os.Rename(binName, target); err != nil {
			os.Remove(binName)
			return "", "", err
		}
		binName = target
	}
	return binName, version, nil
}

func (m *Manager) assetName(tag string) (string, string) {
	arch := runtime.GOARCH
	if arch == "amd64" {
		arch = "amd64"
	}
	switch runtime.GOOS {
	case "windows":
		return fmt.Sprintf("mihomo-windows-%s-%s.zip", arch, tag), "zip"
	default:
		return fmt.Sprintf("mihomo-%s-%s-%s.gz", runtime.GOOS, arch, tag), "gz"
	}
}

func extractBinary(archivePath, target, format string) error {
	switch format {
	case "gz":
		file, err := os.Open(archivePath)
		if err != nil {
			return err
		}
		defer file.Close()
		gz, err := gzip.NewReader(file)
		if err != nil {
			return err
		}
		defer gz.Close()
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, gz); err != nil {
			out.Close()
			return err
		}
		return out.Close()
	case "zip":
		reader, err := zip.OpenReader(archivePath)
		if err != nil {
			return err
		}
		defer reader.Close()
		for _, file := range reader.File {
			if file.FileInfo().IsDir() || !strings.HasPrefix(strings.ToLower(filepath.Base(file.Name)), "mihomo") {
				continue
			}
			src, err := file.Open()
			if err != nil {
				return err
			}
			out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
			if err != nil {
				src.Close()
				return err
			}
			_, copyErr := io.Copy(out, src)
			src.Close()
			out.Close()
			return copyErr
		}
		return errors.New("zip 中找不到 mihomo 可执行文件")
	default:
		return fmt.Errorf("不支持的压缩格式 %q", format)
	}
}

func normalizeVersion(raw string) string {
	return strings.TrimPrefix(strings.TrimSpace(raw), "v")
}

func compareVersions(a, b string) int {
	parse := func(raw string) []int {
		raw = normalizeVersion(raw)
		if idx := strings.IndexAny(raw, "-+"); idx >= 0 {
			raw = raw[:idx]
		}
		parts := strings.Split(raw, ".")
		out := make([]int, 0, len(parts))
		for _, part := range parts {
			n := 0
			fmt.Sscanf(part, "%d", &n)
			out = append(out, n)
		}
		return out
	}
	left, right := parse(a), parse(b)
	for i := 0; i < len(left) || i < len(right); i++ {
		var lv, rv int
		if i < len(left) {
			lv = left[i]
		}
		if i < len(right) {
			rv = right[i]
		}
		if lv > rv {
			return 1
		}
		if lv < rv {
			return -1
		}
	}
	return 0
}
