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
	"log/slog"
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
	// Logger reports what the proxy refused or failed at. It may be nil.
	Logger *slog.Logger
	// Log records every request in the access log. It may be nil.
	Log *AccessLog
	// Policy decides which requests are relayed. It may be nil: then every request is.
	Policy *Policy

	mu      sync.Mutex
	closing bool
	tunnels map[net.Conn]struct{}
	active  sync.WaitGroup
}

// NewServer returns a server that signs with ca and sends upstream directly,
// refusing internal destinations other than those cfg allows.
func NewServer(ca *CA, cfg Config, logger *slog.Logger) (*Server, error) {
	allow, err := parseAllowInternal(cfg.AllowInternal)
	if err != nil {
		return nil, err
	}
	return &Server{CA: ca, Transport: newUpstreamTransport(allow), Logger: logger}, nil
}

func newUpstreamTransport(allow internalAllowlist) *http.Transport {
	dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second, Control: dialControl(allow)}
	return &http.Transport{
		// Never the environment's proxy: cage may itself run with HTTPS_PROXY pointing at a proxy.
		Proxy:             nil,
		DialContext:       dialer.DialContext,
		ForceAttemptHTTP2: true,
		// Relay what the client asked for: without this, Transport adds an
		// Accept-Encoding the client never sent and decompresses behind its back.
		DisableCompression:    true,
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout:   handshakeTimeout,
		IdleConnTimeout:       90 * time.Second,
		ExpectContinueTimeout: time.Second,
		MaxIdleConnsPerHost:   16,
	}
}

// checkPolicy decides whether r, to target, may be relayed. It answers a
// refused request itself and returns false. In observe mode it lets the
// request through and marks it for the access log, which records that
// enforce mode would have refused it.
func (s *Server) checkPolicy(w http.ResponseWriter, r *http.Request, scheme, target string) (*http.Request, bool) {
	if s.Policy == nil {
		return r, true
	}
	in, err := newPolicyInput(r, scheme, target)
	if err != nil {
		// Refused in observe mode too: the policy cannot decide on such a path.
		s.log().Warn("refused a request", "method", r.Method, "scheme", scheme, "target", target, "reason", err.Error())
		s.logRefused(r, scheme, target, http.StatusBadRequest, err.Error())
		http.Error(w, "cage proxy: "+err.Error(), http.StatusBadRequest)
		return r, false
	}
	d := s.Policy.Decide(r.Context(), in)
	if d.Allowed {
		return r, true
	}
	// The reason may hold the path, which may hold a credential: redact it like the access log does.
	reason := s.redactor().String(d.Reason)
	if !s.Policy.Enforce() {
		s.log().Info("would refuse a request", "method", r.Method, "scheme", scheme, "target", target, "reason", reason)
		return r.WithContext(withWouldRefuse(r.Context(), d.Reason)), true
	}
	s.log().Warn("refused a request", "method", r.Method, "scheme", scheme, "target", target, "reason", reason)
	s.logRefused(r, scheme, target, http.StatusForbidden, d.Reason)
	http.Error(w, "cage proxy: refused by the policy", http.StatusForbidden)
	return r, false
}

// redactor redacts what the proxy writes to its logs.
func (s *Server) redactor() *Redactor {
	if s.Log != nil && s.Log.Redactor != nil {
		return s.Log.Redactor
	}
	return &Redactor{}
}

// upstream is the transport requests are relayed through, logging them when there is an access log.
func (s *Server) upstream() http.RoundTripper {
	if s.Log == nil {
		return s.Transport
	}
	return &loggingTransport{next: s.Transport, log: s.Log}
}

