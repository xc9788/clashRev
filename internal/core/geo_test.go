package core

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
)

func clearGeoProxyEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{"HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy"} {
		t.Setenv(key, "")
	}
}

func geoTestManager(t *testing.T, proxyPort int, mmdbURL string) *Manager {
	t.Helper()
	clearGeoProxyEnv(t)
	manager, err := New(Options{
		Enabled:       true,
		DataDir:       t.TempDir(),
		InternalPort:  proxyPort,
		GeoMMDBURL:    mmdbURL,
		GeoAutoUpdate: false,
	}, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	manager.mu.Lock()
	manager.status.Running = true
	manager.status.State = "running"
	manager.mu.Unlock()
	return manager
}

func deadLocalPort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	_ = listener.Close()
	return port
}

func proxyPort(t *testing.T, rawURL string) int {
	t.Helper()
	parsed, err := url.Parse(rawURL)
	if err != nil {
		t.Fatalf("parse proxy URL: %v", err)
	}
	port, err := strconv.Atoi(parsed.Port())
	if err != nil {
		t.Fatalf("parse proxy port: %v", err)
	}
	return port
}

func TestGeoDownloadFallsBackToLocalProxy(t *testing.T) {
	payload := bytes.Repeat([]byte("geo-payload-"), 512)
	var proxied atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxied.Add(1)
		w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
		if r.Method == http.MethodHead {
			return
		}
		_, _ = w.Write(payload)
	}))
	defer proxy.Close()

	target := "http://127.0.0.1:" + strconv.Itoa(deadLocalPort(t)) + "/GeoSite.dat"
	manager := geoTestManager(t, proxyPort(t, proxy.URL), "")
	asset := geoAsset{key: "geosite", name: "GeoSite.dat", path: filepath.Join(manager.home, "GeoSite.dat"), url: target}
	if err := manager.downloadGeoAsset(context.Background(), asset); err != nil {
		t.Fatalf("downloadGeoAsset: %v", err)
	}
	got, err := os.ReadFile(asset.path)
	if err != nil {
		t.Fatalf("read downloaded file: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("downloaded payload differs: got %d bytes, want %d", len(got), len(payload))
	}
	if proxied.Load() == 0 {
		t.Fatal("local proxy was not used after direct connection failed")
	}
}

func TestGeoCheckFallsBackToLocalProxy(t *testing.T) {
	payload := bytes.Repeat([]byte("geo-size-"), 256)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
		if r.Method == http.MethodHead {
			return
		}
		_, _ = w.Write(payload)
	}))
	defer proxy.Close()

	target := "http://127.0.0.1:" + strconv.Itoa(deadLocalPort(t)) + "/geoip.metadb"
	manager := geoTestManager(t, proxyPort(t, proxy.URL), target)
	if err := manager.CheckGeo(context.Background()); err != nil {
		t.Fatalf("CheckGeo: %v", err)
	}
	status := manager.Status()
	var found bool
	for _, file := range status.Geo {
		if file.Key == "mmdb" {
			found = true
			if file.RemoteSize != int64(len(payload)) {
				t.Fatalf("remote size = %d, want %d", file.RemoteSize, len(payload))
			}
		}
	}
	if !found {
		t.Fatal("mmdb status is missing")
	}
}

func TestGeoDownloadPrefersDirectNetwork(t *testing.T) {
	payload := bytes.Repeat([]byte("direct-payload-"), 512)
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
		if r.Method == http.MethodHead {
			return
		}
		_, _ = w.Write(payload)
	}))
	defer target.Close()

	var proxied atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxied.Add(1)
		http.Error(w, "proxy should not be used", http.StatusBadGateway)
	}))
	defer proxy.Close()

	manager := geoTestManager(t, proxyPort(t, proxy.URL), "")
	asset := geoAsset{key: "geosite", name: "GeoSite.dat", path: filepath.Join(manager.home, "GeoSite.dat"), url: target.URL}
	if err := manager.downloadGeoAsset(context.Background(), asset); err != nil {
		t.Fatalf("downloadGeoAsset: %v", err)
	}
	if proxied.Load() != 0 {
		t.Fatalf("proxy was used %d times despite direct success", proxied.Load())
	}
}

func TestGeoAttemptsWithoutRunningKernelAreDirectOnly(t *testing.T) {
	clearGeoProxyEnv(t)
	manager, err := New(Options{Enabled: true, DataDir: t.TempDir(), InternalPort: 18786}, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	attempts := manager.geoAttempts(false)
	if len(attempts) != 1 || attempts[0].name != "本地直连" {
		t.Fatalf("attempts = %#v, want a single direct attempt", attempts)
	}
	if attempts[0].proxy != nil || attempts[0].env {
		t.Fatalf("direct attempt should not use a proxy: %#v", attempts[0])
	}
}
