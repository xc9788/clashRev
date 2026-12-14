// Package gateway owns the public LAN proxy port. It authenticates users,
// enforces bandwidth quotas and forwards traffic to the loopback mihomo mixed
// port. Because it owns the public listener, the kernel can be restarted or
// upgraded without rebinding 18787.
package gateway

import (
	"bufio"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// maxGatewayLogs bounds the in-memory forwarding log ring.
const maxGatewayLogs = 1000

// defaultHandshakeTimeout bounds how long the upstream proxy may take to
// answer a CONNECT request or a SOCKS5 handshake. Without it a dead node can
// leave the client (and the live "active" log row) waiting indefinitely, which
// makes a proxy/network failure indistinguishable from a slow subscription.
const defaultHandshakeTimeout = 15 * time.Second

// relayBufSize is the copy buffer used in each direction of a forwarded
// connection. Buffers and handshake readers are pooled so a busy gateway does
// not allocate ~96 KiB per connection and then hand it to the GC.
const relayBufSize = 32 << 10

var (
	relayBufPool = sync.Pool{New: func() any {
		buffer := make([]byte, relayBufSize)
		return &buffer
	}}
	readerPool = sync.Pool{New: func() any {
		return bufio.NewReaderSize(nil, relayBufSize)
	}}
)

func acquireRelayBuf() []byte {
	return *relayBufPool.Get().(*[]byte)
}

func releaseRelayBuf(buffer []byte) {
	if cap(buffer) < relayBufSize {
		return
	}
	relayBufPool.Put(&buffer)
}

// Authenticator is implemented by the service state. Authenticate returns the
// canonical username used for usage accounting.
type Authenticator interface {
	Required() bool
	Authenticate(username, password string) (string, error)
	AddUsage(username string, bytes int64) bool
}

// Options configures the public proxy listener.
type Options struct {
	ListenAddr   string
	UpstreamAddr string
	Auth         Authenticator
	Logger       *slog.Logger
	// HandshakeTimeout bounds how long the upstream proxy may take to
	// establish a tunnel. Zero keeps defaultHandshakeTimeout.
	HandshakeTimeout time.Duration
	// OnLog receives a summary for every finished connection. It is invoked
	// from the connection goroutine, so implementations must not block; the
	// traffic recorder only enqueues.
	OnLog func(LogEntry)
}

// Status is a read-only snapshot for the control panel.
type Status struct {
	Running     bool   `json:"running"`
	Addr        string `json:"addr,omitempty"`
	Error       string `json:"error,omitempty"`
	Connections int64  `json:"connections"`
}

// TrafficSample is one second of aggregated gateway traffic.
type TrafficSample struct {
	At          time.Time `json:"at"`
	Up          int64     `json:"up"`
	Down        int64     `json:"down"`
	Connections int64     `json:"connections"`
}

// TrafficStats is the live proxy monitoring snapshot.
type TrafficStats struct {
	Up               int64           `json:"up"`
	Down             int64           `json:"down"`
	Connections      int64           `json:"connections"`
	TotalConnections int64           `json:"total_connections"`
	Samples          []TrafficSample `json:"samples"`
}

// LogEntry is one forwarded connection/request summary. Targets are reduced to
// host:port and never include credentials or URL query strings.
//
// A row is inserted as soon as the connection is accepted with Status
// "active" and updated in place when the handshake reveals the target and when
// the connection closes. This lets the console show live connections without
// creating a second row for the same connection.
type LogEntry struct {
	ID         int64     `json:"id"`
	At         time.Time `json:"at"`
	Source     string    `json:"source,omitempty"`
	User       string    `json:"user"`
	Client     string    `json:"client"`
	ClientMAC  string    `json:"client_mac,omitempty"`
	ClientName string    `json:"client_name,omitempty"`
	// ClientScope is "lan" when the client is on a directly attached network
	// (MAC is observable), "wan" when it only reaches us through a router, and
	// empty when the identity has not been resolved yet.
	ClientScope string `json:"client_scope,omitempty"`
	Target      string `json:"target"`
	// Protocol is the target's application protocol (HTTPS/HTTP/QUIC/DNS/TCP…)
	// inferred from the destination port and transport. It is best-effort: an
	// unrecognised port falls back to the transport name.
	Protocol string `json:"protocol,omitempty"`
	// Node is the outbound proxy node that actually carried this connection
	// (the first hop of mihomo's chains array), Group is the outermost policy
	// group that selected it (the last hop), and Chain is the full path from
	// the group down to the node. They are filled when the kernel exposed the
	// connection; they stay empty for very short explicit-proxy connections
	// the monitor never observed.
	Node       string `json:"node,omitempty"`
	Group      string `json:"group,omitempty"`
	Chain      string `json:"chain,omitempty"`
	Status     string `json:"status"`
	DurationMS int64  `json:"duration_ms"`
	Up         int64  `json:"up"`
	Down       int64  `json:"down"`
	Error      string `json:"error,omitempty"`
}

// LogFilter filters and paginates recent gateway logs. Offset is applied by
// the merged service view; Server.Logs only honours Limit (its ring is
// bounded) so the service can collect a full candidate page before slicing.
type LogFilter struct {
	Offset int
	Limit  int
	Source string
	User   string
	Status string
	Query  string
}

// Server is the public HTTP/SOCKS5 proxy.
type Server struct {
	opts Options
	log  *slog.Logger

	listener  net.Listener
	mu        sync.Mutex
	conns     map[net.Conn]struct{}
	closed    bool
	active    atomic.Int64
	lastErr   string
	wg        sync.WaitGroup
	upBytes   atomic.Int64
	downBytes atomic.Int64
	totalConn atomic.Int64

	sampleMu   sync.Mutex
	samples    []TrafficSample
	lastSample time.Time
	lastUp     int64
	lastDown   int64

	logMu     sync.Mutex
	logs      []*LogEntry // ring buffer; logNext is the oldest slot once full
	logIndex  map[int64]int
	logNext   int
	nextLogID int64
}

// New builds the gateway.
func New(opts Options, logger *slog.Logger) *Server {
	if logger == nil {
		logger = slog.Default()
	}
	if opts.UpstreamAddr == "" {
		opts.UpstreamAddr = "127.0.0.1:18786"
	}
	if opts.HandshakeTimeout <= 0 {
		opts.HandshakeTimeout = defaultHandshakeTimeout
	}
	return &Server{opts: opts, log: logger, conns: map[net.Conn]struct{}{}, logIndex: map[int64]int{}}
}

// Start binds the public port and serves until ctx is cancelled or Close is
// called.
func (s *Server) Start(ctx context.Context) error {
	listener, err := net.Listen("tcp", s.opts.ListenAddr)
	if err != nil {
		s.mu.Lock()
		s.lastErr = err.Error()
		s.mu.Unlock()
		return err
	}
	s.mu.Lock()
	s.listener = listener
	s.closed = false
	s.lastErr = ""
	s.mu.Unlock()
	s.log.Info("局域网代理已启动", "addr", listener.Addr().String(), "upstream", s.opts.UpstreamAddr)
	go s.sampleLoop(ctx)
	go func() {
		<-ctx.Done()
		_ = s.Close()
	}()
	for {
		conn, err := listener.Accept()
		if err != nil {
			s.mu.Lock()
			closed := s.closed
			s.mu.Unlock()
			if closed {
				return nil
			}
			s.log.Warn("代理接受连接失败", "error", err)
			continue
		}
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			conn.Close()
			return nil
		}
		s.conns[conn] = struct{}{}
		s.mu.Unlock()
		s.active.Add(1)
		s.wg.Add(1)
		go func(c net.Conn) {
			defer s.wg.Done()
			defer s.active.Add(-1)
			defer func() {
				s.mu.Lock()
				delete(s.conns, c)
				s.mu.Unlock()
				_ = c.Close()
			}()
			s.handle(c)
		}(conn)
	}
}

