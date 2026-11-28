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
)

// Server is an HTTP proxy. CONNECT tunnels are always decrypted: the proxy
// never passes bytes it cannot read (ADR-017).
type Server struct {
	CA *CA
	// Transport sends requests upstream. It must not use a proxy itself.
	Transport http.RoundTripper
	// Logf reports what the proxy refused or failed at.
	Logf func(format string, args ...any)

	mu      sync.Mutex
	tunnels map[net.Conn]struct{}
}

func (s *Server) track(c net.Conn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.tunnels == nil {
		s.tunnels = map[net.Conn]struct{}{}
	}
	s.tunnels[c] = struct{}{}
}

func (s *Server) untrack(c net.Conn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.tunnels, c)
}

// closeTunnels closes the CONNECT tunnels, which http.Server does not track once hijacked.
func (s *Server) closeTunnels() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for c := range s.tunnels {
		c.Close()
	}
}

// NewServer returns a server that signs with ca and sends upstream directly.
func NewServer(ca *CA, logf func(string, ...any)) *Server {
	return &Server{CA: ca, Transport: newUpstreamTransport(), Logf: logf}
}

func newUpstreamTransport() *http.Transport {
	return &http.Transport{
		// Never the environment's proxy: cage may itself run with HTTPS_PROXY pointing at a proxy.
		Proxy:                 nil,
		DialContext:           (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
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
	s.reverseProxy("http", r.URL.Host).ServeHTTP(w, r)
}

func (s *Server) handleConnect(w http.ResponseWriter, r *http.Request) {
	target := r.Host
	host, port, err := net.SplitHostPort(target)
	if err != nil || host == "" || port == "" {
		http.Error(w, "cage proxy: CONNECT needs host:port", http.StatusBadRequest)
		return
	}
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
	s.track(conn)
	defer s.untrack(conn)
	defer conn.Close()
	if _, err := io.WriteString(conn, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		conn.Close()
		return
	}
	// Whatever the client sent after CONNECT may already be buffered.
	c := &bufferedConn{Conn: conn, r: brw.Reader}
	if err := conn.SetReadDeadline(time.Now().Add(handshakeTimeout)); err != nil {
		conn.Close()
		return
	}
	first, err := c.r.Peek(1)
	if err != nil || first[0] != 0x16 { // a TLS handshake record
		s.logf("connect %s: refused: the tunnel does not start with TLS", target)
		conn.Close()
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
		conn.Close()
		return
	}
	_ = conn.SetReadDeadline(time.Time{})

	srv := &http.Server{
		Handler:           s.tunnelHandler(target, host),
		ReadHeaderTimeout: readHeaderTimeout,
		IdleTimeout:       idleTimeout,
		ErrorLog:          log.New(io.Discard, "", 0),
	}
	_ = srv.Serve(newOneConnListener(tlsConn))
}

// tunnelHandler serves the decrypted requests of one CONNECT tunnel to target.
func (s *Server) tunnelHandler(target, host string) http.Handler {
	rp := s.reverseProxy("https", target)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Domain fronting: the Host header must name the host the tunnel was opened to.
		if h := hostOnly(r.Host); h != "" && !strings.EqualFold(h, host) {
			s.logf("connect %s: refused: Host %q does not match", target, r.Host)
			http.Error(w, "cage proxy: the Host header does not match the CONNECT host", http.StatusMisdirectedRequest)
			return
		}
		rp.ServeHTTP(w, r)
	})
}

func (s *Server) reverseProxy(scheme, target string) *httputil.ReverseProxy {
	return &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme = scheme
			pr.Out.URL.Host = target
			pr.Out.Host = pr.In.Host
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
			s.logf("%s %s://%s%s: %v", r.Method, scheme, target, r.URL.Path, err)
			http.Error(w, "cage proxy: upstream request failed", http.StatusBadGateway)
		},
	}
}

func hostOnly(hostport string) string {
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		return h
	}
	return strings.Trim(hostport, "[]")
}

func parseIP(host string) net.IP { return net.ParseIP(strings.Trim(host, "[]")) }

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

// Run listens on cfg.Listen and serves until ctx is done.
func Run(ctx context.Context, cfg Config, logf func(string, ...any)) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	ca, err := LoadOrCreateCA(cfg.CADir)
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return err
	}
	return Serve(ctx, ln, NewServer(ca, logf))
}

// Serve serves s on ln until ctx is done.
func Serve(ctx context.Context, ln net.Listener, s *Server) error {
	srv := &http.Server{
		Handler:           s,
		ReadHeaderTimeout: readHeaderTimeout,
		ErrorLog:          log.New(io.Discard, "", 0),
	}
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
		s.closeTunnels()
		return nil
	}
}
