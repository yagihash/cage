package proxy

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/yagihash/cage/internal/testenv"
)

// githubFixture runs a proxy whose upstream answers for every host (as if
// it were api.github.com and github.com), and records the Authorization it
// gets for each path.
type githubFixture struct {
	*fixture
	mu    sync.Mutex
	auth  map[string]string // path -> Authorization upstream got; absent if not reached
	mints atomic.Int32
}

func startGitHubProxy(t *testing.T, tokenErr error) *githubFixture {
	t.Helper()
	testenv.NeedsPorts(t)
	g := &githubFixture{auth: map[string]string{}}
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		// Every value, so that a second Authorization would show.
		g.auth[r.Host+r.URL.EscapedPath()] = strings.Join(r.Header.Values("Authorization"), " | ")
		g.mu.Unlock()
		io.WriteString(w, "ok")
	}))
	t.Cleanup(upstream.Close)
	// Every destination is the fake upstream; it is trusted under its own name.
	pool := x509.NewCertPool()
	pool.AddCert(upstream.Certificate())
	g.fixture = startProxySetUp(t, nil, Config{Roles: map[string]RoleConfig{"dev": {}}}, func(s *Server) {
		s.Transport = upstreamFor(upstream.Listener.Addr().String(), pool)
		s.GitHub = &GitHub{
			Repositories: []string{"yagihash/cage", "yagihash/cages"},
			Token: func(_ context.Context, role, repo string) (string, error) {
				g.mints.Add(1)
				if tokenErr != nil {
					return "", tokenErr
				}
				return "tok-" + role + "-" + repo, nil
			},
		}
	})
	return g
}

// upstreamFor sends every request to addr, trusting pool for TLS.
func upstreamFor(addr string, pool *x509.CertPool) *http.Transport {
	return &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		},
		TLSClientConfig: &tls.Config{RootCAs: pool, ServerName: "example.com"},
	}
}

func (g *githubFixture) do(t *testing.T, f *fixture, method, url string) int {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(""))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "token dummy-from-the-agent")
	resp, err := f.client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	return resp.StatusCode
}

func (g *githubFixture) got(key string) (string, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	v, ok := g.auth[key]
	return v, ok
}

func basic(tok string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+tok))
}

func TestTokensGoIntoGitHubRequests(t *testing.T) {
	g := startGitHubProxy(t, nil)
	dev := g.as(t, "dev")
	for _, c := range []struct {
		method, url, key, want string
	}{
		{"GET", "https://api.github.com/repos/yagihash/cage/pulls", "api.github.com/repos/yagihash/cage/pulls", "Bearer tok-dev-yagihash/cage"},
		{"GET", "https://api.github.com/repos/YAGIHASH/Cages/issues", "api.github.com/repos/YAGIHASH/Cages/issues", "Bearer tok-dev-yagihash/cages"},
		{"POST", "https://api.github.com/graphql", "api.github.com/graphql", "Bearer tok-dev-yagihash/cage"},
		{"GET", "https://api.github.com/user", "api.github.com/user", "Bearer tok-dev-yagihash/cage"},
		{"POST", "https://uploads.github.com/repos/yagihash/cages/releases/1/assets", "uploads.github.com/repos/yagihash/cages/releases/1/assets", "Bearer tok-dev-yagihash/cages"},
		{"GET", "https://api.github.com/repos/someone/else/pulls", "api.github.com/repos/someone/else/pulls", ""},
		{"GET", "https://github.com/yagihash/cage.git/info/refs?service=git-upload-pack", "github.com/yagihash/cage.git/info/refs", basic("tok-dev-yagihash/cage")},
		{"POST", "https://github.com/yagihash/cage/git-upload-pack", "github.com/yagihash/cage/git-upload-pack", basic("tok-dev-yagihash/cage")},
		{"GET", "https://github.com/someone/else.git/info/refs", "github.com/someone/else.git/info/refs", ""},
		{"GET", "https://github.com/yagihash/cage", "github.com/yagihash/cage", ""},
		{"GET", "https://example.com/elsewhere", "example.com/elsewhere", "token dummy-from-the-agent"},
	} {
		if code := g.do(t, dev, c.method, c.url); code != http.StatusOK {
			t.Errorf("%s %s: status %d", c.method, c.url, code)
			continue
		}
		if got, ok := g.got(c.key); !ok || got != c.want {
			t.Errorf("%s %s: upstream got Authorization %q (reached: %v), want %q", c.method, c.url, got, ok, c.want)
		}
	}
}

