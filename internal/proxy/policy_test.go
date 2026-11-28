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
	"strconv"
	"strings"
	"testing"
)

// writePolicy writes rego files into a new directory and returns it.
func writePolicy(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, src := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

const githubPolicy = `package cage.proxy

allow if input.host == "api.github.com"

allow if {
	input.host == "github.com"
	input.method == "GET"
}

deny contains "no pushes to github.com" if {
	input.host == "github.com"
	endswith(input.path, "/git-receive-pack")
}

deny contains "no deletes" if input.method == "DELETE"
`

func loadTestPolicy(t *testing.T, cfg PolicyConfig) *Policy {
	t.Helper()
	p, err := LoadPolicy(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestPolicyDecide(t *testing.T) {
	dir := writePolicy(t, map[string]string{"github.rego": githubPolicy})
	deny := loadTestPolicy(t, PolicyConfig{Dir: dir})
	allow := loadTestPolicy(t, PolicyConfig{Dir: dir, Default: DefaultAllow})
	in := func(method, host, path string) PolicyInput {
		return PolicyInput{Scheme: "https", Host: host, Port: 443, Method: method, Path: path, Query: map[string][]string{}}
	}
	for _, tt := range []struct {
		name               string
		in                 PolicyInput
		denyAllows, either bool
		reason             string
	}{
		{name: "allowed host", in: in("POST", "api.github.com", "/repos/o/r/pulls"), denyAllows: true},
		{name: "allowed by a rule with conditions", in: in("GET", "github.com", "/o/r.git/info/refs"), denyAllows: true},
		{name: "deny wins over allow", in: in("DELETE", "api.github.com", "/repos/o/r"), reason: "no deletes", either: true},
		{name: "deny on a host no rule allows", in: in("POST", "github.com", "/o/r.git/git-receive-pack"), reason: "no pushes", either: true},
		{name: "no rule", in: in("GET", "example.com", "/"), reason: "no rule allows GET https://example.com:443/"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			d := deny.Decide(context.Background(), tt.in)
			if d.Allowed != tt.denyAllows || !strings.Contains(d.Reason, tt.reason) {
				t.Errorf("default deny: %+v", d)
			}
			d = allow.Decide(context.Background(), tt.in)
			// With default allow, only an explicit deny refuses.
			if want := !tt.either; d.Allowed != want {
				t.Errorf("default allow: %+v, want allowed=%v", d, want)
			}
		})
	}
}

func TestPolicyFailsClosed(t *testing.T) {
	// Two values for one complete rule: an evaluation error.
	dir := writePolicy(t, map[string]string{"bad.rego": `package cage.proxy

allow := true if input.method == "GET"
allow := false if input.host == "example.com"
`})
	p := loadTestPolicy(t, PolicyConfig{Dir: dir, Default: DefaultAllow})
	d := p.Decide(context.Background(), PolicyInput{Method: "GET", Host: "example.com", Port: 443, Scheme: "https"})
	if d.Allowed || !strings.Contains(d.Reason, "the policy failed") {
		t.Errorf("an evaluation error let the request through: %+v", d)
	}
}

func TestLoadPolicyErrors(t *testing.T) {
	if _, err := LoadPolicy(context.Background(), PolicyConfig{Dir: t.TempDir()}); err == nil || !strings.Contains(err.Error(), "holds no policy") {
		t.Errorf("empty dir: err = %v", err)
	}
	broken := writePolicy(t, map[string]string{"broken.rego": "package cage.proxy\nallow if {"})
	if _, err := LoadPolicy(context.Background(), PolicyConfig{Dir: broken}); err == nil {
		t.Error("a policy that does not compile was loaded")
	}
	// A typo in the package or rule names must not load as a policy that decides nothing.
	typoPackage := writePolicy(t, map[string]string{"p.rego": "package cage.proxies\nallow if true\n"})
	if _, err := LoadPolicy(context.Background(), PolicyConfig{Dir: typoPackage}); err == nil || !strings.Contains(err.Error(), "declares package cage.proxy") {
		t.Errorf("misnamed package: err = %v", err)
	}
	typoRules := writePolicy(t, map[string]string{"p.rego": "package cage.proxy\nallowed if true\ndenies contains \"x\" if true\n"})
	if _, err := LoadPolicy(context.Background(), PolicyConfig{Dir: typoRules}); err == nil || !strings.Contains(err.Error(), "neither allow nor deny") {
		t.Errorf("misnamed rules: err = %v", err)
	}
	onlyDeny := writePolicy(t, map[string]string{"p.rego": "package cage.proxy\ndeny contains \"x\" if input.method == \"DELETE\"\n"})
	if _, err := LoadPolicy(context.Background(), PolicyConfig{Dir: onlyDeny, Default: DefaultAllow}); err != nil {
		t.Errorf("a policy with only deny was refused: %v", err)
	}
	// Policy tests are not part of the policy.
	withTest := writePolicy(t, map[string]string{
		"p.rego":      "package cage.proxy\nallow if true\n",
		"p_test.rego": "package cage.proxy\ntest_x if { this does not compile",
	})
	if _, err := LoadPolicy(context.Background(), PolicyConfig{Dir: withTest}); err != nil {
		t.Errorf("a _test.rego file was loaded: %v", err)
	}
}

func TestPolicyThroughTheProxy(t *testing.T) {
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "ok") }))
	defer upstream.Close()
	host, port, _ := net.SplitHostPort(upstream.Listener.Addr().String())
	policy := `package cage.proxy

allow if {
	input.host == "` + host + `"
	input.port == ` + port + `
	startswith(input.path, "/allowed")
	input.query.page == ["1"]
}
`
	for _, mode := range []string{ModeEnforce, ModeObserve} {
		t.Run(mode, func(t *testing.T) {
			logPath := filepath.Join(t.TempDir(), "access.jsonl")
			f := startProxyWith(t, upstream, Config{
				AllowInternal: []string{upstream.Listener.Addr().String()},
				Policy:        &PolicyConfig{Dir: writePolicy(t, map[string]string{"p.rego": policy}), Mode: mode},
				Log:           &LogConfig{Path: logPath},
			})
			c := f.client()
			status := func(path string) int {
				resp, err := c.Get(upstream.URL + path)
				if err != nil {
					t.Fatal(err)
				}
				resp.Body.Close()
				return resp.StatusCode
			}
			if got := status("/allowed?page=1"); got != http.StatusOK {
				t.Errorf("allowed request: %d", got)
			}
			got := status("/other")
			entries := readEntries(t, logPath, 2)
			other := entries[1]
			switch mode {
			case ModeEnforce:
				if got != http.StatusForbidden || other.Outcome != OutcomeRefused || !strings.Contains(other.Reason, "no rule allows") {
					t.Errorf("enforce: status %d, entry %+v", got, other)
				}
			case ModeObserve:
				if got != http.StatusOK || other.Outcome != OutcomeOK || !other.WouldRefuse || !strings.Contains(other.PolicyReason, "no rule allows") {
					t.Errorf("observe: status %d, entry %+v", got, other)
				}
			}
			if entries[0].WouldRefuse || entries[0].Outcome != OutcomeOK {
				t.Errorf("the allowed request was logged as %+v", entries[0])
			}
		})
	}
}

