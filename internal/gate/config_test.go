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

const minimal = "github: {repositories: [o/r], issuer: https://example.com/i}\nuser: yagihash\nreviewer: yagihash-cage-reviewer[bot]\n"

func TestLoadConfigDefaults(t *testing.T) {
	c, err := LoadConfig(writeConfig(t, minimal+"policy: policy/gate.rego\n"))
	if err != nil {
		t.Fatal(err)
	}
	if c.App != "yagihash-cage-gate" || c.TokenPolicy != "cage-gate" || c.CI.Check != "ci-ok" || c.CI.App != "github-actions" || c.IntervalDuration() != 30*time.Second {
		t.Errorf("defaults = %+v", c)
	}
	if !filepath.IsAbs(c.Policy) || !strings.HasSuffix(c.Policy, "policy/gate.rego") {
		t.Errorf("policy = %s", c.Policy)
	}
}

func TestLoadConfigRefuses(t *testing.T) {
	for name, body := range map[string]string{
		"no repositories":    "github: {issuer: https://example.com/i}\nuser: u\nreviewer: r[bot]\n",
		"no issuer":          "github: {repositories: [o/r]}\nuser: u\nreviewer: r[bot]\n",
		"a bot as the user":  "github: {repositories: [o/r], issuer: https://example.com/i}\nuser: x[bot]\nreviewer: r[bot]\n",
		"a person reviewing": "github: {repositories: [o/r], issuer: https://example.com/i}\nuser: u\nreviewer: someone\n",
		"too short a round":  minimal + "interval: 1s\n",
		"an unknown field":   minimal + "merge: yes\n",
	} {
		if _, err := LoadConfig(writeConfig(t, body)); err == nil {
			t.Errorf("%s: taken", name)
		}
	}
}
