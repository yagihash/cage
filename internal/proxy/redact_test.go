package proxy

import (
	"strings"
	"testing"
)

func TestRedactorString(t *testing.T) {
	r := &Redactor{}
	for in, want := range map[string]string{
		"/bot/" + testToken + "/send":                         "/bot/[REDACTED]/send",
		"/x/github_pat_" + strings.Repeat("x", 30):            "/x/[REDACTED]",
		"key sk-ant-api03-" + strings.Repeat("y", 30):         "key [REDACTED]",
		"ya29." + strings.Repeat("z", 30):                     "[REDACTED]",
		"AKIA" + strings.Repeat("Q", 16):                      "[REDACTED]", // built at run time, so secret scanners do not flag the test
		"jwt eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTYifQ.sig": "jwt [REDACTED]",
		"/repos/o/r/pulls":                                    "/repos/o/r/pulls",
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
