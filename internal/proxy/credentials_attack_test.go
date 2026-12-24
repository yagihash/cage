package proxy

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/yagihash/cage/internal/testenv"
)

// raw opens a tunnel to target through f, speaks TLS with sni, sends req
// as it is, and returns the status, or 0 when the TLS handshake fails.
func raw(t *testing.T, f *fixture, target, sni, req string) int {
	t.Helper()
	c := f.connect(t, target)
	pool := x509.NewCertPool()
	pool.AddCert(f.ca.Cert)
	tc := tls.Client(c, &tls.Config{RootCAs: pool, ServerName: sni})
	if err := tc.Handshake(); err != nil {
		return 0
	}
	if _, err := io.WriteString(tc, req); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(tc), nil)
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	return resp.StatusCode
}

func get(path, host string, extra ...string) string {
	return fmt.Sprintf("GET %s HTTP/1.1\r\nHost: %s\r\nAuthorization: token dummy\r\n%sConnection: close\r\n\r\n", path, host, strings.Join(extra, ""))
}

// What reaches upstream decides nothing alone: the token goes only where the
// tunnel goes, and the tunnel's host is the CONNECT host. Each case tries to
// make a request to another host look like one to api.github.com, or a
// request to one repository look like one to another.
func TestTokensCannotBeTrickedOut(t *testing.T) {
	const repoPath = "/repos/yagihash/cage/pulls"
	for _, c := range []struct {
		name, target, sni, req string
		status                 int
		// key is where the request must have landed (host+path), with what
		// Authorization; an empty key means it must reach nothing.
		key, auth string
	}{
		{name: "Host names GitHub in a tunnel elsewhere",
			target: "example.com:443", sni: "example.com", req: get(repoPath, "api.github.com"), status: 421},
		{name: "absolute URL to GitHub in a tunnel elsewhere",
			target: "example.com:443", sni: "example.com", req: get("https://api.github.com"+repoPath, "api.github.com"), status: 421},
		{name: "absolute URL to GitHub, Host elsewhere",
			target: "example.com:443", sni: "example.com", req: get("https://api.github.com"+repoPath, "example.com"), status: 421},
		{name: "Host twice",
			target: "example.com:443", sni: "example.com", req: get(repoPath, "example.com", "Host: api.github.com\r\n"), status: 400},
		{name: "GitHub's host in the path",
			target: "example.com:443", sni: "example.com", req: get("/api.github.com"+repoPath, "example.com"), status: 200,
			key: "example.com/api.github.com" + repoPath, auth: "token dummy"},
		{name: "a host that starts with GitHub's",
			target: "api.github.com.example.com:443", sni: "api.github.com.example.com", req: get(repoPath, "api.github.com.example.com"), status: 200,
			key: "api.github.com.example.com" + repoPath, auth: "token dummy"},
		{name: "SNI names GitHub in a tunnel elsewhere",
			target: "example.com:443", sni: "api.github.com", req: get(repoPath, "example.com"), status: 0},
		{name: "SNI elsewhere in a tunnel to GitHub",
			target: "api.github.com:443", sni: "example.com", req: get(repoPath, "api.github.com"), status: 0},
		{name: "upper case is the same host",
			target: "API.GitHub.com:443", sni: "api.github.com", req: get(repoPath, "api.github.com"), status: 200,
			key: "api.github.com" + repoPath, auth: "Bearer tok-dev-yagihash/cage"},
		{name: "a trailing dot: a tunnel, but no token and no Authorization",
			target: "api.github.com.:443", sni: "api.github.com", req: get(repoPath, "api.github.com."), status: 200,
			key: "api.github.com." + repoPath, auth: ""},
		{name: "a trailing dot only in Host is the same host",
			target: "api.github.com:443", sni: "api.github.com", req: get(repoPath, "api.github.com."), status: 200,
			key: "api.github.com" + repoPath, auth: "Bearer tok-dev-yagihash/cage"},
		{name: "a trailing dot elsewhere: a tunnel as usual",
			target: "example.com.:443", sni: "example.com", req: get("/x", "example.com"), status: 200,
			key: "example.com./x", auth: "token dummy"},
		{name: "port 0443 also loses its Authorization",
			target: "github.com:0443", sni: "github.com", req: get("/yagihash/cage.git/info/refs", "github.com:0443"), status: 200,
			key: "github.com:0443/yagihash/cage.git/info/refs", auth: ""},
		{name: "port 0443 gets no token",
			target: "api.github.com:0443", sni: "api.github.com", req: get(repoPath, "api.github.com:0443"), status: 200,
			key: "api.github.com:0443" + repoPath, auth: ""},
		{name: "two Authorization headers in two cases",
			target: "api.github.com:443", sni: "api.github.com", req: get(repoPath, "api.github.com", "authorization: token other\r\n"), status: 200,
			key: "api.github.com" + repoPath, auth: "Bearer tok-dev-yagihash/cage"},
		{name: "dot segments get the named repository's token only",
			target: "api.github.com:443", sni: "api.github.com", req: get("/repos/yagihash/cage/../cages/pulls", "api.github.com"), status: 200,
			key: "api.github.com/repos/yagihash/cage/../cages/pulls", auth: "Bearer tok-dev-yagihash/cage"},
		{name: "an escaped slash names none of the project's",
			target: "api.github.com:443", sni: "api.github.com", req: get("/repos/yagihash%2fcage/pulls", "api.github.com"), status: 200,
			key: "api.github.com/repos/yagihash%2fcage/pulls", auth: ""},
		{name: "an escaped branch name is not refused",
			target: "api.github.com:443", sni: "api.github.com", req: get("/repos/yagihash/cage/branches/feat%2Fx", "api.github.com"), status: 200,
			key: "api.github.com/repos/yagihash/cage/branches/feat%2Fx", auth: "Bearer tok-dev-yagihash/cage"},
		// A target with a scheme and no "//" is an opaque URL: it has no
		// host for the Host check to read, and would go upstream as it is,
		// beside the tunnel's token.
		{name: "a target that is not a path, naming another host",
			target: "api.github.com:443", sni: "api.github.com", req: get("x:http://other.example/secret?q=1", "api.github.com"), status: 400},
		{name: "a target that is not a path, naming another repository",
			target: "api.github.com:443", sni: "api.github.com", req: get("x:https://api.github.com/repos/someone/else/pulls", "api.github.com"), status: 400},
		{name: "an absolute URL of the tunnel's own host",
			target: "api.github.com:443", sni: "api.github.com", req: get("https://api.github.com"+repoPath, "api.github.com"), status: 400},
		{name: "a repository not the project's",
			target: "api.github.com:443", sni: "api.github.com", req: get("/repos/someone/else/pulls", "api.github.com"), status: 200,
			key: "api.github.com/repos/someone/else/pulls", auth: ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := startGitHubProxy(t, nil)
			if got := raw(t, g.as(t, "dev"), c.target, c.sni, c.req); got != c.status {
				t.Errorf("status %d, want %d", got, c.status)
			}
			g.mu.Lock()
			defer g.mu.Unlock()
			if c.key == "" {
				if len(g.auth) != 0 {
					t.Errorf("upstream got %v", g.auth)
				}
				return
			}
			if got, ok := g.auth[c.key]; !ok || got != c.auth || len(g.auth) != 1 {
				t.Errorf("upstream got %v, want only %s with %q", g.auth, c.key, c.auth)
			}
			for k, v := range g.auth {
				if strings.Contains(v, "tok-") && !strings.HasPrefix(k, "api.github.com/") && !strings.HasPrefix(k, "github.com/") {
					t.Errorf("a token went to %s", k)
				}
			}
		})
	}
}

