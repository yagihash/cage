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
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/open-policy-agent/opa/v1/ast"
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

func TestNormalizePath(t *testing.T) {
	for in, want := range map[string]string{
		"/repos/o/r/pulls":           "/repos/o/r/pulls",
		"":                           "/",
		"/dir/":                      "/dir/",
		"/allowed/../secret":         "/secret",
		"/allowed/./x":               "/allowed/x",
		"/o/r.git//git-receive-pack": "/o/r.git/git-receive-pack",
		"/a%2Fb":                     "/a/b",
		"/allowed/%2e%2e/secret":     "/secret",
		"/allowed%2F..%2Fsecret":     "/secret",
		"/@scope%2fname":             "/@scope/name",
		"/../../etc":                 "/etc",
		"/bad%zzescape":              "/bad%zzescape",
	} {
		if got := normalizePath(in); got != want {
			t.Errorf("normalizePath(%q) = %q, want %q", in, got, want)
		}
	}
}

// sendRaw sends a GET with path exactly as written through a tunnel to upstream, and returns the status.
func sendRaw(t *testing.T, f *fixture, upstream *httptest.Server, path string) int {
	t.Helper()
	pool := x509.NewCertPool()
	pool.AddCert(f.ca.Cert)
	host, _, _ := net.SplitHostPort(upstream.Listener.Addr().String())
	tc := tls.Client(f.connect(t, upstream.Listener.Addr().String()), &tls.Config{ServerName: host, RootCAs: pool})
	fmt.Fprintf(tc, "GET %s HTTP/1.1\r\nHost: %s\r\nConnection: close\r\n\r\n", path, upstream.Listener.Addr())
	resp, err := http.ReadResponse(bufio.NewReader(tc), nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func TestPolicySeesRawAndNormalizedPaths(t *testing.T) {
	var reached []string
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached = append(reached, r.URL.EscapedPath())
	}))
	defer upstream.Close()
	start := func(rule string) *fixture {
		return startProxyWith(t, upstream, Config{
			AllowInternal: []string{upstream.Listener.Addr().String()},
			Policy:        &PolicyConfig{Dir: writePolicy(t, map[string]string{"p.rego": "package cage.proxy\n" + rule})},
		})
	}

	// A rule on both forms: the prefix must hold as sent and as upstream may resolve it.
	both := start(`allow if {
	startswith(input.path, "/allowed")
	startswith(input.normalized_path, "/allowed")
}
`)
	for path, want := range map[string]int{
		"/allowed/x":             http.StatusOK,
		"/allowed/../secret":     http.StatusForbidden,
		"/allowed%2F..%2Fsecret": http.StatusForbidden,
	} {
		if got := sendRaw(t, both, upstream, path); got != want {
			t.Errorf("both forms, %s: %d, want %d", path, got, want)
		}
	}

	// A rule on the raw path only: the policy author chose to trust upstream not to resolve it.
	raw := start(`allow if startswith(input.path, "/allowed")
`)
	if got := sendRaw(t, raw, upstream, "/allowed/../secret"); got != http.StatusOK {
		t.Errorf("raw only, /allowed/../secret: %d, want 200", got)
	}

	// The proxy relays a path as sent: an encoded slash (npm scoped packages) reaches upstream unchanged.
	anyPath := start(`allow if true
`)
	reached = nil
	if got := sendRaw(t, anyPath, upstream, "/@scope%2fname"); got != http.StatusOK {
		t.Errorf("encoded slash: %d, want 200", got)
	}
	if len(reached) != 1 || !strings.EqualFold(reached[0], "/@scope%2fname") {
		t.Errorf("upstream got %v, want the path as sent", reached)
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

func TestPolicyMistakesFailClosed(t *testing.T) {
	in := PolicyInput{Scheme: "https", Host: "api.github.com", Port: 443, Method: "GET", Path: "/", NormalizedPath: "/",
		Query: map[string][]string{"n": {"abc"}}}
	for name, tt := range map[string]struct{ src, reason string }{
		// A failing built-in in a deny rule must refuse, not make the rule quietly not match.
		"failing built-in": {`allow if true
deny contains "too big" if to_number(input.query.n[0]) > 10
`, "the policy failed"},
		// {} is an empty object in Rego, not an empty set.
		"deny as an object": {`allow if true
default deny := {}
`, "deny must be a set of strings or a boolean"},
		"deny with a number": {`allow if true
deny contains 1 if true
`, "deny must be a set of strings"},
		"allow as a set": {`allow contains input.host if true
`, "allow must be a boolean"},
	} {
		t.Run(name, func(t *testing.T) {
			p := loadTestPolicy(t, PolicyConfig{Dir: writePolicy(t, map[string]string{"p.rego": "package cage.proxy\n" + tt.src}), Default: DefaultAllow})
			if d := p.Decide(context.Background(), in); d.Allowed || !strings.Contains(d.Reason, tt.reason) {
				t.Errorf("%+v, want refused with %q", d, tt.reason)
			}
		})
	}
}

func TestPolicyCannotReachOut(t *testing.T) {
	for _, call := range []string{
		`http.send({"method": "get", "url": "http://169.254.169.254/"}).status_code == 200`,
		`count(net.lookup_ip_addr("example.com")) > 0`,
		`opa.runtime().env.HOME != ""`,
		`crypto.x509.parse_and_verify_certificates("x")[0]`, // not side-effectful, but not on the allowlist
	} {
		dir := writePolicy(t, map[string]string{"p.rego": "package cage.proxy\nallow if " + call + "\n"})
		if _, err := LoadPolicy(context.Background(), PolicyConfig{Dir: dir}); err == nil {
			t.Errorf("a policy calling %s was loaded", call)
		}
	}
}

func TestPolicyReasonsDoNotCarryTheQuery(t *testing.T) {
	dir := writePolicy(t, map[string]string{"p.rego": `package cage.proxy
deny contains sprintf("blocked %v", [input.query])
deny contains concat("", ["x" | some i in numbers.range(1, 400)])
`})
	p := loadTestPolicy(t, PolicyConfig{Dir: dir})
	d := p.Decide(context.Background(), PolicyInput{Scheme: "https", Host: "h", Port: 443, Method: "GET", Path: "/", NormalizedPath: "/",
		Query: map[string][]string{"token": {"abcd1234"}}})
	if d.Allowed || strings.Contains(d.Reason, "abcd1234") {
		t.Errorf("the reason carries the query: %q", d.Reason)
	}
	if len(d.Reason) > maxReasonLength+len("denied by the policy: ...") {
		t.Errorf("the reason is %d bytes long", len(d.Reason))
	}
}

func TestLoadPolicyFromADirectoryWithGlobCharacters(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "policy[v2]*")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "p.rego"), []byte("package cage.proxy\nallow if true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadPolicy(context.Background(), PolicyConfig{Dir: dir}); err != nil {
		t.Errorf("a directory named with glob characters did not load: %v", err)
	}
}

