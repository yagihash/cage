package gate

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeConfig(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "gate.yaml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

const minimal = "github: {repositories: [o/r], issuer: https://example.com/i}\nuser: yagihash\nreviewer: yagihash-cage-reviewer\napp: yagihash-cage-gate\n"

func TestLoadConfigDefaults(t *testing.T) {
	c, err := LoadConfig(writeConfig(t, minimal+"policy: policy/gate.rego\n"))
	if err != nil {
		t.Fatal(err)
	}
	if c.App != "yagihash-cage-gate" || c.TokenPolicy != "cage-gate" || c.CI.Check != "ci-ok" || c.CI.App != "github-actions" || c.IntervalDuration() != time.Minute {
		t.Errorf("defaults = %+v", c)
	}
	if !filepath.IsAbs(c.Policy) || !strings.HasSuffix(c.Policy, "policy/gate.rego") {
		t.Errorf("policy = %s", c.Policy)
	}
}

func TestLoadConfigRefuses(t *testing.T) {
	for name, body := range map[string]string{
		"no repositories":     "github: {issuer: https://example.com/i}\nuser: u\nreviewer: r\napp: g\n",
		"no issuer":           "github: {repositories: [o/r]}\nuser: u\nreviewer: r\napp: g\n",
		"a bot as the user":   "github: {repositories: [o/r], issuer: https://example.com/i}\nuser: x[bot]\nreviewer: r\napp: g\n",
		"reviewer with [bot]": "github: {repositories: [o/r], issuer: https://example.com/i}\nuser: u\nreviewer: r[bot]\napp: g\n",
		"a capital slug":      "github: {repositories: [o/r], issuer: https://example.com/i}\nuser: U\nreviewer: r\napp: G\n",
		"no app":              "github: {repositories: [o/r], issuer: https://example.com/i}\nuser: u\nreviewer: r\n",
		"too short a round":   minimal + "interval: 1s\n",
		"an unknown field":    minimal + "merge: yes\n",
		"stops without tasks": minimal + "stops: [{name: a, command: [true], on_main: true}]\n",
		"a stop with no when": minimal + "tasks: a.yaml\nstops: [{name: a, command: [true]}]\n",
	} {
		if _, err := LoadConfig(writeConfig(t, body)); err == nil {
			t.Errorf("%s: taken", name)
		}
	}
}