// Close stops accepting and drops active connections.
func (s *Server) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	listener := s.listener
	conns := make([]net.Conn, 0, len(s.conns))
	for conn := range s.conns {
		conns = append(conns, conn)
	}
	s.mu.Unlock()
	if listener != nil {
		_ = listener.Close()
	}
	for _, conn := range conns {
		_ = conn.Close()
	}
	s.wg.Wait()
	return nil
}

// DropAll closes active connections, used after auth/quota policy changes.
func (s *Server) DropAll() {
	s.mu.Lock()
	conns := make([]net.Conn, 0, len(s.conns))
	for conn := range s.conns {
		conns = append(conns, conn)
	}
	s.mu.Unlock()
	for _, conn := range conns {
		_ = conn.Close()
	}
}

// Status returns the current listener state.
func (s *Server) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	addr := ""
	if s.listener != nil {
		addr = s.listener.Addr().String()
	}
	return Status{Running: s.listener != nil && !s.closed, Addr: addr, Error: s.lastErr, Connections: s.active.Load()}
}

func (s *Server) authRequired() bool {
	return s.opts.Auth != nil && s.opts.Auth.Required()
}

type connInfo struct {
	start    time.Time
	client   string
	user     string
	target   string
	protocol string
	up       atomic.Int64
	down     atomic.Int64
	mu       sync.Mutex
	status   string
	err      string
	// entry is the live log row for this connection. It is guarded by
	// Server.logMu and updated in place so the row keeps its position and ID.
	entry *LogEntry
}

