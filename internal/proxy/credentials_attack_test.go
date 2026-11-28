package proxy

import (
	"bufio"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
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
		{name: "a trailing dot is another host: SNI without it is refused",
			target: "api.github.com.:443", sni: "api.github.com", req: get(repoPath, "api.github.com."), status: 0},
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

func TestPlainHTTPToGitHubGetsNoToken(t *testing.T) {
	g := startGitHubProxy(t, nil)
	g.do(t, g.as(t, "dev"), "GET", "http://api.github.com/repos/yagihash/cage/pulls")
	if g.mints.Load() != 0 {
		t.Errorf("a token was asked for plain http")
	}
	for k, v := range g.auth {
		if strings.Contains(v, "tok-") {
			t.Errorf("a token went to %s over plain http", k)
		}
	}
}
