// Package proxy is the MITM proxy that agents' traffic goes through.
// It is a part: it runs on its own with proxy.yaml and must not import
// harness packages.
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
// never passes bytes it cannot read.
type Server struct {
	CA *CA
	// Transport sends requests upstream. It must not use a proxy itself, and
	// it must refuse internal destinations that are not allowed.
	Transport http.RoundTripper
	// Logger reports what the proxy refused or failed at. It may be nil.
	Logger *slog.Logger
	// Log records every request in the access log. It may be nil.
	Log *AccessLog
	// GitHub puts tokens into the requests of agents with a role. Without
	// it, requests are relayed as they are.
	GitHub *GitHub
	// Local answers, by role, the plain http requests to LocalHost that
	// come in on that role's listener: cage's own answers, which are
	// never relayed. A role without one has LocalHost relayed as any
	// other host (and the name resolves nowhere).
	Local map[string]http.Handler

	limits limits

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
	if s.refuseUpgrade(w, r, "http", target) {
		return
	}
	if h := s.Local[RoleFrom(r.Context())]; h != nil && target == localTarget {
		s.serveLocal(w, r, h)
		return
	}
	// Plain http never gets a token; from an agent with a role, it does not
	// carry the agent's own credentials to GitHub either.
	if host, _, err := net.SplitHostPort(target); err == nil && s.GitHub != nil && RoleFrom(r.Context()) != "" && isGitHubHost(strings.TrimSuffix(host, ".")) {
		r.Header.Del("Authorization")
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
		s.log().Error("cannot take over the CONNECT connection", "target", target, "error", err)
		return
	}
	defer conn.Close()
	if !s.track(conn) {
		return // shutting down
	}
	defer s.untrack(conn)
	tunnel := newID()
	role := RoleFrom(r.Context())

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
		s.logTunnel(tunnel, role, target, OutcomeRefused, "the tunnel does not start with TLS")
		return
	}
	var sniMismatch error
	tlsConn := tls.Server(c, &tls.Config{
		MinVersion: tls.VersionTLS12,
		NextProtos: []string{"http/1.1"},
		GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
			// The host the policy sees (CONNECT) and the host the client talks to (SNI) must be the same.
			if hello.ServerName != "" && !sameHost(hello.ServerName, host) {
				sniMismatch = fmt.Errorf("SNI %q does not match the CONNECT host %q", hello.ServerName, host)
				return nil, sniMismatch
			}
			return s.CA.Leaf(host)
		},
	})
	if err := tlsConn.Handshake(); err != nil {
		s.log().Warn("TLS handshake failed", "target", target, "error", err)
		if sniMismatch != nil {
			s.logTunnel(tunnel, role, target, OutcomeRefused, sniMismatch.Error())
		} else {
			s.logTunnel(tunnel, role, target, OutcomeError, "TLS handshake: "+err.Error())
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
		// The requests in the tunnel keep the tunnel's role: the role comes
		// from the listener the CONNECT came in on, not from the request.
		BaseContext: func(net.Listener) context.Context {
			return withRole(withTunnel(context.Background(), tunnel), role)
		},
	}
	_ = srv.Serve(newOneConnListener(tlsConn))
}

// tunnelHandler serves the decrypted requests of one CONNECT tunnel to target (host:port).
func (s *Server) tunnelHandler(target string) http.Handler {
	rp := s.reverseProxy("https", target)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Domain fronting: the Host header must name the host and port the tunnel was opened to.
		if r.Host != "" {
			if got, err := normalizeHostPort(r.Host, "443"); err != nil || !sameHostPort(got, target) {
				s.log().Warn("refused a request", "target", target, "reason", "the Host header does not match", "host_header", r.Host)
				s.logRefused(r, "https", target, http.StatusMisdirectedRequest, fmt.Sprintf("Host %q does not match the CONNECT host", r.Host))
				http.Error(w, "cage proxy: the Host header does not match the CONNECT host", http.StatusMisdirectedRequest)
				return
			}
		}
		// Inside a tunnel the request names a path of the tunnel's host and
		// nothing else. A target with a scheme ("x:http://other/...", which
		// Go reads as an opaque URL with no host, so the Host check above
		// says nothing of it) would go upstream as an absolute URL, with
		// the tunnel's token beside another host's name.
		if r.URL.Scheme != "" || r.URL.Opaque != "" || r.URL.Host != "" || !strings.HasPrefix(r.URL.Path, "/") {
			s.log().Warn("refused a request", "target", target, "reason", "the request names more than a path")
			s.logRefused(r, "https", target, http.StatusBadRequest, "the request target is not a path")
			http.Error(w, "cage proxy: inside a tunnel the request target must be a path", http.StatusBadRequest)
			return
		}
		if s.refuseUpgrade(w, r, "https", target) {
			return
		}
		if reason := s.GitHub.refusal(r, target, RoleFrom(r.Context())); reason != "" {
			s.log().Warn("refused a request", "role", RoleFrom(r.Context()), "target", target, "reason", reason)
			s.logRefused(r, "https", target, http.StatusForbidden, reason)
			http.Error(w, "cage proxy: this request is not relayed to GitHub: "+reason, http.StatusForbidden)
			return
		}
		r = r.WithContext(withSentToken(r.Context()))
		if err := s.GitHub.addCredentials(r, target, RoleFrom(r.Context())); err != nil {
			if errors.Is(err, context.Canceled) {
				answerCancelled(w)
				return
			}
			s.log().Error("cannot get a token; the request is not relayed", "role", RoleFrom(r.Context()), "target", target, "error", err)
			s.logRefused(r, "https", target, http.StatusBadGateway, "cage could not get a token")
			http.Error(w, "cage proxy: cannot get a GitHub token for this request; see cage's log", http.StatusBadGateway)
			return
		}
		rp.ServeHTTP(w, r)
	})
}