func (c *connInfo) set(status, err string) {
	c.mu.Lock()
	c.status = status
	c.err = err
	c.mu.Unlock()
}

func (s *Server) handle(conn net.Conn) {
	info := &connInfo{start: time.Now(), client: conn.RemoteAddr().String(), status: "ok"}
	s.beginLog(info)
	s.totalConn.Add(1)
	defer s.finishConnection(info)

	_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
	reader := readerPool.Get().(*bufio.Reader)
	reader.Reset(conn)
	defer func() {
		reader.Reset(nil)
		readerPool.Put(reader)
	}()
	first, err := reader.Peek(1)
	if err != nil {
		info.set("error", err.Error())
		return
	}
	if first[0] == 0x05 {
		s.handleSOCKS5(conn, reader, info)
		return
	}
	// Without proxy authentication the port still accepts arbitrary TCP
	// streams for compatibility. The first byte of every standard HTTP method
	// is one of these letters; everything else (TLS, SSH, Redis, ...) is
	// forwarded untouched.
	if !s.authRequired() && !isHTTPMethodStart(first[0]) {
		info.user = "anonymous"
		info.target = "raw"
		info.protocol = "TCP"
		s.syncLog(info)
		_ = conn.SetDeadline(time.Time{})
		s.rawForward(conn, reader, info)
		return
	}
	s.handleHTTP(conn, reader, info)
}

func (s *Server) rawForward(client net.Conn, reader *bufio.Reader, info *connInfo) {
	upstream, err := net.DialTimeout("tcp", s.opts.UpstreamAddr, 5*time.Second)
	if err != nil {
		info.set("upstream_error", err.Error())
		return
	}
	defer upstream.Close()
	_ = client.SetDeadline(time.Time{})
	var wg sync.WaitGroup
	wg.Add(2)
	copyDirection := func(dst net.Conn, src io.Reader, upload bool) {
		defer wg.Done()
		buf := acquireRelayBuf()
		defer releaseRelayBuf(buf)
		for {
			n, err := src.Read(buf)
			if n > 0 {
				if _, writeErr := dst.Write(buf[:n]); writeErr != nil {
					info.set("upstream_error", writeErr.Error())
					return
				}
				if upload {
					info.up.Add(int64(n))
					s.upBytes.Add(int64(n))
				} else {
					info.down.Add(int64(n))
					s.downBytes.Add(int64(n))
				}
			}
			if err != nil {
				return
			}
		}
	}
	go func() {
		copyDirection(upstream, reader, true)
		closeWrite(upstream)
	}()
	go func() {
		copyDirection(client, upstream, false)
		closeWrite(client)
	}()
	wg.Wait()
}

func (s *Server) handleHTTP(client net.Conn, reader *bufio.Reader, info *connInfo) {
	header, requestLine, headers, err := readHTTPHeader(reader)
	if err != nil {
		info.set("error", err.Error())
		return
	}
	info.target = parseHTTPTarget(requestLine)
	info.protocol = classifyHTTPProtocol(requestLine, info.target)
	s.syncLog(info)
	username := "anonymous"
	if s.authRequired() {
		username, err = s.authenticateHTTP(headers)
		if err != nil {
			info.set("auth_failed", err.Error())
			writeHTTPError(client, 407, "Proxy Authentication Required", "Basic realm=\"ClashRev\"")
			return
		}
	}
	info.user = username
	s.syncLog(info)
	upstream, err := net.DialTimeout("tcp", s.opts.UpstreamAddr, 5*time.Second)
	if err != nil {
		info.set("upstream_error", err.Error())
		writeHTTPError(client, 502, "Bad Gateway", "")
		return
	}
	defer upstream.Close()
	_ = client.SetDeadline(time.Time{})
	if _, err := upstream.Write(header); err != nil {
		info.set("upstream_error", err.Error())
		return
	}
	info.up.Add(int64(len(header)))
	s.upBytes.Add(int64(len(header)))
	if isConnectRequest(requestLine) {
		tunnel, ok := s.awaitTunnel(client, upstream, info)
		if !ok {
			return
		}
		// awaitTunnel validated the CONNECT reply; the tunnel may legitimately
		// stay idle afterwards, so the relay must not impose a read deadline.
		upstream = tunnel
	}
	s.relay(client, reader, upstream, username, info, 0)
}

