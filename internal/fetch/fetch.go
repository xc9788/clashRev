// Package fetch retrieves upstream subscriptions with conditional requests,
// response limits and expiry metadata parsing.
package fetch

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"clashrev/internal/model"
)

// Result is a successful HTTP fetch (including 304 responses).
type Result struct {
	Body         []byte
	Status       int
	ETag         string
	LastModified string
	ContentType  string
	NotModified  bool
	UserInfo     *model.SubscriptionUserInfo
	UpdateHours  int
	ExpiresAt    *time.Time
}

// UpstreamError reports a non-2xx response from the subscription provider. It
// keeps the provider's status code and a bounded, sanitized excerpt of the
// response body so the console and API can show what the provider actually
// returned instead of a generic "internal error". Credentials that the
// provider may have reflected back are redacted before the excerpt is stored.
type UpstreamError struct {
	Status      int
	ContentType string
	Body        string
}

func (e *UpstreamError) Error() string {
	if strings.TrimSpace(e.Body) == "" {
		return fmt.Sprintf("上游返回 HTTP %d", e.Status)
	}
	return fmt.Sprintf("上游返回 HTTP %d：%s", e.Status, e.Body)
}

// ProxyConnectError reports a pull proxy that refused to open a CONNECT tunnel
// to an HTTPS subscription. Go otherwise reduces the proxy's reply to its bare
// reason phrase ("Bad Gateway"), which hides both the proxy hop and the status
// behind the failure.
type ProxyConnectError struct {
	Status int
}

func (e *ProxyConnectError) Error() string {
	return fmt.Sprintf("拉取代理建立隧道失败（HTTP %d）", e.Status)
}

// Client is a subscription HTTP client.
type Client struct {
	http     *http.Client
	maxBytes int64
	ua       string
}

type proxyContextKey struct{}

// New builds a client. Redirects are limited to five hops. Without a
// per-source proxy the transport uses the standard HTTP_PROXY/HTTPS_PROXY
// environment variables.
func New(timeout time.Duration, maxBytes int64, userAgent string) *Client {
	transport := &http.Transport{
		Proxy: func(req *http.Request) (*url.URL, error) {
			if raw, ok := req.Context().Value(proxyContextKey{}).(string); ok && raw != "" {
				return url.Parse(raw)
			}
			return http.ProxyFromEnvironment(req)
		},
		DialContext: (&net.Dialer{
			Timeout:   minDuration(timeout, 10*time.Second),
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2: true,
		// Subscription pulls are infrequent, so a fresh tunnel per fetch is
		// cheap. Keeping the connection alive would make a local proxy's
		// forwarding log show one long-lived "active" row (idle keep-alive)
		// and reuse it for later clicks, hiding individual refresh attempts.
		DisableKeepAlives:     true,
		MaxIdleConns:          32,
		MaxIdleConnsPerHost:   8,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: timeout,
		ExpectContinueTimeout: time.Second,
	}
	transport.OnProxyConnectResponse = func(_ context.Context, _ *url.URL, _ *http.Request, response *http.Response) error {
		if response.StatusCode < 200 || response.StatusCode >= 300 {
			return &ProxyConnectError{Status: response.StatusCode}
		}
		return nil
	}
	return &Client{
		http: &http.Client{
			Transport: transport,
			Timeout:   timeout,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) >= 5 {
					return errors.New("too many redirects")
				}
				if len(via) > 0 && !sameHost(via[0].URL, req.URL) {
					// Never forward credentials supplied by the user to a
					// different host. Go already strips Authorization/Cookie,
					// but custom API-key headers would otherwise leak.
					for key := range req.Header {
						switch http.CanonicalHeaderKey(key) {
						case "User-Agent", "Accept", "Accept-Encoding":
						default:
							req.Header.Del(key)
						}
					}
				}
				return nil
			},
		},
		maxBytes: maxBytes,
		ua:       userAgent,
	}
}

// Fetch downloads one subscription. etag and lastModified enable a conditional
// GET; a 304 result has NotModified=true and no body.
func (c *Client) Fetch(ctx context.Context, rawURL string, headers map[string]string, etag, lastModified string) (*Result, error) {
	return c.FetchWithProxy(ctx, rawURL, headers, etag, lastModified, "")
}

