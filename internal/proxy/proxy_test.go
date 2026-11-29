package proxy

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yagihash/cage/internal/testenv"
)

type fixture struct {
	server   *Server
	proxyURL *url.URL
	roleURLs map[string]*url.URL
	ca       *CA
	logs     *logBuffer
}

// logBuffer collects what the diagnostic logger writes.
type logBuffer struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *logBuffer) logger() *slog.Logger { return slog.New(slog.NewTextHandler(l, nil)) }

func (l *logBuffer) contains(s string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Contains(l.buf.String(), s)
}

// startProxy runs the proxy. The upstream test server listens on loopback, so
// its address is allowed as an internal destination, and its certificate is
// trusted on the upstream side.
func startProxy(t *testing.T, upstream *httptest.Server) *fixture {
	t.Helper()
	var cfg Config
	if upstream != nil {
		cfg.AllowInternal = []string{upstream.Listener.Addr().String()}
	}
	return startProxyWith(t, upstream, cfg)
}

func startProxyWith(t *testing.T, upstream *httptest.Server, cfg Config) *fixture {
	t.Helper()
	return startProxySetUp(t, upstream, cfg, nil)
}

// startProxySetUp is startProxyWith, with setup run on the server before it
// serves (changing it afterwards would race with its handlers).
func startProxySetUp(t *testing.T, upstream *httptest.Server, cfg Config, setup func(*Server)) *fixture {
	t.Helper()
	testenv.NeedsPorts(t)
	ca, err := LoadOrCreateCA(filepath.Join(t.TempDir(), "ca"))
	if err != nil {
		t.Fatal(err)
	}
	logs := &logBuffer{}
	s, err := NewServer(ca, cfg, logs.logger())
	if err != nil {
		t.Fatal(err)
	}
	if upstream != nil && upstream.TLS != nil {
		allow, err := parseAllowInternal(cfg.AllowInternal)
		if err != nil {
			t.Fatal(err)
		}
		tr := newUpstreamTransport(allow)
		pool := x509.NewCertPool()
		pool.AddCert(upstream.Certificate())
		tr.TLSClientConfig.RootCAs = pool
		s.Transport = tr
	}
	if cfg.Log != nil {
		if s.Log, err = OpenAccessLog(cfg.Log.Path); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Log.Close() })
	}
	// One listener without a role, and one for each role in cfg.Roles (on
	// a free port, whatever the config says).
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	lns := []Listener{{Listener: ln}}
	roleURLs := map[string]*url.URL{}
	for role := range cfg.Roles {
		rl, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		lns = append(lns, Listener{Listener: rl, Role: role})
		roleURLs[role] = &url.URL{Scheme: "http", Host: rl.Addr().String()}
	}
	if setup != nil {
		setup(s)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = Serve(ctx, s, lns...); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return &fixture{server: s, proxyURL: &url.URL{Scheme: "http", Host: ln.Addr().String()}, roleURLs: roleURLs, ca: ca, logs: logs}
}

// as returns a copy of f whose client and connect go through role's
// listener. An unknown role fails the test: a nil proxy URL would send the
// requests around the proxy.
func (f *fixture) as(t *testing.T, role string) *fixture {
	t.Helper()
	u, ok := f.roleURLs[role]
	if !ok {
		t.Fatalf("no listener for role %q", role)
	}
	g := *f
	g.proxyURL = u
	return &g
}

func (f *fixture) client() *http.Client {
	pool := x509.NewCertPool()
	pool.AddCert(f.ca.Cert)
	return &http.Client{
		Transport: &http.Transport{Proxy: http.ProxyURL(f.proxyURL), TLSClientConfig: &tls.Config{RootCAs: pool}},
		Timeout:   10 * time.Second,
	}
}

// connect opens a CONNECT tunnel to target through the proxy and returns the raw connection.
func (f *fixture) connect(t *testing.T, target string) net.Conn {
	t.Helper()
	c, err := net.Dial("tcp", f.proxyURL.Host)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	fmt.Fprintf(c, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", target, target)
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("CONNECT: %v %v", resp, err)
	}
	return c
}