func hasMethod(methods []byte, want byte) bool {
	for _, method := range methods {
		if method == want {
			return true
		}
	}
	return false
}

func isHTTPMethodStart(first byte) bool {
	switch first {
	case 'G', 'P', 'C', 'H', 'D', 'O', 'T':
		return true
	default:
		return false
	}
}

func (s *Server) authenticateHTTP(headers map[string]string) (string, error) {
	raw := headers["proxy-authorization"]
	if raw == "" {
		return "", errors.New("missing proxy authorization")
	}
	parts := strings.SplitN(raw, " ", 2)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Basic") {
		return "", errors.New("unsupported proxy authorization")
	}
	decoded, err := base64.StdEncoding.DecodeString(strings.TrimSpace(parts[1]))
	if err != nil {
		return "", err
	}
	user, pass, ok := strings.Cut(string(decoded), ":")
	if !ok {
		return "", errors.New("invalid basic credentials")
	}
	return s.opts.Auth.Authenticate(user, pass)
}

func (s *Server) handleSOCKS5(client net.Conn, reader *bufio.Reader, info *connInfo) {
	version, err := reader.ReadByte()
	if err != nil || version != 0x05 {
		info.set("error", "invalid SOCKS version")
		return
	}
	count, err := reader.ReadByte()
	if err != nil {
		info.set("error", err.Error())
		return
	}
	methods := make([]byte, int(count))
	if _, err := io.ReadFull(reader, methods); err != nil {
		info.set("error", err.Error())
		return
	}
	username := "anonymous"
	if s.authRequired() {
		hasUserPass := false
		for _, method := range methods {
			if method == 0x02 {
				hasUserPass = true
				break
			}
		}
		if !hasUserPass {
			_, _ = client.Write([]byte{0x05, 0xff})
			info.set("auth_failed", "client does not support username/password auth")
			return
		}
		if _, err := client.Write([]byte{0x05, 0x02}); err != nil {
			info.set("error", err.Error())
			return
		}
	} else {
		hasNoAuth := hasMethod(methods, 0x00)
		hasUserPass := hasMethod(methods, 0x02)
		if !hasNoAuth && !hasUserPass {
			_, _ = client.Write([]byte{0x05, 0xff})
			info.set("auth_failed", "client does not offer a supported auth method")
			return
		}
		method := byte(0x00)
		if !hasNoAuth {
			method = 0x02
		}
		if _, err := client.Write([]byte{0x05, method}); err != nil {
			info.set("error", err.Error())
			return
		}
		if method == 0x02 {
			// Credentials are accepted but ignored when authentication is off;
			// this keeps clients that always offer username/password working.
			version, err := reader.ReadByte()
			if err != nil || version != 0x01 {
				info.set("auth_failed", "invalid SOCKS auth version")
				return
			}
			userLen, err := reader.ReadByte()
			if err != nil {
				info.set("error", err.Error())
				return
			}
			if _, err := io.CopyN(io.Discard, reader, int64(userLen)); err != nil {
				info.set("error", err.Error())
				return
			}
			passLen, err := reader.ReadByte()
			if err != nil {
				info.set("error", err.Error())
				return
			}
			if _, err := io.CopyN(io.Discard, reader, int64(passLen)); err != nil {
				info.set("error", err.Error())
				return
			}
			if _, err := client.Write([]byte{0x01, 0x00}); err != nil {
				info.set("error", err.Error())
				return
			}
		}
	}
	if s.authRequired() {
		authVersion, err := reader.ReadByte()
		if err != nil || authVersion != 0x01 {
			info.set("auth_failed", "invalid SOCKS auth version")
			return
		}
		userLen, err := reader.ReadByte()
		if err != nil {
			info.set("error", err.Error())
			return
		}
		user := make([]byte, int(userLen))
		if _, err := io.ReadFull(reader, user); err != nil {
			info.set("error", err.Error())
			return
		}
		passLen, err := reader.ReadByte()
		if err != nil {
			info.set("error", err.Error())
			return
		}
		pass := make([]byte, int(passLen))
		if _, err := io.ReadFull(reader, pass); err != nil {
			info.set("error", err.Error())
			return
		}
		authed, authErr := s.opts.Auth.Authenticate(string(user), string(pass))
		if authErr != nil {
			_, _ = client.Write([]byte{0x01, 0x01})
			info.set("auth_failed", authErr.Error())
			return
		}
		username = authed
		if _, err := client.Write([]byte{0x01, 0x00}); err != nil {
			info.set("error", err.Error())
			return
		}
	}
	info.user = username
	request, target, err := readSOCKSRequest(reader)
	if err != nil {
		info.set("error", err.Error())
		return
	}
	info.target = target
	info.protocol = ProtocolForTarget(target)
	s.syncLog(info)
	upstream, err := net.DialTimeout("tcp", s.opts.UpstreamAddr, 5*time.Second)
	if err != nil {
		info.set("upstream_error", err.Error())
		return
	}
	defer upstream.Close()
	// mihomo's mixed port does not require authentication on loopback; perform
	// a fresh no-auth handshake and then forward the original CONNECT request.
	_ = upstream.SetReadDeadline(time.Now().Add(s.opts.HandshakeTimeout))
	if _, err := upstream.Write([]byte{0x05, 0x01, 0x00}); err != nil {
		info.set("upstream_error", err.Error())
		return
	}
	reply := make([]byte, 2)
	if _, err := io.ReadFull(upstream, reply); err != nil {
		if isTimeoutError(err) {
			info.set("upstream_error", "上游代理 SOCKS 握手超时")
		} else {
			info.set("upstream_error", "mihomo SOCKS handshake failed: "+err.Error())
		}
		return
	}
	if reply[0] != 0x05 || reply[1] != 0x00 {
		info.set("upstream_error", "mihomo SOCKS handshake failed")
		return
	}
	if _, err := upstream.Write(request); err != nil {
		info.set("upstream_error", err.Error())
		return
	}
	_ = upstream.SetReadDeadline(time.Time{})
	info.up.Add(int64(len(request)))
	s.upBytes.Add(int64(len(request)))
	_ = client.SetDeadline(time.Time{})
	// mihomo's SOCKS reply is relayed to the client; the first-byte timeout
	// keeps a stuck upstream node from leaving the connection "active"
	// forever while still allowing a slow but working node to answer.
	s.relay(client, reader, upstream, username, info, s.opts.HandshakeTimeout)
}