// refuseUpgrade refuses a protocol upgrade (WebSocket and the like): after
// 101 the proxy could only pass bytes it cannot read.
// An offer of h2c alone, which a server may ignore (RFC 9110 7.8), is
// dropped instead, and the request goes on as HTTP/1.1. It reports whether
// it refused.
func (s *Server) refuseUpgrade(w http.ResponseWriter, r *http.Request, scheme, target string) bool {
	if r.Header.Get("Upgrade") == "" && !headerHasToken(r.Header, "Connection", "upgrade") {
		return false
	}
	if onlyH2C(r.Header) {
		dropUpgrade(r.Header)
		return false
	}
	// A fixed reason: the access log records no header.
	const reason = "a protocol upgrade"
	s.log().Warn("refused a request", "role", RoleFrom(r.Context()), "target", target, "reason", reason)
	s.logRefused(r, scheme, target, http.StatusForbidden, reason)
	http.Error(w, "cage proxy: protocol upgrades (WebSocket and the like) are not relayed", http.StatusForbidden)
	return true
}

// onlyH2C reports whether the request offers h2c and nothing else.
func onlyH2C(h http.Header) bool {
	n := 0
	for _, v := range h.Values("Upgrade") {
		for _, t := range strings.Split(v, ",") {
			if !strings.EqualFold(strings.TrimSpace(t), "h2c") {
				return false
			}
			n++
		}
	}
	return n > 0
}

// dropUpgrade removes an upgrade offer: Upgrade, HTTP2-Settings, and their
// names in Connection (the other names there stay, so that they are still
// taken as hop-by-hop).
func dropUpgrade(h http.Header) {
	h.Del("Upgrade")
	h.Del("HTTP2-Settings")
	var keep []string
	for _, v := range h.Values("Connection") {
		for _, t := range strings.Split(v, ",") {
			t = strings.TrimSpace(t)
			if t != "" && !strings.EqualFold(t, "upgrade") && !strings.EqualFold(t, "http2-settings") {
				keep = append(keep, t)
			}
		}
	}
	h.Del("Connection")
	if len(keep) > 0 {
		h.Set("Connection", strings.Join(keep, ", "))
	}
}

// headerHasToken reports whether a comma-separated header holds token.
func headerHasToken(h http.Header, name, token string) bool {
	for _, v := range h.Values(name) {
		for _, t := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(t), token) {
				return true
			}
		}
	}
	return false
}