// FetchWithProxy is Fetch with an optional per-request proxy. proxy may be an
// http://, https://, socks5:// or socks5h:// URL; an empty value keeps the
// standard environment proxy behavior.
func (c *Client) FetchWithProxy(ctx context.Context, rawURL string, headers map[string]string, etag, lastModified, proxy string) (*Result, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errors.New("订阅地址必须是有效的 http/https URL")
	}
	proxy = strings.TrimSpace(proxy)
	if err := ValidateProxy(proxy); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("构造请求失败: %w", err)
	}
	if proxy != "" {
		req = req.WithContext(context.WithValue(req.Context(), proxyContextKey{}, proxy))
	}
	req.Header.Set("User-Agent", c.ua)
	req.Header.Set("Accept", "application/yaml, text/yaml, text/plain, application/octet-stream, */*")
	for key, value := range headers {
		if isForbiddenHeader(key) || strings.TrimSpace(value) == "" {
			continue
		}
		req.Header.Set(key, value)
	}
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	if lastModified != "" {
		req.Header.Set("If-Modified-Since", lastModified)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, friendlyHTTPError(err, proxy != "")
	}
	defer resp.Body.Close()

	result := &Result{
		Status:       resp.StatusCode,
		ETag:         resp.Header.Get("ETag"),
		LastModified: resp.Header.Get("Last-Modified"),
		ContentType:  resp.Header.Get("Content-Type"),
	}
	result.UserInfo = ParseUserInfo(resp.Header.Get("Subscription-Userinfo"))
	result.UpdateHours = parseUpdateInterval(resp.Header)
	if result.UserInfo != nil && result.UserInfo.Expire > 0 {
		t := time.Unix(result.UserInfo.Expire, 0)
		result.ExpiresAt = &t
	}

	if resp.StatusCode == http.StatusNotModified {
		result.NotModified = true
		return result, nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		// Surface the provider's status and reason to the caller. The body is
		// bounded and sanitized first: providers sometimes reflect the
		// token-bearing request URL in their error page.
		return nil, newUpstreamError(resp, u)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, c.maxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("读取订阅内容失败: %w", err)
	}
	if int64(len(body)) > c.maxBytes {
		return nil, fmt.Errorf("订阅体超过 %d MiB 限制", c.maxBytes>>20)
	}
	if len(body) == 0 {
		return nil, errors.New("上游返回了空响应")
	}
	result.Body = body
	return result, nil
}

// ValidateProxy checks an optional per-source fetch proxy. Empty means "use
// the process environment proxy", which is the historical behavior.
func ValidateProxy(raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	if len(raw) > 2048 {
		return errors.New("拉取代理地址过长")
	}
	if strings.ContainsAny(raw, "\r\n") {
		return errors.New("拉取代理地址不能包含换行")
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" || parsed.Hostname() == "" {
		return errors.New("拉取代理必须是有效的 http/https/socks5 地址，例如 http://127.0.0.1:7890")
	}
	switch strings.ToLower(parsed.Scheme) {
	case "http", "https":
		return nil
	case "socks5", "socks5h":
		if parsed.Port() == "" {
			return errors.New("socks5 拉取代理必须包含端口，例如 socks5://127.0.0.1:1080")
		}
		return nil
	default:
		return errors.New("拉取代理仅支持 http、https、socks5 或 socks5h 协议")
	}
}

// ParseUserInfo parses "upload=1; download=2; total=3; expire=4".
func ParseUserInfo(raw string) *model.SubscriptionUserInfo {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	info := &model.SubscriptionUserInfo{}
	found := false
	for _, part := range strings.Split(raw, ";") {
		kv := strings.SplitN(strings.TrimSpace(part), "=", 2)
		if len(kv) != 2 {
			continue
		}
		value, err := strconv.ParseInt(strings.TrimSpace(kv[1]), 10, 64)
		if err != nil {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(kv[0])) {
		case "upload":
			info.Upload = value
			found = true
		case "download":
			info.Download = value
			found = true
		case "total":
			info.Total = value
			found = true
		case "expire":
			info.Expire = value
			found = true
		}
	}
	if !found {
		return nil
	}
	return info
}