func readSOCKSRequest(reader *bufio.Reader) ([]byte, string, error) {
	head := make([]byte, 4)
	if _, err := io.ReadFull(reader, head); err != nil {
		return nil, "", err
	}
	raw := append([]byte(nil), head...)
	var host string
	switch head[3] {
	case 0x01:
		addr := make([]byte, 4)
		if _, err := io.ReadFull(reader, addr); err != nil {
			return nil, "", err
		}
		raw = append(raw, addr...)
		host = net.IP(addr).String()
	case 0x03:
		length := make([]byte, 1)
		if _, err := io.ReadFull(reader, length); err != nil {
			return nil, "", err
		}
		addr := make([]byte, int(length[0]))
		if _, err := io.ReadFull(reader, addr); err != nil {
			return nil, "", err
		}
		raw = append(raw, length...)
		raw = append(raw, addr...)
		host = string(addr)
	case 0x04:
		addr := make([]byte, 16)
		if _, err := io.ReadFull(reader, addr); err != nil {
			return nil, "", err
		}
		raw = append(raw, addr...)
		host = net.IP(addr).String()
	default:
		return nil, "", errors.New("unsupported SOCKS address type")
	}
	portBytes := make([]byte, 2)
	if _, err := io.ReadFull(reader, portBytes); err != nil {
		return nil, "", err
	}
	raw = append(raw, portBytes...)
	port := int(portBytes[0])<<8 | int(portBytes[1])
	return raw, net.JoinHostPort(host, strconv.Itoa(port)), nil
}

func isConnectRequest(requestLine string) bool {
	line := strings.ToUpper(strings.TrimSpace(requestLine))
	return strings.HasPrefix(line, httpMethodConnect+" ")
}

// bufferedConn keeps bytes that the response parser already read into the
// buffer. It lets the relay resume exactly where the CONNECT reply ended.
type bufferedConn struct {
	net.Conn
	reader *bufio.Reader
}

func (c *bufferedConn) Read(p []byte) (int, error) {
	return c.reader.Read(p)
}

