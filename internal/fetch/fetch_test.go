package fetch

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestFetchAndConditional(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.Header.Get("If-None-Match") == `"v1"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"v1"`)
		w.Header().Set("Subscription-Userinfo", "upload=1; download=2; total=100; expire=1893456000")
		w.Header().Set("Profile-Update-Interval", "12")
		w.Header().Set("Content-Type", "text/yaml")
		_, _ = w.Write([]byte("proxies:\n  - name: n\n    type: ss\n    server: 1.1.1.1\n    port: 443\n"))
	}))
	defer server.Close()

	client := New(5*time.Second, 1<<20, "test")
	first, err := client.Fetch(context.Background(), server.URL, nil, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if first.NotModified || !strings.Contains(string(first.Body), "proxies") {
		t.Fatalf("unexpected first result: %#v", first)
	}
	if first.UserInfo == nil || first.UserInfo.Total != 100 || first.ExpiresAt == nil {
		t.Fatalf("userinfo not parsed: %#v", first.UserInfo)
	}
	if first.UpdateHours != 12 {
		t.Fatalf("update hours=%d", first.UpdateHours)
	}
	second, err := client.Fetch(context.Background(), server.URL, nil, first.ETag, first.LastModified)
	if err != nil {
		t.Fatal(err)
	}
	if !second.NotModified || second.Status != http.StatusNotModified {
		t.Fatalf("expected 304: %#v", second)
	}
	if requests != 2 {
		t.Fatalf("requests=%d", requests)
	}
}

func TestFetchLimitAndErrors(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/big":
			_, _ = w.Write([]byte(strings.Repeat("x", 4096)))
		default:
			http.Error(w, "not found", http.StatusNotFound)
		}
	}))
	defer server.Close()
	client := New(5*time.Second, 1024, "test")
	if _, err := client.Fetch(context.Background(), server.URL+"/big", nil, "", ""); err == nil || !strings.Contains(err.Error(), "限制") {
		t.Fatalf("expected size error, got %v", err)
	}
	if _, err := client.Fetch(context.Background(), server.URL+"/missing", nil, "", ""); err == nil {
		t.Fatal("expected status error")
	}
	if _, err := client.Fetch(context.Background(), "ftp://example.com/sub", nil, "", ""); err == nil {
		t.Fatal("expected scheme error")
	}
}

func TestParseUserInfo(t *testing.T) {
	info := ParseUserInfo(" upload=10 ; download=20;total=30;expire=99; unknown=x ")
	if info == nil || info.Upload != 10 || info.Download != 20 || info.Total != 30 || info.Expire != 99 {
		t.Fatalf("info=%#v", info)
	}
	if ParseUserInfo("garbage") != nil {
		t.Fatal("expected nil for garbage")
	}
}

func TestForbiddenHeaders(t *testing.T) {
	if !isForbiddenHeader("Host") || !isForbiddenHeader("content-length") {
		t.Fatal("forbidden header not detected")
	}
	if isForbiddenHeader("Authorization") {
		t.Fatal("Authorization should be allowed")
	}
}

func TestErrorsDoNotLeakToken(t *testing.T) {
	client := New(time.Second, 1<<20, "test")
	_, err := client.Fetch(context.Background(), "http://127.0.0.1:1/sub?token=supersecret-token", nil, "", "")
	if err == nil {
		t.Fatal("expected connection error")
	}
	if strings.Contains(err.Error(), "supersecret") || strings.Contains(err.Error(), "token=") {
		t.Fatalf("error leaked subscription URL: %v", err)
	}
}

func TestCrossHostRedirectStripsCustomHeaders(t *testing.T) {
	var leaked string
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		leaked = r.Header.Get("X-Api-Key") + "|" + r.Header.Get("Authorization")
		_, _ = w.Write([]byte("proxies:\n  - name: n\n    type: ss\n    server: 1.1.1.1\n    port: 443\n"))
	}))
	defer target.Close()
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	defer source.Close()
	client := New(3*time.Second, 1<<20, "test")
	_, err := client.Fetch(context.Background(), source.URL+"/sub?token=secret", map[string]string{
		"X-Api-Key":     "secret-key",
		"Authorization": "Bearer secret-auth",
	}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if leaked != "|" {
		t.Fatalf("custom headers leaked across hosts: %q", leaked)
	}
}