func TestNoTokensWithoutARole(t *testing.T) {
	g := startGitHubProxy(t, nil)
	g.do(t, g.fixture, "GET", "https://api.github.com/repos/yagihash/cage/pulls")
	if got, _ := g.got("api.github.com/repos/yagihash/cage/pulls"); got != "token dummy-from-the-agent" {
		t.Errorf("upstream got %q, want the request as it was", got)
	}
	if g.mints.Load() != 0 {
		t.Errorf("%d tokens asked for without a role", g.mints.Load())
	}
}

func TestARequestWithoutItsTokenIsNotRelayed(t *testing.T) {
	g := startGitHubProxy(t, errors.New("ghmint is down"))
	if code := g.do(t, g.as(t, "dev"), "GET", "https://api.github.com/repos/yagihash/cage/pulls"); code != http.StatusBadGateway {
		t.Errorf("status %d, want 502", code)
	}
	if _, ok := g.got("api.github.com/repos/yagihash/cage/pulls"); ok {
		t.Error("the request reached upstream without its token")
	}
	if !g.logs.contains("cannot get a token") || !g.logs.contains("ghmint is down") {
		t.Error("the log does not say why the request was refused")
	}
}

func TestRepositoriesInPaths(t *testing.T) {
	for path, want := range map[string]struct {
		name  string
		named bool
	}{
		"/repos/o/r":         {"o/r", true},
		"/repos/o/r/pulls/1": {"o/r", true},
		"/repos/o":           {"", true},
		"/repos/o%2Fr/x":     {"", true},
		"/repos/../r/x":      {"", true},
		"/graphql":           {"", false},
		"/repositories/1/x":  {"", false},
		"/repos_extra/o/r":   {"", false},
	} {
		if name, named := apiRepository(path); name != want.name || named != want.named {
			t.Errorf("apiRepository(%q) = %q, %v; want %q, %v", path, name, named, want.name, want.named)
		}
	}
	for path, want := range map[string]struct {
		name  string
		isGit bool
	}{
		"/o/r.git/info/refs":          {"o/r", true},
		"/o/r/git-receive-pack":       {"o/r", true},
		"/o/r.git/info/lfs/objects/x": {"o/r", true},
		"/o/r":                        {"", false},
		"/o/r/pulls":                  {"", false},
		"/o/%2e%2e/info/refs":         {"", true},
	} {
		if name, isGit := gitRepository(path); name != want.name || isGit != want.isGit {
			t.Errorf("gitRepository(%q) = %q, %v; want %q, %v", path, name, isGit, want.name, want.isGit)
		}
	}
}

// GitHub's 401 to a request that carried one of cage's tokens says the
// token is dead: Refused is told which, so that it is not given again. A
// 401 to a request that got no token, or any other answer, tells nothing.
func TestARefusedTokenIsReported(t *testing.T) {
	testenv.NeedsPorts(t)
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/dead"):
			http.Error(w, `{"message":"Bad credentials"}`, http.StatusUnauthorized)
		case strings.HasSuffix(r.URL.Path, "/forbidden"):
			http.Error(w, "no", http.StatusForbidden)
		default:
			io.WriteString(w, "ok")
		}
	}))
	defer upstream.Close()
	pool := x509.NewCertPool()
	pool.AddCert(upstream.Certificate())
	var mu sync.Mutex
	var refused []string
	f := startProxySetUp(t, nil, Config{Roles: map[string]RoleConfig{"dev": {}}}, func(s *Server) {
		s.Transport = upstreamFor(upstream.Listener.Addr().String(), pool)
		s.GitHub = &GitHub{
			Repositories: []string{"yagihash/cage", "yagihash/cages"},
			Token:        func(_ context.Context, role, repo string) (string, error) { return "tok-" + role + "-" + repo, nil },
			Refused: func(role, repo, tok string) {
				mu.Lock()
				defer mu.Unlock()
				refused = append(refused, role+" "+repo+" "+tok)
			},
		}
	})
	dev := f.as(t, "dev")
	for url, want := range map[string]int{
		"https://api.github.com/repos/yagihash/cage/ok":        http.StatusOK,
		"https://api.github.com/repos/yagihash/cage/forbidden": http.StatusForbidden,
		"https://api.github.com/repos/someone/else/dead":       http.StatusUnauthorized, // no token went
		"https://example.com/dead":                             http.StatusUnauthorized, // not GitHub
		"https://api.github.com/repos/yagihash/cages/dead":     http.StatusUnauthorized,
	} {
		resp, err := dev.client().Get(url)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("%s: status %d, want %d", url, resp.StatusCode, want)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if want := []string{"dev yagihash/cages tok-dev-yagihash/cages"}; !slices.Equal(refused, want) {
		t.Errorf("refused = %q, want %q", refused, want)
	}
}