func TestPolicyIsCheckedPerRequestInATunnel(t *testing.T) {
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer upstream.Close()
	host, port, _ := net.SplitHostPort(upstream.Listener.Addr().String())
	n, _ := strconv.Atoi(port)
	policy := "package cage.proxy\n\nallow if {\n\tinput.host == \"" + host + "\"\n\tinput.port == " + strconv.Itoa(n) + "\n\tinput.method == \"GET\"\n}\n"
	f := startProxyWith(t, upstream, Config{
		AllowInternal: []string{upstream.Listener.Addr().String()},
		Policy:        &PolicyConfig{Dir: writePolicy(t, map[string]string{"p.rego": policy})},
	})
	// One client reuses one tunnel: the second request must still be checked.
	c := f.client()
	for method, want := range map[string]int{http.MethodGet: http.StatusOK, http.MethodPost: http.StatusForbidden} {
		req, _ := http.NewRequest(method, upstream.URL, nil)
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("%s: %d, want %d", method, resp.StatusCode, want)
		}
	}
}

func TestExamplePolicy(t *testing.T) {
	dir := filepath.Join("..", "..", "examples", "proxy", "policy")
	p := loadTestPolicy(t, PolicyConfig{Dir: dir})
	in := func(scheme, host string, port int) PolicyInput {
		return PolicyInput{Scheme: scheme, Host: host, Port: port, Method: "GET", Path: "/", Query: map[string][]string{}}
	}
	for _, tt := range []struct {
		in      PolicyInput
		allowed bool
	}{
		{in("https", "api.anthropic.com", 443), true},
		{in("https", "api.github.com", 443), true},
		{in("https", "proxy.golang.org", 443), true},
		{in("https", "example.com", 443), false},
		{in("http", "api.github.com", 80), false},
		{in("https", "api.github.com", 8443), false},
	} {
		if d := p.Decide(context.Background(), tt.in); d.Allowed != tt.allowed {
			t.Errorf("%s://%s:%d: %+v, want allowed=%v", tt.in.Scheme, tt.in.Host, tt.in.Port, d, tt.allowed)
		}
	}
	if _, err := LoadConfig(filepath.Join("..", "..", "examples", "proxy", "proxy.yaml")); err != nil {
		t.Errorf("the example proxy.yaml does not load: %v", err)
	}
}