func TestPlainHTTPToGitHubGetsNoTokenAndLosesItsAuthorization(t *testing.T) {
	testenv.NeedsPorts(t)
	var mu sync.Mutex
	got := map[string][]string{}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got[r.Host+r.URL.Path] = r.Header.Values("Authorization")
		mu.Unlock()
	}))
	defer upstream.Close()
	var mints atomic.Int32
	f := startProxySetUp(t, nil, Config{Roles: map[string]RoleConfig{"dev": {}}}, func(s *Server) {
		s.Transport = upstreamFor(upstream.Listener.Addr().String(), nil)
		s.GitHub = &GitHub{Repositories: []string{"yagihash/cage"}, Token: func(context.Context, string, string) (string, error) {
			mints.Add(1)
			return "tok", nil
		}}
	})
	send := func(f *fixture, url string) {
		req, _ := http.NewRequest("GET", url, nil)
		req.Header.Set("Authorization", "token dummy")
		resp, err := f.client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	send(f.as(t, "dev"), "http://api.github.com/repos/yagihash/cage/pulls")
	send(f.as(t, "dev"), "http://example.com/x")
	send(f, "http://github.com/y")
	mu.Lock()
	defer mu.Unlock()
	for key, want := range map[string][]string{
		"api.github.com/repos/yagihash/cage/pulls": nil, // a role's: dropped, nothing added
		"example.com/x": {"token dummy"}, // not GitHub: as it was
		"github.com/y":  {"token dummy"}, // no role: as it was
	} {
		v, ok := got[key]
		if !ok || strings.Join(v, ",") != strings.Join(want, ",") {
			t.Errorf("%s: upstream got %q (reached: %v), want %q", key, v, ok, want)
		}
	}
	if mints.Load() != 0 {
		t.Errorf("a token was asked for plain http")
	}
}