func parseUpdateInterval(header http.Header) int {
	for _, key := range []string{"Profile-Update-Interval", "X-Profile-Update-Interval"} {
		raw := strings.TrimSpace(header.Get(key))
		if raw == "" {
			continue
		}
		// The de-facto header is expressed in hours.
		if v, err := strconv.Atoi(raw); err == nil && v > 0 && v <= 24*30 {
			return v
		}
	}
	return 0
}

func isForbiddenHeader(key string) bool {
	switch strings.ToLower(strings.TrimSpace(key)) {
	case "host", "content-length", "transfer-encoding", "connection", "proxy-connection", "upgrade":
		return true
	}
	return false
}

const (
	// upstreamErrorReadLimit bounds how much of an error page is inspected.
	upstreamErrorReadLimit = 8 << 10
	// upstreamErrorTextLimit bounds the excerpt kept in UpstreamError.Body.
	upstreamErrorTextLimit = 400
)

func newUpstreamError(resp *http.Response, target *url.URL) *UpstreamError {
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, upstreamErrorReadLimit))
	contentType := resp.Header.Get("Content-Type")
	upstream := &UpstreamError{Status: resp.StatusCode, ContentType: contentType}
	if !isTextResponse(contentType, raw) {
		return upstream
	}
	text := strings.TrimSpace(string(raw))
	if strings.Contains(strings.ToLower(contentType), "html") || looksLikeHTMLResponse(raw) {
		text = htmlToText(text)
	}
	text = collapseWhitespace(text)
	text = redactUpstreamSecrets(text, target)
	if runes := []rune(text); len(runes) > upstreamErrorTextLimit {
		text = string(runes[:upstreamErrorTextLimit]) + "…"
	}
	upstream.Body = text
	return upstream
}

// isTextResponse keeps binary bodies out of user-visible messages. An empty
// Content-Type is treated as text only when the bytes are valid UTF-8 without
// NULs, which covers providers that omit the header.
func isTextResponse(contentType string, raw []byte) bool {
	ct := strings.ToLower(strings.TrimSpace(contentType))
	if strings.HasPrefix(ct, "text/") ||
		strings.Contains(ct, "json") ||
		strings.Contains(ct, "xml") ||
		strings.Contains(ct, "yaml") ||
		strings.Contains(ct, "x-www-form-urlencoded") {
		return true
	}
	if ct != "" {
		return false
	}
	return utf8.Valid(raw) && !bytes.ContainsRune(raw, 0)
}

func looksLikeHTMLResponse(raw []byte) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) > 512 {
		trimmed = trimmed[:512]
	}
	lower := strings.ToLower(string(trimmed))
	return strings.HasPrefix(lower, "<!doctype html") ||
		strings.HasPrefix(lower, "<html") ||
		strings.Contains(lower, "<head") ||
		strings.Contains(lower, "<body")
}

var (
	reHTMLScript   = regexp.MustCompile(`(?is)<script\b[^>]*>.*?</script\s*>`)
	reHTMLStyle    = regexp.MustCompile(`(?is)<style\b[^>]*>.*?</style\s*>`)
	reHTMLNoScript = regexp.MustCompile(`(?is)<noscript\b[^>]*>.*?</noscript\s*>`)
	reHTMLComment  = regexp.MustCompile(`(?s)<!--.*?-->`)
	reHTMLTag      = regexp.MustCompile(`(?s)<[^>]*>`)
)

// htmlToText reduces an upstream error page to readable text so the console
// does not render raw markup or inline scripts.
func htmlToText(raw string) string {
	raw = reHTMLScript.ReplaceAllString(raw, " ")
	raw = reHTMLStyle.ReplaceAllString(raw, " ")
	raw = reHTMLNoScript.ReplaceAllString(raw, " ")
	raw = reHTMLComment.ReplaceAllString(raw, " ")
	raw = reHTMLTag.ReplaceAllString(raw, " ")
	return html.UnescapeString(raw)
}

func collapseWhitespace(text string) string {
	return strings.Join(strings.Fields(text), " ")
}