// awaitTunnel reads the upstream proxy's CONNECT response before relaying. A
// proxy that accepts the TCP connection but never answers (a dead node or a
// blocked target) used to leave the client and the "active" log row hanging
// forever; now the handshake is bounded and a non-2xx reply is reported as an
// upstream error with the actual status.
func (s *Server) awaitTunnel(client net.Conn, upstream net.Conn, info *connInfo) (net.Conn, bool) {
	buffered := &bufferedConn{Conn: upstream, reader: bufio.NewReaderSize(upstream, 4096)}
	_ = upstream.SetReadDeadline(time.Now().Add(s.opts.HandshakeTimeout))
	response, err := http.ReadResponse(buffered.reader, &http.Request{Method: http.MethodConnect})
	if err != nil {
		_ = upstream.SetReadDeadline(time.Time{})
		if isTimeoutError(err) {
			info.set("upstream_error", "上游代理建立隧道超时，目标可能被当前节点或网络阻断")
			writeHTTPError(client, http.StatusGatewayTimeout, "Gateway Timeout", "")
		} else {
			info.set("upstream_error", "上游代理未返回隧道响应："+err.Error())
			writeHTTPError(client, http.StatusBadGateway, "Bad Gateway", "")
		}
		return nil, false
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		// Do not read the body: a misbehaving proxy may never finish it. The
		// status line is enough for the log, and closing the upstream socket
		// (deferred in handleHTTP) releases the response.
		_ = upstream.SetReadDeadline(time.Time{})
		info.set("upstream_error", "上游代理建立隧道失败："+response.Status)
		writeHTTPError(client, http.StatusBadGateway, "Bad Gateway", "")
		return nil, false
	}
	_ = upstream.SetReadDeadline(time.Time{})
	if _, err := io.WriteString(client, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		info.set("error", err.Error())
		return nil, false
	}
	return buffered, true
}

