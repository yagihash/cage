package cli

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

func TestLoggerRedactsCredentials(t *testing.T) {
	var buf bytes.Buffer
	l := newLogger(&buf)
	token := "ghs_" + strings.Repeat("a", 36)
	type cfg struct {
		Name   string
		Secret string `masq:"secret"`
	}
	l.Warn("upstream request failed",
		"error", errors.New("Get https://api.github.com/?access_token="+token+": EOF"),
		"header", "Bearer abcdefghijklmnopqrstuvwxyz",
		"config", cfg{Name: "rivus", Secret: "hunter2-hunter2"},
		"target", "api.github.com:443",
	)
	out := buf.String()
	for _, leaked := range []string{token, "abcdefghijklmnopqrstuvwxyz", "hunter2"} {
		if strings.Contains(out, leaked) {
			t.Errorf("log leaks %q: %s", leaked, out)
		}
	}
	for _, kept := range []string{"api.github.com:443", "rivus", "upstream request failed"} {
		if !strings.Contains(out, kept) {
			t.Errorf("log lost %q: %s", kept, out)
		}
	}
}

func TestLineLog(t *testing.T) {
	var out bytes.Buffer
	l := newLineLog(newLogger(&out).With("component", "developer", "task", "t1"))
	// Lines come in pieces; \r\n ends one; what has no newline waits for Close.
	for _, p := range []string{"Error: claude ", "not found in PATH\nsecond\r\n", "token ghp_" + strings.Repeat("a", 36) + "\n", "last"} {
		if n, err := l.Write([]byte(p)); err != nil || n != len(p) {
			t.Fatalf("Write(%q) = %d, %v", p, n, err)
		}
	}
	if strings.Contains(out.String(), "last") {
		t.Errorf("a line without its newline was logged early: %q", out.String())
	}
	l.Close()
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	want := []string{`msg="Error: claude not found in PATH" component=developer task=t1`, "msg=second component=developer task=t1", "msg=[REDACTED]", "msg=last component=developer task=t1"}
	if len(lines) != len(want) {
		t.Fatalf("lines = %q", lines)
	}
	for i, w := range want {
		if !strings.HasPrefix(lines[i], "time=") || !strings.Contains(lines[i], w) {
			t.Errorf("line %d = %q, want it to contain %q", i, lines[i], w)
		}
	}
	if strings.Contains(out.String(), "ghp_") {
		t.Errorf("a credential was logged: %q", out.String())
	}
	// A line longer than the limit is logged in parts, none of them longer.
	out.Reset()
	l.Write([]byte(strings.Repeat("x", maxLogLine*2+5) + "\n"))
	if n := strings.Count(out.String(), "\n"); n != 3 {
		t.Errorf("a long line made %d records", n)
	}
	// A credential across the limit is not cut: the line is cut at the
	// space before it, so the record that holds it redacts it.
	out.Reset()
	tok := "ghp_" + strings.Repeat("b", 36)
	l.Write([]byte(strings.Repeat("y", maxLogLine-10) + " " + tok + " tail\n"))
	if strings.Contains(out.String(), "ghp_") || !strings.Contains(out.String(), "REDACTED") {
		t.Errorf("a credential across the cut: %q", out.String()[len(out.String())-200:])
	}
}