func TestHTTPSThroughTunnel(t *testing.T) {
	testenv.NeedsPorts(t)
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Forwarded-For") != "" {
			t.Errorf("upstream got X-Forwarded-For %q", r.Header.Get("X-Forwarded-For"))
		}
		if r.Header.Get("Proxy-Authorization") != "" {
			t.Error("upstream got Proxy-Authorization")
		}
		fmt.Fprintf(w, "hello %s %s", r.Method, r.URL.Path)
	}))
	defer upstream.Close()
	f := startProxy(t, upstream)

	resp, err := f.client().Get(upstream.URL + "/zen")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "hello GET /zen" {
		t.Errorf("body = %q", body)
	}
	if resp.TLS == nil || resp.TLS.PeerCertificates[0].Issuer.CommonName != "cage local CA" {
		t.Error("the response was not served with a certificate from the local CA")
	}
}

func TestStreamsAsTheyCome(t *testing.T) {
	testenv.NeedsPorts(t)
	// httputil.ReverseProxy flushes text/event-stream on its own; other streams need FlushInterval.
	for _, contentType := range []string{"text/event-stream", "application/x-ndjson"} {
		t.Run(contentType, func(t *testing.T) {
			release := make(chan struct{})
			upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", contentType)
				fmt.Fprint(w, "first\n")
				w.(http.Flusher).Flush()
				<-release
				fmt.Fprint(w, "second\n")
			}))
			defer upstream.Close()
			defer close(release)
			f := startProxy(t, upstream)

			resp, err := f.client().Get(upstream.URL + "/stream")
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			got := make(chan string, 1)
			go func() {
				line, _ := bufio.NewReader(resp.Body).ReadString('\n')
				got <- line
			}()
			select {
			case line := <-got:
				if line != "first\n" {
					t.Errorf("first line = %q", line)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("the first line did not arrive before the stream ended: the proxy buffers")
			}
		})
	}
}

func TestRefusesSNIMismatch(t *testing.T) {
	testenv.NeedsPorts(t)
	upstream := httptest.NewTLSServer(http.NotFoundHandler())
	defer upstream.Close()
	f := startProxy(t, upstream)
	target := upstream.Listener.Addr().String()

	pool := x509.NewCertPool()
	pool.AddCert(f.ca.Cert)
	tc := tls.Client(f.connect(t, target), &tls.Config{ServerName: "other.example", RootCAs: pool})
	if err := tc.Handshake(); err == nil {
		t.Fatal("handshake with a different SNI succeeded")
	}
	waitFor(t, func() bool { return f.logs.contains("does not match the CONNECT host") })
}

func TestRefusesNonTLSTunnel(t *testing.T) {
	f := startProxy(t, nil)
	c := f.connect(t, "example.com:22")
	fmt.Fprint(c, "SSH-2.0-OpenSSH_9.9\r\n")
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if n, err := c.Read(make([]byte, 1)); err == nil {
		t.Fatalf("the proxy answered %d bytes to a non-TLS tunnel", n)
	}
	waitFor(t, func() bool { return f.logs.contains("does not start with TLS") })
}

func TestRefusesHostMismatchInTunnel(t *testing.T) {
	testenv.NeedsPorts(t)
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("the request reached upstream")
	}))
	defer upstream.Close()
	f := startProxy(t, upstream)
	host, _, _ := net.SplitHostPort(upstream.Listener.Addr().String())

	pool := x509.NewCertPool()
	pool.AddCert(f.ca.Cert)
	tc := tls.Client(f.connect(t, upstream.Listener.Addr().String()), &tls.Config{ServerName: host, RootCAs: pool})
	fmt.Fprint(tc, "GET / HTTP/1.1\r\nHost: other.example\r\nConnection: close\r\n\r\n")
	resp, err := http.ReadResponse(bufio.NewReader(tc), nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusMisdirectedRequest {
		t.Errorf("status = %d, want 421", resp.StatusCode)
	}
}

func TestPlainHTTP(t *testing.T) {
	testenv.NeedsPorts(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "plain")
	}))
	defer upstream.Close()
	f := startProxy(t, upstream)
	resp, err := f.client().Get(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if b, _ := io.ReadAll(resp.Body); string(b) != "plain" {
		t.Errorf("body = %q", b)
	}
}

func TestRefusesNonProxyRequest(t *testing.T) {
	f := startProxy(t, nil)
	resp, err := http.Get(f.proxyURL.String() + "/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", resp.StatusCode)
	}
}

