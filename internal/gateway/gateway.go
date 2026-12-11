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
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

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
}

// Status is a read-only snapshot for the control panel.
type Status struct {
	Running     bool   `json:"running"`
	Addr        string `json:"addr,omitempty"`
	Error       string `json:"error,omitempty"`
	Connections int64  `json:"connections"`
}

// Server is the public HTTP/SOCKS5 proxy.
type Server struct {
	opts Options
	log  *slog.Logger

	listener net.Listener
	mu       sync.Mutex
	conns    map[net.Conn]struct{}
	closed   bool
	active   atomic.Int64
	lastErr  string
	wg       sync.WaitGroup
}

// New builds the gateway.
func New(opts Options, logger *slog.Logger) *Server {
	if logger == nil {
		logger = slog.Default()
	}
	if opts.UpstreamAddr == "" {
		opts.UpstreamAddr = "127.0.0.1:18788"
	}
	return &Server{opts: opts, log: logger, conns: map[net.Conn]struct{}{}}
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

func (s *Server) handle(conn net.Conn) {
	_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
	reader := bufio.NewReaderSize(conn, 32<<10)
	if !s.authRequired() {
		_ = conn.SetDeadline(time.Time{})
		s.rawForward(conn, reader)
		return
	}
	first, err := reader.Peek(1)
	if err != nil {
		return
	}
	if first[0] == 0x05 {
		s.handleSOCKS5(conn, reader)
		return
	}
	s.handleHTTP(conn, reader)
}

func (s *Server) rawForward(client net.Conn, reader *bufio.Reader) {
	upstream, err := net.DialTimeout("tcp", s.opts.UpstreamAddr, 5*time.Second)
	if err != nil {
		return
	}
	defer upstream.Close()
	_ = client.SetDeadline(time.Time{})
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(upstream, reader)
		closeWrite(upstream)
	}()
	go func() {
		defer wg.Done()
		_, _ = io.Copy(client, upstream)
		closeWrite(client)
	}()
	wg.Wait()
}

func (s *Server) handleHTTP(client net.Conn, reader *bufio.Reader) {
	header, requestLine, headers, err := readHTTPHeader(reader)
	if err != nil {
		return
	}
	username, err := s.authenticateHTTP(headers)
	if err != nil {
		writeHTTPError(client, 407, "Proxy Authentication Required", "Basic realm=\"ClashRev\"")
		return
	}
	upstream, err := net.DialTimeout("tcp", s.opts.UpstreamAddr, 5*time.Second)
	if err != nil {
		writeHTTPError(client, 502, "Bad Gateway", "")
		return
	}
	defer upstream.Close()
	_ = client.SetDeadline(time.Time{})
	if _, err := upstream.Write(header); err != nil {
		return
	}
	_ = requestLine
	s.relay(client, reader, upstream, username)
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

func (s *Server) handleSOCKS5(client net.Conn, reader *bufio.Reader) {
	version, err := reader.ReadByte()
	if err != nil || version != 0x05 {
		return
	}
	count, err := reader.ReadByte()
	if err != nil {
		return
	}
	methods := make([]byte, int(count))
	if _, err := io.ReadFull(reader, methods); err != nil {
		return
	}
	hasUserPass := false
	for _, method := range methods {
		if method == 0x02 {
			hasUserPass = true
			break
		}
	}
	if !hasUserPass {
		_, _ = client.Write([]byte{0x05, 0xff})
		return
	}
	if _, err := client.Write([]byte{0x05, 0x02}); err != nil {
		return
	}
	authVersion, err := reader.ReadByte()
	if err != nil || authVersion != 0x01 {
		return
	}
	userLen, err := reader.ReadByte()
	if err != nil {
		return
	}
	user := make([]byte, int(userLen))
	if _, err := io.ReadFull(reader, user); err != nil {
		return
	}
	passLen, err := reader.ReadByte()
	if err != nil {
		return
	}
	pass := make([]byte, int(passLen))
	if _, err := io.ReadFull(reader, pass); err != nil {
		return
	}
	username, authErr := s.opts.Auth.Authenticate(string(user), string(pass))
	if authErr != nil {
		_, _ = client.Write([]byte{0x01, 0x01})
		return
	}
	if _, err := client.Write([]byte{0x01, 0x00}); err != nil {
		return
	}
	upstream, err := net.DialTimeout("tcp", s.opts.UpstreamAddr, 5*time.Second)
	if err != nil {
		return
	}
	defer upstream.Close()
	// mihomo's mixed port does not require authentication on loopback; perform
	// a fresh no-auth handshake and then relay the client's CONNECT request.
	if _, err := upstream.Write([]byte{0x05, 0x01, 0x00}); err != nil {
		return
	}
	reply := make([]byte, 2)
	if _, err := io.ReadFull(upstream, reply); err != nil || reply[0] != 0x05 || reply[1] != 0x00 {
		return
	}
	_ = client.SetDeadline(time.Time{})
	s.relay(client, reader, upstream, username)
}

func (s *Server) relay(client net.Conn, clientReader *bufio.Reader, upstream net.Conn, username string) {
	type result struct{}
	done := make(chan struct{}, 2)
	copyDirection := func(dst net.Conn, src io.Reader) {
		defer func() { done <- result{} }()
		buf := make([]byte, 32<<10)
		for {
			n, err := src.Read(buf)
			if n > 0 {
				if !s.opts.Auth.AddUsage(username, int64(n)) {
					return
				}
				if _, writeErr := dst.Write(buf[:n]); writeErr != nil {
					return
				}
			}
			if err != nil {
				return
			}
		}
	}
	go copyDirection(upstream, clientReader)
	go copyDirection(client, upstream)
	<-done
	_ = client.Close()
	_ = upstream.Close()
	<-done
}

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