// reverseProxy relays to target (a normalized host:port). The Host header
// sent upstream is always made from target.
func (s *Server) reverseProxy(scheme, target string) *httputil.ReverseProxy {
	outHost := hostHeader(scheme, target)
	return &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme = scheme
			pr.Out.URL.Host = target
			// ReverseProxy drops the parameters it cannot parse (one with
			// a ";" or a bad "%") before Rewrite: the query goes on as it
			// came, a signed URL's included.
			pr.Out.URL.RawQuery = pr.In.URL.RawQuery
			pr.Out.Host = outHost
			// No X-Forwarded-* headers: they would tell upstream about this machine.
		},
		Transport: s.upstream(),
		ModifyResponse: func(resp *http.Response) error {
			s.noteRateLimit(resp)
			s.GitHub.noteRefusedToken(resp)
			return nil
		},
		// Pass streams on as they come. ReverseProxy already does so for server-sent events and for
		// responses without a Content-Length; this keeps it so for any response.
		FlushInterval: -1,
		ErrorLog:      log.New(io.Discard, "", 0),
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if errors.Is(err, context.Canceled) {
				answerCancelled(w)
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

// answerCancelled answers a request that was given up before upstream
// answered. A handler that returns without writing answers 200 with no
// body, and the client is not always gone: one that closed only its side
// for writing still reads, and would take that for upstream's answer.
func answerCancelled(w http.ResponseWriter) {
	http.Error(w, "cage proxy: the request was cancelled before upstream answered", http.StatusBadGateway)
}

// normalizeHostPort lowercases the host (and nothing else) and adds defaultPort when hostport has
// no port. With an empty defaultPort, a port is required.
func normalizeHostPort(hostport, defaultPort string) (string, error) {
	host, port, err := net.SplitHostPort(hostport)
	if err != nil {
		if defaultPort == "" {
			return "", err
		}
		host, port = strings.Trim(hostport, "[]"), defaultPort
	}
	// A trailing dot is kept: "api.github.com." is not "api.github.com"
	// to any check here. A name written another way is treated as another
	// host, so a check that matches names fails closed.
	host = strings.ToLower(host)
	if host == "" || port == "" {
		return "", fmt.Errorf("%q needs a host and a port", hostport)
	}
	return net.JoinHostPort(host, port), nil
}

// sameHost reports whether a and b name the same host, ignoring case and a
// trailing dot (clients drop it from SNI). It only guards against a request
// naming another host than its tunnel; the tunnel's target, dot and all,
// still decides where the request goes and whether it gets a token.
func sameHost(a, b string) bool {
	return strings.EqualFold(strings.TrimSuffix(a, "."), strings.TrimSuffix(b, "."))
}

// sameHostPort is sameHost for host:port, with the ports equal as written.
func sameHostPort(a, b string) bool {
	ah, ap, err1 := net.SplitHostPort(a)
	bh, bp, err2 := net.SplitHostPort(b)
	return err1 == nil && err2 == nil && ap == bp && sameHost(ah, bh)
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

// Listener is a listener and the role of the agents that connect to it
// ("" for none: listen in proxy.yaml).
type Listener struct {
	net.Listener
	Role string
}

// Run loads the CA, listens on cfg.Listen and on each role's address, and
// serves until ctx is done. gh puts tokens into requests; it may be nil.
// local answers LocalHost for the roles it has (Server.Local); it may be
// nil.
func Run(ctx context.Context, cfg Config, logger *slog.Logger, gh *GitHub, local map[string]http.Handler) error {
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
	s.GitHub = gh
	s.Local = local
	if cfg.Log != nil {
		if s.Log, err = OpenAccessLog(cfg.Log.Path); err != nil {
			return err
		}
		defer s.Log.Close()
		s.Log.OnError = func(err error) {
			s.log().Error("cannot write the access log; entries are being lost", "path", cfg.Log.Path, "error", err)
		}
		s.Log.OnRecover = func() { s.log().Info("writing the access log again", "path", cfg.Log.Path) }
		s.Log.OnRotateError = func(err error) {
			s.log().Warn("cannot rotate the access log; trying again later", "path", cfg.Log.Path, "error", err)
		}
	}
	var lns []Listener
	defer func() {
		for _, l := range lns {
			l.Close()
		}
	}()
	for _, a := range cfg.addresses() {
		ln, err := net.Listen("tcp", a.addr)
		if err != nil {
			return err
		}
		lns = append(lns, Listener{Listener: ln, Role: a.role})
		attrs := []any{"listen", ln.Addr().String()}
		if a.role != "" {
			attrs = append(attrs, "role", a.role)
		}
		s.log().Info("listening", attrs...)
	}
	attrs := []any{"ca", CertPath(cfg.CADir)}
	if cfg.Log != nil {
		attrs = append(attrs, "access_log", cfg.Log.Path)
	}
	s.log().Info("agents must trust the CA", attrs...)
	return Serve(ctx, s, lns...)
}

// Serve serves s on every listener until ctx is done or one of them fails,
// then closes every tunnel and waits for them. A request carries the role of
// the listener it came in on (RoleFrom).
func Serve(ctx context.Context, s *Server, lns ...Listener) error {
	if len(lns) == 0 {
		return errors.New("proxy: nothing to listen on")
	}
	errc := make(chan error, len(lns))
	var srvs []*http.Server
	for _, l := range lns {
		role := l.Role
		srv := &http.Server{
			Handler:           s,
			ReadHeaderTimeout: readHeaderTimeout,
			// As in a tunnel: an agent's idle connection does not stay
			// for ever.
			IdleTimeout: idleTimeout,
			ErrorLog:    log.New(io.Discard, "", 0),
			BaseContext: func(net.Listener) context.Context { return withRole(context.Background(), role) },
		}
		srvs = append(srvs, srv)
		go func() { errc <- srv.Serve(l.Listener) }()
	}
	var err error
	select {
	case err = <-errc:
	case <-ctx.Done():
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	for _, srv := range srvs {
		_ = srv.Shutdown(shutdownCtx)
	}
	s.closeTunnels()
	s.active.Wait()
	if errors.Is(err, http.ErrServerClosed) {
		err = nil
	}
	return err
}
