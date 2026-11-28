package proxy

import (
	"net/http"
	"strings"
	"testing"
)

func TestRedactorString(t *testing.T) {
	r := &Redactor{}
	for in, want := range map[string]string{
		"token " + testToken + " end":                                  "token [REDACTED] end",
		"github_pat_" + strings.Repeat("x", 30):                        "[REDACTED]",
		"key sk-ant-api03-" + strings.Repeat("y", 30):                  "key [REDACTED]",
		"ya29." + strings.Repeat("z", 30):                              "[REDACTED]",
		"AKIA" + strings.Repeat("Q", 16):                               "[REDACTED]", // built at run time, so secret scanners do not flag the test
		"jwt eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTYifQ.sig":          "jwt [REDACTED]",
		"-----BEGIN PRIVATE KEY-----\nMIIE\n-----END PRIVATE KEY-----": "[REDACTED]",
		"nothing secret here":                                          "nothing secret here",
	} {
		if got := r.String(in); got != want {
			t.Errorf("String(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRedactorAddSecret(t *testing.T) {
	r := &Redactor{}
	r.AddSecret("injected-token-value")
	r.AddSecret("short") // ignored: would blank out unrelated text
	if got := r.String("x injected-token-value y short"); got != "x [REDACTED] y short" {
		t.Errorf("got %q", got)
	}
}

func TestRedactorHeader(t *testing.T) {
	r := &Redactor{}
	got := r.Header(http.Header{
		"Authorization":       {"token abc123abc123"},
		"Proxy-Authorization": {"Basic dXNlcjpwYXNz"},
		"Cookie":              {"a=b; c=d"},
		"X-Api-Key":           {"plainkey"},
		"Dd-Api-Key":          {"pub0123456789abcdef"},
		"X-Session-Id":        {"sess-1"},
		"Accept":              {"application/json"},
		"Keep-Alive":          {"timeout=5"},
		"X-Debug":             {"carries " + testToken},
	})
	for name, want := range map[string]string{
		"Authorization":       "token [REDACTED]",
		"Proxy-Authorization": "Basic [REDACTED]",
		"Cookie":              "[REDACTED]",
		"X-Api-Key":           "[REDACTED]",
		"Dd-Api-Key":          "[REDACTED]",
		"X-Session-Id":        "[REDACTED]",
		"Accept":              "application/json",
		"Keep-Alive":          "timeout=5",
		"X-Debug":             "carries [REDACTED]",
	} {
		if v := got[name]; len(v) != 1 || v[0] != want {
			t.Errorf("%s = %v, want %q", name, v, want)
		}
	}
}

func TestRedactorQuery(t *testing.T) {
	r := &Redactor{}
	got := r.Query("q=" + testToken + "&page=2&Token=abc")
	for _, want := range []string{"page=2", "q=[REDACTED]", "Token=[REDACTED]"} {
		if !strings.Contains(got, want) {
			t.Errorf("Query = %q, want it to contain %q", got, want)
		}
	}
}

func TestTrimPartialRune(t *testing.T) {
	b := []byte("aあ")
	for cut, want := range map[int]string{4: "aあ", 3: "a", 2: "a", 1: "a"} {
		if got := string(trimPartialRune(b[:cut])); got != want {
			t.Errorf("trimPartialRune(%q) = %q, want %q", b[:cut], got, want)
		}
	}
}

func TestRedactorTruncated(t *testing.T) {
	r := &Redactor{}
	r.AddSecret("registered-secret-value")
	for name, tt := range map[string]struct{ in, want string }{
		"token cut by the limit":  {`{"auth":"` + testToken[:20], `{"auth":"[REDACTED]`},
		"key cut by the limit":    {"key: -----BEGIN PRIVATE KEY-----\nMIIEvQIBADANBgkqhkiG9w0", "key: [REDACTED]"},
		"jwt cut by the limit":    {"jwt eyJhbGciOiJIUzI1", "jwt [REDACTED]"},
		"registered secret cut":   {"x registered-sec", "x [REDACTED]"},
		"whole token still found": {"a " + testToken + " b", "a [REDACTED] b"},
		"nothing at the cut":      {"plain text that was cut", "plain text that was cut"},
	} {
		if got := r.Truncated(tt.in); got != tt.want {
			t.Errorf("%s: Truncated(%q) = %q, want %q", name, tt.in, got, tt.want)
		}
	}
}

func TestRedactorQueryDoesNotGiveUpOnMalformed(t *testing.T) {
	r := &Redactor{}
	got := r.Query("access_token=myplainsecret123&q=100%zz&a%20b=c")
	if strings.Contains(got, "myplainsecret123") {
		t.Errorf("a malformed query leaked a secret parameter: %q", got)
	}
	if !strings.Contains(got, "q=100%zz") || !strings.Contains(got, "a%20b=c") {
		t.Errorf("the rest of the query changed: %q", got)
	}
}

func TestRedactorKeepsOnlyKnownAuthSchemes(t *testing.T) {
	r := &Redactor{}
	got := r.Header(http.Header{
		"X-Session-Token": {"9f8e7d6c5b4a39281706 v2"},
		"Authorization":   {"9f8e7d6c5b4a39281706 v2"},
		"X-Api-Key":       {"abcdef0123456789 suffix"},
	})
	for name, want := range map[string]string{
		"X-Session-Token": "[REDACTED]",
		"Authorization":   "[REDACTED]",
		"X-Api-Key":       "[REDACTED]",
	} {
		if v := got[name]; len(v) != 1 || v[0] != want {
			t.Errorf("%s = %v, want %q", name, v, want)
		}
	}
}
