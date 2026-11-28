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
