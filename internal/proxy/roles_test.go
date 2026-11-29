package proxy

import (
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yagihash/cage/internal/testenv"
)

func TestRequestsCarryTheirListenersRole(t *testing.T) {
	testenv.NeedsPorts(t)
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "ok")
	}))
	defer upstream.Close()
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "ok")
	}))
	defer plain.Close()
	path := filepath.Join(t.TempDir(), "logs", "access.jsonl")
	f := startProxyWith(t, upstream, Config{
		AllowInternal: []string{upstream.Listener.Addr().String(), plain.Listener.Addr().String()},
		Log:           &LogConfig{Path: path},
		Roles:         map[string]RoleConfig{"dev": {}, "review": {}},
	})

	get := func(f *fixture, url string) {
		t.Helper()
		resp, err := f.client().Get(url)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
	get(f, upstream.URL+"/none")
	get(f.as(t, "dev"), upstream.URL+"/dev")       // in a CONNECT tunnel
	get(f.as(t, "review"), plain.URL+"/review")    // an absolute http:// URL
	get(f.as(t, "dev"), upstream.URL+"/dev-again") // a new tunnel keeps the role

	roles := map[string]string{}
	for _, e := range readEntries(t, path, 4) {
		roles[e.Path] = e.Role
	}
	for path, want := range map[string]string{"/none": "", "/dev": "dev", "/review": "review", "/dev-again": "dev"} {
		if got, ok := roles[path]; !ok || got != want {
			t.Errorf("%s: role %q (logged %v), want %q", path, got, ok, want)
		}
	}
}

func TestARefusedTunnelIsLoggedWithItsRole(t *testing.T) {
	path := filepath.Join(t.TempDir(), "logs", "access.jsonl")
	f := startProxyWith(t, nil, Config{Log: &LogConfig{Path: path}, Roles: map[string]RoleConfig{"dev": {}}})
	c := f.as(t, "dev").connect(t, "example.com:443")
	c.Write([]byte("not TLS"))
	e := readEntries(t, path, 1)[0]
	if e.Kind != "tunnel" || e.Role != "dev" || e.Outcome != OutcomeRefused {
		t.Errorf("entry = %+v", e)
	}
}

func TestRolesInTheConfig(t *testing.T) {
	ok := "ca_dir: ca\nroles:\n  dev: {listen: 127.0.0.1:18081}\n  review: {listen: 127.0.0.1:18082}\n"
	c, err := LoadConfig(writeConfig(t, ok))
	if err != nil {
		t.Fatal(err)
	}
	if got := c.addresses(); len(got) != 2 || got[0] != (address{"dev", "127.0.0.1:18081", true}) || got[1] != (address{"review", "127.0.0.1:18082", true}) {
		t.Errorf("addresses = %v", got)
	}
	for name, tt := range map[string]struct{ yaml, want string }{
		"same port twice":   {"listen: 127.0.0.1:18081\nca_dir: ca\nroles:\n  dev: {listen: 127.0.0.1:18081}\n", "is also listen"},
		"same port, v4/v6":  {"ca_dir: ca\nroles:\n  dev: {listen: '127.0.0.1:18081'}\n  gate: {listen: '[::ffff:127.0.0.1]:18081'}\n", "is also"},
		"bad role name":     {"ca_dir: ca\nroles:\n  Dev: {listen: 127.0.0.1:18081}\n", "role \"Dev\""},
		"role not local":    {"ca_dir: ca\nroles:\n  dev: {listen: 0.0.0.0:18081}\n", "roles.dev.listen"},
		"role without port": {"ca_dir: ca\nroles:\n  dev: {listen: 127.0.0.1:0}\n", "needs a port"},
		"role, no address":  {"ca_dir: ca\nroles:\n  dev: {}\n", "roles.dev.listen"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := LoadConfig(writeConfig(t, tt.yaml))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("err = %v, want it to contain %q", err, tt.want)
			}
		})
	}
}