func (s *Server) log() *slog.Logger {
	if s.Logger == nil {
		return slog.New(slog.DiscardHandler)
	}
	return s.Logger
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
		s.logRefused(r, r.URL.Scheme, r.Host, http.StatusBadRequest, "not a proxy request")
		http.Error(w, "cage proxy: only proxy requests (CONNECT, or an absolute http:// URL) are accepted", http.StatusBadRequest)
		return
	}
	target, err := normalizeHostPort(r.URL.Host, "80")
	if err != nil {
		s.logRefused(r, "http", r.URL.Host, http.StatusBadRequest, "bad host")
		http.Error(w, "cage proxy: bad host", http.StatusBadRequest)
		return
	}
	if r, ok := s.checkPolicy(w, r, "http", target); ok {
		s.reverseProxy("http", target).ServeHTTP(w, r)
	}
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
		s.log().Error("cannot take over the CONNECT connection", "target", target, "error", err)
		return
	}
	defer conn.Close()
	if !s.track(conn) {
		return // shutting down
	}
	defer s.untrack(conn)
	tunnel := newID()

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
		s.log().Warn("refused a tunnel", "target", target, "reason", "the tunnel does not start with TLS")
		s.logTunnel(tunnel, target, OutcomeRefused, "the tunnel does not start with TLS")
		return
	}
	var sniMismatch error
	tlsConn := tls.Server(c, &tls.Config{
		MinVersion: tls.VersionTLS12,
		NextProtos: []string{"http/1.1"},
		GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
			// The host the policy sees (CONNECT) and the host the client talks to (SNI) must be the same.
			if hello.ServerName != "" && !strings.EqualFold(hello.ServerName, host) {
				sniMismatch = fmt.Errorf("SNI %q does not match the CONNECT host %q", hello.ServerName, host)
				return nil, sniMismatch
			}
			return s.CA.Leaf(host)
		},
	})
	if err := tlsConn.Handshake(); err != nil {
		s.log().Warn("TLS handshake failed", "target", target, "error", err)
		if sniMismatch != nil {
			s.logTunnel(tunnel, target, OutcomeRefused, sniMismatch.Error())
		} else {
			s.logTunnel(tunnel, target, OutcomeError, "TLS handshake: "+err.Error())
		}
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
		BaseContext:       func(net.Listener) context.Context { return withTunnel(context.Background(), tunnel) },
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
				s.log().Warn("refused a request", "target", target, "reason", "the Host header does not match", "host_header", r.Host)
				s.logRefused(r, "https", target, http.StatusMisdirectedRequest, fmt.Sprintf("Host %q does not match the CONNECT host", r.Host))
				http.Error(w, "cage proxy: the Host header does not match the CONNECT host", http.StatusMisdirectedRequest)
				return
			}
		}
		if r, ok := s.checkPolicy(w, r, "https", target); ok {
			rp.ServeHTTP(w, r)
		}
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
		Transport: s.upstream(),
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
				s.log().Warn("refused a request", "method", r.Method, "scheme", scheme, "target", target, "reason", internal.Error())
				http.Error(w, "cage proxy: the destination is an internal address", http.StatusForbidden)
				return
			}
			s.log().Warn("upstream request failed", "method", r.Method, "scheme", scheme, "target", target, "path", r.URL.Path, "error", err)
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
func Run(ctx context.Context, cfg Config, logger *slog.Logger) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	ca, err := LoadOrCreateCA(cfg.CADir)
	if err != nil {
		return err
	}
	s, err := NewServer(ca, cfg, logger)
	if err != nil {
		return err
	}
	if cfg.Policy != nil {
		if s.Policy, err = LoadPolicy(ctx, *cfg.Policy); err != nil {
			return err
		}
	} else {
		s.log().Warn("no policy is configured: every destination is relayed, internal addresses aside")
	}
	if cfg.Log != nil {
		if s.Log, err = OpenAccessLog(cfg.Log.Path); err != nil {
			return err
		}
		defer s.Log.Close()
		s.Log.OnError = func(err error) {
			s.log().Error("cannot write the access log; entries are being lost", "path", cfg.Log.Path, "error", err)
		}
		s.Log.OnRecover = func() { s.log().Info("writing the access log again", "path", cfg.Log.Path) }
	}
	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return err
	}
	attrs := []any{"listen", ln.Addr().String(), "ca", CertPath(cfg.CADir)}
	if cfg.Log != nil {
		attrs = append(attrs, "access_log", cfg.Log.Path)
	}
	s.log().Info("listening; agents must trust the CA", attrs...)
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