func TestShutdownClosesTunnels(t *testing.T) {
	testenv.NeedsPorts(t)
	ca, err := LoadOrCreateCA(filepath.Join(t.TempDir(), "ca"))
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s, err := NewServer(ca, Config{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = Serve(ctx, s, Listener{Listener: ln}); close(done) }()
	f := &fixture{proxyURL: &url.URL{Scheme: "http", Host: ln.Addr().String()}, ca: ca, logs: &logBuffer{}}
	c := f.connect(t, "example.com:443")
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Serve did not return")
	}
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := c.Read(make([]byte, 1)); err == nil || os.IsTimeout(err) {
		t.Errorf("the tunnel stayed open after shutdown: %v", err)
	}
}

func TestTrackRefusesAfterShutdown(t *testing.T) {
	s := &Server{}
	a, b := net.Pipe()
	defer b.Close()
	s.closeTunnels()
	if s.track(a) {
		t.Error("a tunnel was tracked after shutdown began; it would outlive Serve")
	}
}

func TestRefusesInternalDestination(t *testing.T) {
	testenv.NeedsPorts(t)
	for name, upstream := range map[string]*httptest.Server{
		"https": httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("reached upstream") })),
		"http":  httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("reached upstream") })),
	} {
		t.Run(name, func(t *testing.T) {
			defer upstream.Close()
			f := startProxyWith(t, upstream, Config{}) // loopback, not in allow_internal
			resp, err := f.client().Get(upstream.URL)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusForbidden {
				t.Errorf("status = %d, want 403", resp.StatusCode)
			}
			waitFor(t, func() bool { return f.logs.contains("internal address") })
		})
	}
}

func TestRefusesNameResolvingToInternal(t *testing.T) {
	testenv.NeedsPorts(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("reached upstream") }))
	defer upstream.Close()
	_, port, _ := net.SplitHostPort(upstream.Listener.Addr().String())
	f := startProxyWith(t, upstream, Config{})
	resp, err := f.client().Get("http://localhost:" + port + "/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("status = %d, want 403: a name resolving to loopback must be refused like the address", resp.StatusCode)
	}
}

func TestRefusesHostPortMismatchInTunnel(t *testing.T) {
	testenv.NeedsPorts(t)
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("the request reached upstream")
	}))
	defer upstream.Close()
	f := startProxy(t, upstream)
	host, _, _ := net.SplitHostPort(upstream.Listener.Addr().String())
	pool := x509.NewCertPool()
	pool.AddCert(f.ca.Cert)
	tc := tls.Client(f.connect(t, upstream.Listener.Addr().String()), &tls.Config{ServerName: host, RootCAs: pool})
	fmt.Fprintf(tc, "GET / HTTP/1.1\r\nHost: %s:1\r\nConnection: close\r\n\r\n", host)
	resp, err := http.ReadResponse(bufio.NewReader(tc), nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusMisdirectedRequest {
		t.Errorf("status = %d, want 421 for a Host header with another port", resp.StatusCode)
	}
}

func TestUpstreamHostHeaderComesFromTarget(t *testing.T) {
	testenv.NeedsPorts(t)
	var got string
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { got = r.Host }))
	defer upstream.Close()
	f := startProxy(t, upstream)
	resp, err := f.client().Get(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if want := upstream.Listener.Addr().String(); got != want {
		t.Errorf("upstream Host = %q, want %q", got, want)
	}
}

func TestNormalizeHostPort(t *testing.T) {
	for in, want := range map[[2]string]string{
		{"API.GitHub.com:443", ""}:  "api.github.com:443",
		{"api.github.com.:443", ""}: "api.github.com.:443", // another host to every check
		{"api.github.com", "443"}:   "api.github.com:443",
		{"[::1]:8443", ""}:          "[::1]:8443",
		{"example.com:8443", "443"}: "example.com:8443",
	} {
		got, err := normalizeHostPort(in[0], in[1])
		if err != nil || got != want {
			t.Errorf("normalizeHostPort(%q, %q) = %q, %v; want %q", in[0], in[1], got, err, want)
		}
	}
	if _, err := normalizeHostPort("api.github.com", ""); err == nil {
		t.Error("a CONNECT target without a port was accepted")
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