func isTimeoutError(err error) bool {
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

func (s *Server) relay(client net.Conn, clientReader *bufio.Reader, upstream net.Conn, username string, info *connInfo, firstByteTimeout time.Duration) {
	enforceQuota := s.authRequired()
	type result struct{}
	done := make(chan struct{}, 2)
	waitingFirstByte := firstByteTimeout > 0
	if waitingFirstByte {
		_ = upstream.SetReadDeadline(time.Now().Add(firstByteTimeout))
	}
	copyDirection := func(dst net.Conn, src io.Reader, upload bool) {
		defer func() { done <- result{} }()
		buf := acquireRelayBuf()
		defer releaseRelayBuf(buf)
		for {
			n, err := src.Read(buf)
			if n > 0 {
				if !upload && waitingFirstByte {
					// The upstream answered; a long-lived tunnel must not keep
					// the handshake deadline.
					waitingFirstByte = false
					_ = upstream.SetReadDeadline(time.Time{})
				}
				if enforceQuota && !s.opts.Auth.AddUsage(username, int64(n)) {
					info.set("quota", "流量配额已用尽")
					return
				}
				if _, writeErr := dst.Write(buf[:n]); writeErr != nil {
					info.set("upstream_error", writeErr.Error())
					return
				}
				if upload {
					info.up.Add(int64(n))
					s.upBytes.Add(int64(n))
				} else {
					info.down.Add(int64(n))
					s.downBytes.Add(int64(n))
				}
			}
			if err != nil {
				if !upload && waitingFirstByte && isTimeoutError(err) {
					info.set("upstream_error", "上游代理在限定时间内没有返回数据，目标可能无法访问")
				}
				return
			}
		}
	}
	go copyDirection(upstream, clientReader, true)
	go copyDirection(client, upstream, false)
	<-done
	_ = client.Close()
	_ = upstream.Close()
	<-done
}

// beginLog inserts the live row for a newly accepted connection. The row is
// visible immediately with status "active"; syncLog enriches it once the
// target is known, and finishConnection replaces it with the final status.
func (s *Server) beginLog(info *connInfo) {
	entry := &LogEntry{
		At:       info.start,
		Source:   "代理",
		User:     logUser(info.user),
		Client:   info.client,
		Target:   logTarget(info.target),
		Protocol: info.protocol,
		Status:   "active",
	}
	s.logMu.Lock()
	s.nextLogID++
	entry.ID = s.nextLogID
	info.entry = entry
	s.storeLogLocked(entry)
	s.logMu.Unlock()
}

// syncLog updates the live row without changing its ID or position. It is
// called after the proxy handshake reveals the user/target and never from the
// per-byte relay path.
func (s *Server) syncLog(info *connInfo) {
	s.logMu.Lock()
	defer s.logMu.Unlock()
	entry := info.entry
	if entry == nil {
		return
	}
	entry.User = logUser(info.user)
	entry.Target = logTarget(info.target)
	entry.Protocol = info.protocol
	entry.Up = info.up.Load()
	entry.Down = info.down.Load()
	entry.DurationMS = time.Since(info.start).Milliseconds()
	if entry.DurationMS < 0 {
		entry.DurationMS = 0
	}
	s.storeOrUpdateLogLocked(entry)
}

func (s *Server) finishConnection(info *connInfo) {
	info.mu.Lock()
	status := info.status
	errText := info.err
	info.mu.Unlock()
	if status == "" {
		status = "ok"
	}
	target := logTarget(info.target)
	protocol := info.protocol
	if protocol == "" && target != "—" && target != "raw" {
		protocol = ProtocolForTarget(target)
	}
	duration := time.Since(info.start).Milliseconds()
	if duration < 0 {
		duration = 0
	}
	s.logMu.Lock()
	entry := info.entry
	if entry == nil {
		// Direct callers (notably tests) may finish a connection that never
		// went through beginLog. Keep the historical append-only behaviour.
		s.nextLogID++
		entry = &LogEntry{ID: s.nextLogID, At: info.start, Source: "代理"}
		info.entry = entry
	}
	entry.User = logUser(info.user)
	entry.Client = info.client
	entry.Target = target
	entry.Protocol = protocol
	entry.Status = status
	entry.DurationMS = duration
	entry.Up = info.up.Load()
	entry.Down = info.down.Load()
	entry.Error = errText
	s.storeOrUpdateLogLocked(entry)
	s.logMu.Unlock()
	s.emitLog(*entry)
}

// storeLogLocked appends one row to the bounded ring. The caller holds logMu.
func (s *Server) storeLogLocked(entry *LogEntry) {
	if s.logIndex == nil {
		s.logIndex = map[int64]int{}
	}
	if len(s.logs) < maxGatewayLogs {
		s.logIndex[entry.ID] = len(s.logs)
		s.logs = append(s.logs, entry)
		return
	}
	if old := s.logs[s.logNext]; old != nil {
		delete(s.logIndex, old.ID)
	}
	s.logs[s.logNext] = entry
	s.logIndex[entry.ID] = s.logNext
	s.logNext = (s.logNext + 1) % maxGatewayLogs
}

// storeOrUpdateLogLocked updates a row in place when it is still in the ring,
// otherwise inserts it again (the row may have been evicted while active).
func (s *Server) storeOrUpdateLogLocked(entry *LogEntry) {
	if entry == nil {
		return
	}
	if index, ok := s.logIndex[entry.ID]; ok && index >= 0 && index < len(s.logs) {
		if current := s.logs[index]; current != nil && current.ID == entry.ID {
			s.logs[index] = entry
			return
		}
	}
	s.storeLogLocked(entry)
}

// AnnotateLog persists the kernel's resolved outbound path on an existing log
// row. The service calls it when it later observes the matching mihomo
// connection, so a page reload does not depend on the short-lived route cache
// and keeps showing the node that actually carried the connection. Missing
// fields are filled only once; a later poll cannot rewrite history. Rows that
// have been evicted from the ring are ignored.
func (s *Server) AnnotateLog(id int64, node, group, chain, protocol string) {
	s.logMu.Lock()
	defer s.logMu.Unlock()
	index, ok := s.logIndex[id]
	if !ok || index < 0 || index >= len(s.logs) {
		return
	}
	entry := s.logs[index]
	if entry == nil || entry.ID != id {
		return
	}
	if entry.Node == "" {
		entry.Node = node
	}
	if entry.Group == "" {
		entry.Group = group
	}
	if entry.Chain == "" {
		entry.Chain = chain
	}
	if entry.Protocol == "" {
		entry.Protocol = protocol
	}
}

func logUser(user string) string {
	if user == "" {
		return "anonymous"
	}
	return user
}

func logTarget(target string) string {
	if target == "" {
		return "—"
	}
	return target
}

func (s *Server) emitLog(entry LogEntry) {
	if s.opts.OnLog == nil {
		return
	}
	defer func() {
		if recovered := recover(); recovered != nil {
			s.log.Error("转发日志回调异常", "error", recovered)
		}
	}()
	s.opts.OnLog(entry)
}

func (s *Server) sampleLoop(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	s.sampleMu.Lock()
	s.lastUp = s.upBytes.Load()
	s.lastDown = s.downBytes.Load()
	s.sampleMu.Unlock()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			s.mu.Lock()
			closed := s.closed
			s.mu.Unlock()
			if closed {
				return
			}
			up := s.upBytes.Load()
			down := s.downBytes.Load()
			s.sampleMu.Lock()
			sample := TrafficSample{At: now, Up: up - s.lastUp, Down: down - s.lastDown, Connections: s.active.Load()}
			s.lastUp, s.lastDown = up, down
			s.samples = append(s.samples, sample)
			if len(s.samples) > 180 {
				s.samples = append([]TrafficSample(nil), s.samples[len(s.samples)-180:]...)
			}
			s.sampleMu.Unlock()
		}
	}
}

