// Package proxy is the MITM proxy that agents' traffic goes through (ADR-005).
// It is a part: it runs on its own with proxy.yaml and must not import
// harness packages (ADR-015).
package proxy

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"strings"
	"sync"
	"time"
)

const (
	handshakeTimeout  = 10 * time.Second
	readHeaderTimeout = 30 * time.Second
	idleTimeout       = 2 * time.Minute
	shutdownTimeout   = 5 * time.Second
)

// Server is an HTTP proxy. CONNECT tunnels are always decrypted: the proxy
// never passes bytes it cannot read (ADR-017).
type Server struct {
	CA *CA
	// Transport sends requests upstream. It must not use a proxy itself, and
	// it must refuse internal destinations that are not allowed.
	Transport http.RoundTripper
	// Logf reports what the proxy refused or failed at.
	Logf func(format string, args ...any)

	mu      sync.Mutex
	closing bool
	tunnels map[net.Conn]struct{}
	active  sync.WaitGroup
}

// NewServer returns a server that signs with ca and sends upstream directly,
// refusing internal destinations other than those cfg allows.
func NewServer(ca *CA, cfg Config, logf func(string, ...any)) (*Server, error) {
	allow, err := parseAllowInternal(cfg.AllowInternal)
	if err != nil {
		return nil, err
	}
	return &Server{CA: ca, Transport: newUpstreamTransport(allow), Logf: logf}, nil
}

func newUpstreamTransport(allow internalAllowlist) *http.Transport {
	dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second, Control: dialControl(allow)}
	return &http.Transport{
		// Never the environment's proxy: cage may itself run with HTTPS_PROXY pointing at a proxy.
		Proxy:                 nil,
		DialContext:           dialer.DialContext,
		ForceAttemptHTTP2:     true,
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout:   handshakeTimeout,
		IdleConnTimeout:       90 * time.Second,
		ExpectContinueTimeout: time.Second,
		MaxIdleConnsPerHost:   16,
	}
}

func (s *Server) logf(format string, args ...any) {
	if s.Logf != nil {
		s.Logf(format, args...)
	}
}

// track registers a hijacked tunnel. It returns false once the server is shutting down.
func (s *Server) track(c net.Conn) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing {
		return false
	}
	if s.tunnels == nil {
		s.tunnels = map[net.Conn]struct{}{}
	}
	s.tunnels[c] = struct{}{}
	s.active.Add(1)
	return true
}

func (s *Server) untrack(c net.Conn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.tunnels, c)
	s.active.Done()
}

// closeTunnels closes the CONNECT tunnels, which http.Server does not track
// once hijacked, and refuses tunnels hijacked from now on.
func (s *Server) closeTunnels() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closing = true
	for c := range s.tunnels {
		c.Close()
	}
}

// ServeHTTP handles CONNECT and plain HTTP proxy requests.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodConnect {
		s.handleConnect(w, r)
		return
	}
	if r.URL.Scheme != "http" || r.URL.Host == "" {
		http.Error(w, "cage proxy: only proxy requests (CONNECT, or an absolute http:// URL) are accepted", http.StatusBadRequest)
		return
	}
	target, err := normalizeHostPort(r.URL.Host, "80")
	if err != nil {
		http.Error(w, "cage proxy: bad host", http.StatusBadRequest)
		return
	}
	s.reverseProxy("http", target).ServeHTTP(w, r)
}

func (s *Server) handleConnect(w http.ResponseWriter, r *http.Request) {
	target, err := normalizeHostPort(r.Host, "")
	if err != nil {
		http.Error(w, "cage proxy: CONNECT needs host:port", http.StatusBadRequest)
		return
	}
	host, _, _ := net.SplitHostPort(target)
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "cage proxy: cannot take over the connection", http.StatusInternalServerError)
		return
	}
	conn, brw, err := hj.Hijack()
	if err != nil {
		s.logf("connect %s: hijack: %v", target, err)
		return
	}
	defer conn.Close()
	if !s.track(conn) {
		return // shutting down
	}
	defer s.untrack(conn)

	// Until the TLS handshake is done, every read and write has a deadline:
	// a client that stops reading must not hold the tunnel open.
	if err := conn.SetDeadline(time.Now().Add(handshakeTimeout)); err != nil {
		return
	}
	if _, err := io.WriteString(conn, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		return
	}
	// Whatever the client sent after CONNECT may already be buffered.
	c := &bufferedConn{Conn: conn, r: brw.Reader}
	first, err := c.r.Peek(1)
	if err != nil || first[0] != 0x16 { // a TLS handshake record
		s.logf("connect %s: refused: the tunnel does not start with TLS", target)
		return
	}
	tlsConn := tls.Server(c, &tls.Config{
		MinVersion: tls.VersionTLS12,
		NextProtos: []string{"http/1.1"},
		GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
			// The host the policy sees (CONNECT) and the host the client talks to (SNI) must be the same.
			if hello.ServerName != "" && !strings.EqualFold(hello.ServerName, host) {
				return nil, fmt.Errorf("SNI %q does not match the CONNECT host %q", hello.ServerName, host)
			}
			return s.CA.Leaf(host)
		},
	})
	if err := tlsConn.Handshake(); err != nil {
		s.logf("connect %s: TLS handshake: %v", target, err)
		return
	}
	if err := conn.SetDeadline(time.Time{}); err != nil {
		return
	}

	srv := &http.Server{
		Handler:           s.tunnelHandler(target),
		ReadHeaderTimeout: readHeaderTimeout,
		IdleTimeout:       idleTimeout,
		ErrorLog:          log.New(io.Discard, "", 0),
	}
	_ = srv.Serve(newOneConnListener(tlsConn))
}