func TestCanonicalPath(t *testing.T) {
	for raw, ok := range map[string]bool{
		"/repos/o/r/pulls":           true,
		"/":                          true,
		"/dir/":                      true,
		"/a%20b":                     true,
		"/allowed/../secret":         false,
		"/allowed/./x":               false,
		"/o/r.git//git-receive-pack": false,
		"/a%2Fb":                     false,
		"/a%2fb":                     false,
		"/a%5Cb":                     false,
		"/allowed/%2e%2e/secret":     false,
		"/a\\b":                      false,
	} {
		u, err := url.Parse("https://example.com" + raw)
		if err != nil {
			t.Fatal(err)
		}
		if got := canonicalPath(u) == nil; got != ok {
			t.Errorf("canonicalPath(%q) ok = %v, want %v", raw, got, ok)
		}
	}
}

func TestPolicyRefusesNonCanonicalPathsEvenWhenObserving(t *testing.T) {
	var reached []string
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reached = append(reached, r.URL.RawPath+r.URL.Path) }))
	defer upstream.Close()
	logPath := filepath.Join(t.TempDir(), "access.jsonl")
	f := startProxyWith(t, upstream, Config{
		AllowInternal: []string{upstream.Listener.Addr().String()},
		Policy:        &PolicyConfig{Dir: writePolicy(t, map[string]string{"p.rego": "package cage.proxy\nallow if startswith(input.path, \"/allowed\")\n"}), Mode: ModeObserve},
		Log:           &LogConfig{Path: logPath},
	})
	pool := x509.NewCertPool()
	pool.AddCert(f.ca.Cert)
	host, _, _ := net.SplitHostPort(upstream.Listener.Addr().String())
	// Sent raw, so that no client library cleans the path first.
	for _, path := range []string{"/allowed/../secret", "/allowed%2F..%2Fsecret"} {
		tc := tls.Client(f.connect(t, upstream.Listener.Addr().String()), &tls.Config{ServerName: host, RootCAs: pool})
		fmt.Fprintf(tc, "GET %s HTTP/1.1\r\nHost: %s\r\nConnection: close\r\n\r\n", path, upstream.Listener.Addr())
		resp, err := http.ReadResponse(bufio.NewReader(tc), nil)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", path, resp.StatusCode)
		}
	}
	if len(reached) != 0 {
		t.Errorf("non-canonical paths reached upstream: %v", reached)
	}
	if e := readEntries(t, logPath, 2)[0]; e.Outcome != OutcomeRefused || !strings.Contains(e.Reason, "dot-segments") {
		t.Errorf("entry = %+v", e)
	}
}

func TestObserveKeepsThePolicyReasonApartFromErrors(t *testing.T) {
	// Upstream is loopback and not allowed: the relay fails after the policy let it through.
	upstream := httptest.NewTLSServer(http.NotFoundHandler())
	defer upstream.Close()
	logPath := filepath.Join(t.TempDir(), "access.jsonl")
	f := startProxyWith(t, upstream, Config{
		Policy: &PolicyConfig{Dir: writePolicy(t, map[string]string{"p.rego": "package cage.proxy\nallow if false\n"}), Mode: ModeObserve},
		Log:    &LogConfig{Path: logPath},
	})
	resp, err := f.client().Get(upstream.URL + "/x")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	e := readEntries(t, logPath, 1)[0]
	if !e.WouldRefuse || !strings.Contains(e.PolicyReason, "no rule allows") || !strings.Contains(e.Reason, "internal address") {
		t.Errorf("entry = %+v: the policy reason and the error must both survive", e)
	}
}

func TestPolicyReasonIsRedactedInTheDiagnosticLog(t *testing.T) {
	upstream := httptest.NewTLSServer(http.NotFoundHandler())
	defer upstream.Close()
	f := startProxyWith(t, upstream, Config{
		AllowInternal: []string{upstream.Listener.Addr().String()},
		Policy:        &PolicyConfig{Dir: writePolicy(t, map[string]string{"p.rego": "package cage.proxy\nallow if false\n"})},
	})
	resp, err := f.client().Get(upstream.URL + "/download/" + testToken)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	waitFor(t, func() bool { return f.logs.contains("refused a request") })
	if f.logs.contains(testToken) {
		t.Error("the diagnostic log holds the token in the path")
	}
}