// Stats returns live totals and the last few minutes of one-second samples.
func (s *Server) Stats() TrafficStats {
	s.sampleMu.Lock()
	samples := append([]TrafficSample(nil), s.samples...)
	s.sampleMu.Unlock()
	return TrafficStats{
		Up:               s.upBytes.Load(),
		Down:             s.downBytes.Load(),
		Connections:      s.active.Load(),
		TotalConnections: s.totalConn.Load(),
		Samples:          samples,
	}
}

// Logs returns newest-first forwarded connection summaries, including active
// connections. Active rows carry Status "active" until finishConnection runs.
func (s *Server) Logs(filter LogFilter) []LogEntry {
	limit := filter.Limit
	if limit <= 0 {
		limit = 200
	}
	if limit > 1000 {
		limit = 1000
	}
	query := strings.ToLower(strings.TrimSpace(filter.Query))
	source := strings.TrimSpace(filter.Source)
	user := strings.TrimSpace(filter.User)
	status := strings.TrimSpace(filter.Status)
	s.logMu.Lock()
	snapshot := make([]LogEntry, 0, len(s.logs))
	for _, entry := range s.logs {
		if entry != nil {
			snapshot = append(snapshot, *entry)
		}
	}
	next := s.logNext
	s.logMu.Unlock()
	full := len(snapshot) == maxGatewayLogs
	out := make([]LogEntry, 0, limit)
	for i := 0; i < len(snapshot) && len(out) < limit; i++ {
		var index int
		if full {
			index = (next - 1 - i + maxGatewayLogs) % maxGatewayLogs
		} else {
			index = len(snapshot) - 1 - i
		}
		entry := snapshot[index]
		if source != "" && entry.Source != source {
			continue
		}
		if user != "" && entry.User != user {
			continue
		}
		if status != "" && entry.Status != status {
			continue
		}
		if query != "" {
			haystack := strings.ToLower(entry.Source + " " + entry.User + " " + entry.Client + " " + entry.Target + " " + entry.Status + " " + entry.Error)
			if !strings.Contains(haystack, query) {
				continue
			}
		}
		out = append(out, entry)
	}
	return out
}

// ClearLogs drops the in-memory log ring.
func (s *Server) ClearLogs() {
	s.logMu.Lock()
	s.logs = nil
	s.logNext = 0
	s.logIndex = map[int64]int{}
	s.logMu.Unlock()
}

func parseHTTPTarget(requestLine string) string {
	fields := strings.Fields(requestLine)
	if len(fields) < 2 {
		return "—"
	}
	target := fields[1]
	if fields[0] == httpMethodConnect {
		return target
	}
	if parsed, err := url.Parse(target); err == nil && parsed.Host != "" {
		return parsed.Host
	}
	return target
}

const httpMethodConnect = "CONNECT"

func readHTTPHeader(reader *bufio.Reader) ([]byte, string, map[string]string, error) {
	var raw []byte
	headers := map[string]string{}
	requestLine := ""
	for len(raw) < 64<<10 {
		line, err := reader.ReadString('\n')
		if err != nil {
			return nil, "", nil, err
		}
		raw = append(raw, line...)
		if line == "\r\n" || line == "\n" {
			return raw, requestLine, headers, nil
		}
		if requestLine == "" {
			requestLine = strings.TrimSpace(line)
			continue
		}
		if key, value, ok := strings.Cut(line, ":"); ok {
			headers[strings.ToLower(strings.TrimSpace(key))] = strings.TrimSpace(value)
		}
	}
	return nil, "", nil, errors.New("header too large")
}

func closeWrite(conn net.Conn) {
	if tcp, ok := conn.(*net.TCPConn); ok {
		_ = tcp.CloseWrite()
		return
	}
	_ = conn.Close()
}

func writeHTTPError(conn net.Conn, code int, message, authenticate string) {
	body := fmt.Sprintf("HTTP/1.1 %d %s\r\nContent-Length: 0\r\nConnection: close\r\n", code, message)
	if authenticate != "" {
		body += "Proxy-Authenticate: " + authenticate + "\r\n"
	}
	body += "\r\n"
	_, _ = conn.Write([]byte(body))
}