func TestGitHubInTheConfig(t *testing.T) {
	ok := "ca_dir: ca\nroles:\n  dev: {listen: 127.0.0.1:18081, policy: cage-developer}\ngithub:\n  repositories: [yagihash/cage]\n  issuer: https://yagihash.github.io/cages\n  key_blob: key.blob\n"
	c, err := LoadConfig(writeConfig(t, ok))
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(c.GitHub.KeyBlob) {
		t.Errorf("key_blob %q is not made absolute", c.GitHub.KeyBlob)
	}
	base := "ca_dir: ca\nroles:\n  dev: {listen: 127.0.0.1:18081, policy: cage-developer}\n"
	for name, tt := range map[string]struct{ yaml, want string }{
		"no repositories":  {base + "github: {issuer: 'https://x.example'}\n", "at least one"},
		"bad repository":   {base + "github: {issuer: 'https://x.example', repositories: [cage]}\n", "owner/name"},
		"repository twice": {base + "github: {issuer: 'https://x.example', repositories: [o/r, O/R]}\n", "twice"},
		"http issuer":      {base + "github: {issuer: 'http://x.example', repositories: [o/r]}\n", "github.issuer"},
		"http endpoint":    {base + "github: {issuer: 'https://x.example', endpoint: 'http://sts.example/token', repositories: [o/r]}\n", "github.endpoint"},
		"no roles":         {"listen: 127.0.0.1:18080\nca_dir: ca\ngithub: {issuer: 'https://x.example', repositories: [o/r]}\n", "needs roles"},
		"role, no policy":  {"ca_dir: ca\nroles:\n  dev: {listen: 127.0.0.1:18081}\ngithub: {issuer: 'https://x.example', repositories: [o/r]}\n", "roles.dev.policy"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := LoadConfig(writeConfig(t, tt.yaml))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("err = %v, want it to contain %q", err, tt.want)
			}
		})
	}
}

func TestUpgradesAreRefused(t *testing.T) {
	testenv.NeedsPorts(t)
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("an upgrade reached upstream: %s %s", r.Method, r.URL)
	}))
	defer upstream.Close()
	plain := httptest.NewServer(upstream.Config.Handler)
	defer plain.Close()
	path := filepath.Join(t.TempDir(), "logs", "access.jsonl")
	f := startProxyWith(t, upstream, Config{
		AllowInternal: []string{upstream.Listener.Addr().String(), plain.Listener.Addr().String()},
		Log:           &LogConfig{Path: path},
	})
	for _, c := range []struct{ url, upgrade, connection string }{
		{upstream.URL + "/ws", "websocket", "Upgrade"},
		{plain.URL + "/ws", "websocket", "Upgrade"},
		{upstream.URL + "/h2c-and-ws", "h2c, websocket", "Upgrade, HTTP2-Settings"},
		{upstream.URL + "/only-connection", "", "keep-alive, upgrade"},
	} {
		req, _ := http.NewRequest("GET", c.url, nil)
		if c.upgrade != "" {
			req.Header.Set("Upgrade", c.upgrade)
		}
		req.Header.Set("Connection", c.connection)
		resp, err := f.client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("%s: status %d, want 403", c.url, resp.StatusCode)
		}
	}
	for _, e := range readEntries(t, path, 4) {
		if e.Outcome != OutcomeRefused || !strings.Contains(e.Reason, "upgrade") {
			t.Errorf("entry = %+v", e)
		}
	}
}

func TestH2COffersAreDropped(t *testing.T) {
	testenv.NeedsPorts(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Upgrade") != "" || r.Header.Get("HTTP2-Settings") != "" || r.Header.Get("X-Hop") != "" {
			t.Errorf("upstream got an upgrade offer: %v", r.Header)
		}
		io.WriteString(w, "plain")
	}))
	defer upstream.Close()
	f := startProxyWith(t, nil, Config{AllowInternal: []string{upstream.Listener.Addr().String()}})
	req, _ := http.NewRequest("GET", upstream.URL+"/x", nil)
	req.Header.Set("Upgrade", "h2c")
	req.Header.Set("HTTP2-Settings", "AAMAAABkAARAAAAAAAIAAAAA")
	req.Header.Set("Connection", "Upgrade, HTTP2-Settings, X-Hop")
	req.Header.Set("X-Hop", "1")
	resp, err := f.client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(b) != "plain" {
		t.Errorf("status %d, body %q", resp.StatusCode, b)
	}
}

func TestUnaskedSwitchIsAnError(t *testing.T) {
	testenv.NeedsPorts(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, rw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer c.Close()
		rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
		rw.Flush()
	}))
	defer upstream.Close()
	path := filepath.Join(t.TempDir(), "logs", "access.jsonl")
	f := startProxyWith(t, nil, Config{AllowInternal: []string{upstream.Listener.Addr().String()}, Log: &LogConfig{Path: path}})
	resp, err := f.client().Get(upstream.URL + "/x")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway {
		t.Errorf("status %d, want 502", resp.StatusCode)
	}
	if e := readEntries(t, path, 1)[0]; e.Outcome != OutcomeError || e.Status != http.StatusBadGateway {
		t.Errorf("entry = %+v", e)
	}
}
