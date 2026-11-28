package proxy

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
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
)

type fixture struct {
	proxyURL *url.URL
	ca       *CA
	logs     *logBuffer
}

type logBuffer struct {
	mu    sync.Mutex
	lines []string
}

func (l *logBuffer) logf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

func (l *logBuffer) contains(s string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, line := range l.lines {
		if strings.Contains(line, s) {
			return true
		}
	}
	return false
}

// startProxy runs the proxy, trusting upstream's certificate for the upstream side.
func startProxy(t *testing.T, upstream *httptest.Server) *fixture {
	t.Helper()
	ca, err := LoadOrCreateCA(filepath.Join(t.TempDir(), "ca"))
	if err != nil {
		t.Fatal(err)
	}
	logs := &logBuffer{}
	s := NewServer(ca, logs.logf)
	if upstream != nil && upstream.TLS != nil {
		tr := newUpstreamTransport()
		pool := x509.NewCertPool()
		pool.AddCert(upstream.Certificate())
		tr.TLSClientConfig.RootCAs = pool
		s.Transport = tr
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = Serve(ctx, ln, s); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return &fixture{proxyURL: &url.URL{Scheme: "http", Host: ln.Addr().String()}, ca: ca, logs: logs}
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
	ca, err := LoadOrCreateCA(filepath.Join(t.TempDir(), "ca"))
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = Serve(ctx, ln, NewServer(ca, nil)); close(done) }()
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