func TestAllowedBuiltinsExist(t *testing.T) {
	// A name that OPA renamed or dropped would silently shrink the allowlist.
	known := map[string]bool{}
	for _, b := range ast.CapabilitiesForThisVersion().Builtins {
		known[b.Name] = true
	}
	for name := range allowedBuiltins {
		if !known[name] {
			t.Errorf("allowed built-in %q is not a built-in of this OPA", name)
		}
	}
	// What the example and common rules use must keep working.
	dir := writePolicy(t, map[string]string{"p.rego": `package cage.proxy
allow if {
	input.host in {"api.github.com"}
	startswith(input.path, "/repos/")
	net.cidr_contains("10.0.0.0/8", "10.1.2.3")
	to_number("443") == input.port
	print("checked", input.host)
}
deny contains sprintf("no %s", [input.method]) if input.method == "DELETE"
`})
	p := loadTestPolicy(t, PolicyConfig{Dir: dir})
	if d := p.Decide(context.Background(), PolicyInput{Scheme: "https", Host: "api.github.com", Port: 443, Method: "GET", Path: "/repos/o/r", NormalizedPath: "/repos/o/r", Query: map[string][]string{}}); !d.Allowed {
		t.Errorf("a policy using allowed built-ins refused: %+v", d)
	}
}

func TestPolicyErrorsDoNotCarryTheQuery(t *testing.T) {
	dir := writePolicy(t, map[string]string{"p.rego": `package cage.proxy
allow if true
deny contains "bad" if to_number(input.query.id[0]) > 5
`})
	p := loadTestPolicy(t, PolicyConfig{Dir: dir})
	d := p.Decide(context.Background(), PolicyInput{Scheme: "https", Host: "h", Port: 443, Method: "GET", Path: "/", NormalizedPath: "/",
		Query: map[string][]string{"id": {"plainsecretvalue123"}}, RawQuery: "id=plainsecretvalue123"})
	if d.Allowed || !strings.Contains(d.Reason, "the policy failed") || strings.Contains(d.Reason, "plainsecretvalue123") {
		t.Errorf("reason = %q", d.Reason)
	}
}

func TestPolicySeesTheRawQuery(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "https://example.com/x?x=1;admin=1", nil)
	in, err := newPolicyInput(r, "https", "example.com:443")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := in.Query["admin"]; ok {
		t.Fatal("the parsed query kept a pair with a ';' separator; the test no longer shows the loss")
	}
	if in.RawQuery != "x=1;admin=1" {
		t.Errorf("raw_query = %q", in.RawQuery)
	}
	dir := writePolicy(t, map[string]string{"p.rego": `package cage.proxy
allow if true
deny contains "no admin" if input.query.admin
deny contains "no admin" if regex.match("(^|[;&])admin=", input.raw_query)
`})
	if d := loadTestPolicy(t, PolicyConfig{Dir: dir}).Decide(context.Background(), in); d.Allowed {
		t.Error("a deny rule on the raw query did not refuse ?x=1;admin=1")
	}
}

func TestSanitizeReasonRedactsBeforeCutting(t *testing.T) {
	token := "ghp_" + strings.Repeat("Z9", 18)
	reason := strings.Repeat("あ", 80) + token // the token starts near the cut
	got := sanitizeReason(reason, PolicyInput{})
	if strings.Contains(got, "ghp_") {
		t.Errorf("a credential cut by the length limit was kept: %q", got)
	}
	if !utf8.ValidString(got) {
		t.Errorf("the cut split a character: %q", got)
	}
	if len(got) > maxReasonLength+len("...") {
		t.Errorf("reason is %d bytes", len(got))
	}
}

func TestPolicyCannotReadTheClock(t *testing.T) {
	dir := writePolicy(t, map[string]string{"p.rego": "package cage.proxy\nallow if time.clock(time.now_ns())[0] < 18\n"})
	if _, err := LoadPolicy(context.Background(), PolicyConfig{Dir: dir}); err == nil {
		t.Error("a policy reading the clock was loaded")
	}
}