// tunnelHandler serves the decrypted requests of one CONNECT tunnel to target (host:port).
func (s *Server) tunnelHandler(target string) http.Handler {
	rp := s.reverseProxy("https", target)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Domain fronting: the Host header must name the host and port the tunnel was opened to.
		if r.Host != "" {
			if got, err := normalizeHostPort(r.Host, "443"); err != nil || got != target {
				s.logf("connect %s: refused: Host %q does not match", target, r.Host)
				http.Error(w, "cage proxy: the Host header does not match the CONNECT host", http.StatusMisdirectedRequest)
				return
			}
		}
		rp.ServeHTTP(w, r)
	})
}

// reverseProxy relays to target (a normalized host:port). The Host header
// sent upstream is always made from target.
func (s *Server) reverseProxy(scheme, target string) *httputil.ReverseProxy {
	outHost := hostHeader(scheme, target)
	return &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme = scheme
			pr.Out.URL.Host = target
			pr.Out.Host = outHost
			// No X-Forwarded-* headers: they would tell upstream about this machine.
		},
		Transport: s.Transport,
		// Pass streams on as they come. ReverseProxy already does so for server-sent events and for
		// responses without a Content-Length; this keeps it so for any response.
		FlushInterval: -1,
		ErrorLog:      log.New(io.Discard, "", 0),
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if errors.Is(err, context.Canceled) {
				return
			}
			var internal *internalTargetError
			if errors.As(err, &internal) {
				s.logf("%s %s://%s: refused: %v", r.Method, scheme, target, internal)
				http.Error(w, "cage proxy: the destination is an internal address", http.StatusForbidden)
				return
			}
			s.logf("%s %s://%s%s: %v", r.Method, scheme, target, r.URL.Path, err)
			http.Error(w, "cage proxy: upstream request failed", http.StatusBadGateway)
		},
	}
}

// normalizeHostPort lowercases the host and adds defaultPort when hostport has
// no port. With an empty defaultPort, a port is required.
func normalizeHostPort(hostport, defaultPort string) (string, error) {
	host, port, err := net.SplitHostPort(hostport)
	if err != nil {
		if defaultPort == "" {
			return "", err
		}
		host, port = strings.Trim(hostport, "[]"), defaultPort
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if host == "" || port == "" {
		return "", fmt.Errorf("%q needs a host and a port", hostport)
	}
	return net.JoinHostPort(host, port), nil
}

// hostHeader is the Host header for target, without the scheme's default port.
func hostHeader(scheme, target string) string {
	host, port, _ := net.SplitHostPort(target)
	if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		if strings.Contains(host, ":") {
			return "[" + host + "]"
		}
		return host
	}
	return target
}

type bufferedConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *bufferedConn) Read(p []byte) (int, error) { return c.r.Read(p) }

// oneConnListener hands one connection to http.Server and then waits until it is closed.
type oneConnListener struct {
	conn   net.Conn
	once   sync.Once
	accept chan net.Conn
	closed chan struct{}
}

func newOneConnListener(c net.Conn) *oneConnListener {
	l := &oneConnListener{accept: make(chan net.Conn, 1), closed: make(chan struct{})}
	l.conn = &notifyCloseConn{Conn: c, onClose: l.close}
	l.accept <- l.conn
	return l
}

func (l *oneConnListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.accept:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *oneConnListener) close()         { l.once.Do(func() { close(l.closed) }) }
func (l *oneConnListener) Close() error   { l.close(); return nil }
func (l *oneConnListener) Addr() net.Addr { return l.conn.LocalAddr() }

type notifyCloseConn struct {
	net.Conn
	onClose func()
}

func (c *notifyCloseConn) Close() error {
	err := c.Conn.Close()
	c.onClose()
	return err
}

// Run loads the CA, listens on cfg.Listen and serves until ctx is done.
func Run(ctx context.Context, cfg Config, logf func(string, ...any)) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	ca, err := LoadOrCreateCA(cfg.CADir)
	if err != nil {
		return err
	}
	s, err := NewServer(ca, cfg, logf)
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return err
	}
	s.logf("listening on %s", ln.Addr())
	s.logf("agents must trust the CA in %s", CertPath(cfg.CADir))
	return Serve(ctx, ln, s)
}

// Serve serves s on ln until ctx is done, then closes every tunnel and waits for them.
func Serve(ctx context.Context, ln net.Listener, s *Server) error {
	srv := &http.Server{
		Handler:           s,
		ReadHeaderTimeout: readHeaderTimeout,
		ErrorLog:          log.New(io.Discard, "", 0),
	}
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	var err error
	select {
	case err = <-errc:
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}
	s.closeTunnels()
	s.active.Wait()
	return err
}