var (
	reSecretQuery   = regexp.MustCompile(`(?i)\b(token2?|access_token|api_?key|password|passwd|secret|signature|sig)=([^&\s"'<>]+)`)
	reSecretEncoded = regexp.MustCompile(`(?i)\b(token2?|access_token|api_?key|password|passwd|secret|signature|sig)%3D([^&\s"'<>]+)`)
)

// redactUpstreamSecrets removes the request URL and its credentials from an
// upstream body before it becomes a user-visible error message.
func redactUpstreamSecrets(text string, target *url.URL) string {
	if text == "" || target == nil {
		return text
	}
	redacted := *target
	redacted.User = nil
	if redacted.RawQuery != "" {
		redacted.RawQuery = "***"
	}
	text = strings.ReplaceAll(text, target.String(), redacted.String())
	if uri := target.RequestURI(); uri != "" && uri != target.String() {
		text = strings.ReplaceAll(text, uri, redacted.RequestURI())
	}
	for key, values := range target.Query() {
		if !sensitiveQueryKey(key) {
			continue
		}
		for _, value := range values {
			if len(value) < 4 {
				continue
			}
			text = strings.ReplaceAll(text, value, "***")
			text = strings.ReplaceAll(text, url.QueryEscape(value), "***")
		}
	}
	text = reSecretQuery.ReplaceAllString(text, `${1}=***`)
	text = reSecretEncoded.ReplaceAllString(text, `${1}%3D***`)
	return text
}

func sensitiveQueryKey(key string) bool {
	switch strings.ToLower(strings.TrimSpace(key)) {
	case "token", "token2", "access_token", "api_key", "apikey", "key",
		"password", "passwd", "secret", "signature", "sig":
		return true
	}
	return false
}

func friendlyHTTPError(err error, viaProxy bool) error {
	// *url.Error includes the full request URL (and therefore the token) in
	// Error(). Unwrap before constructing any user-visible message.
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		err = urlErr.Err
	}
	var proxyErr *ProxyConnectError
	if errors.As(err, &proxyErr) {
		switch proxyErr.Status {
		case http.StatusGatewayTimeout:
			return errors.New("拉取代理建立隧道超时，当前节点可能无法访问订阅地址")
		case http.StatusBadGateway:
			return errors.New("拉取代理未能建立到订阅地址的隧道（上游 502），请检查节点是否可以访问该地址")
		default:
			return fmt.Errorf("拉取代理未能建立到订阅地址的隧道（上游 HTTP %d），请检查节点与网络", proxyErr.Status)
		}
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		if viaProxy {
			return errors.New("通过拉取代理请求订阅超时，请检查节点是否可以访问订阅地址")
		}
		return errors.New("拉取订阅超时")
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		if viaProxy {
			return errors.New("拉取代理无法解析订阅域名或代理主机")
		}
		return errors.New("无法解析订阅域名")
	}
	if errors.Is(err, context.Canceled) {
		return errors.New("拉取订阅已取消")
	}
	msg := strings.ToLower(err.Error())
	if strings.Contains(msg, "certificate") || strings.Contains(msg, "tls") || strings.Contains(msg, "x509") {
		return errors.New("TLS 握手失败，请检查证书或系统时间")
	}
	if strings.Contains(msg, "connection refused") {
		if viaProxy {
			return errors.New("拉取代理服务器拒绝连接，请检查代理地址与代理服务")
		}
		return errors.New("订阅服务器拒绝连接")
	}
	if strings.Contains(msg, "no such host") {
		if viaProxy {
			return errors.New("拉取代理无法解析订阅域名或代理主机")
		}
		return errors.New("无法解析订阅域名")
	}
	if viaProxy {
		return errors.New("通过拉取代理连接失败，请检查代理配置与代理服务")
	}
	return errors.New("拉取订阅失败，请检查网络与订阅地址")
}

func sameHost(a, b *url.URL) bool {
	return strings.EqualFold(a.Scheme, b.Scheme) && strings.EqualFold(a.Host, b.Host)
}

func minDuration(a, b time.Duration) time.Duration {
	if a < b {
		return a
	}
	return b
}