// A request that would revoke the token every agent of the role shares, or
// have it sent back, does not reach GitHub. Others with such a path do, and
// so do those that carry no token of cage's.
func TestRequestsThatWouldHarmTheTokenAreRefused(t *testing.T) {
	g := startGitHubProxy(t, nil)
	dev := g.as(t, "dev")
	for _, c := range []struct {
		f                 *fixture
		method, host, uri string
		status            int
	}{
		{dev, "DELETE", "api.github.com", "/installation/token", http.StatusForbidden},
		{dev, "DELETE", "api.github.com", "//installation/./token/", http.StatusForbidden},
		{dev, "DELETE", "api.github.com", "/installation%2Ftoken?x=1", http.StatusForbidden},
		{dev, "DELETE", "api.github.com", "/Installation/%74oken", http.StatusForbidden},
		{dev, "POST", "api.github.com", "/installation/token", http.StatusForbidden},
		{dev, "DELETE", "uploads.github.com", "/installation/token", http.StatusForbidden},
		{dev, "TRACE", "api.github.com", "/repos/yagihash/cage", http.StatusForbidden},
		{dev, "TRACE", "github.com", "/yagihash/cage.git/info/refs", http.StatusForbidden},
		{dev, "GET", "api.github.com", "/installation/repositories", http.StatusOK},
		{dev, "DELETE", "api.github.com", "/repos/yagihash/cage/contents/installation/token", http.StatusOK},
		{dev, "DELETE", "example.com", "/installation/token", http.StatusOK},
		{g.fixture, "DELETE", "api.github.com", "/installation/token", http.StatusOK},
	} {
		g.mu.Lock()
		clear(g.auth)
		g.mu.Unlock()
		req := fmt.Sprintf("%s %s HTTP/1.1\r\nHost: %s\r\nConnection: close\r\n\r\n", c.method, c.uri, c.host)
		got := raw(t, c.f, c.host+":443", c.host, req)
		g.mu.Lock()
		reached := len(g.auth) > 0
		g.mu.Unlock()
		if got != c.status || reached != (c.status == http.StatusOK) {
			t.Errorf("%s %s%s: status %d, reached upstream: %v; want %d", c.method, c.host, c.uri, got, reached, c.status)
		}
	}
	if !g.logs.contains("it would revoke the role's token") {
		t.Error("the log does not say what was refused")
	}
}
