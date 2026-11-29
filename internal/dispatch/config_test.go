package dispatch

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeConfig(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "dispatch.yaml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLoadConfigDefaults(t *testing.T) {
	p := writeConfig(t, "agent: agent.yaml\nprompt: prompts/developer.md\nrepository: yagihash/cage\n")
	c, err := LoadConfig(p)
	if err != nil {
		t.Fatal(err)
	}
	if c.MaxDevelopers() != 2 || c.IntervalDuration() != time.Minute {
		t.Errorf("developers %d, interval %s", c.MaxDevelopers(), c.IntervalDuration())
	}
	if want := filepath.Join(filepath.Dir(p), "prompts", "developer.md"); c.Prompt != want {
		t.Errorf("Prompt = %s, want %s", c.Prompt, want)
	}
}

func TestLoadConfigZeroDevelopersIsAPause(t *testing.T) {
	c, err := LoadConfig(writeConfig(t, "agent: a.yaml\nprompt: p.md\nrepository: o/r\ndevelopers: 0\n"))
	if err != nil || c.MaxDevelopers() != 0 {
		t.Errorf("developers: 0 gave %v, %v", c.MaxDevelopers(), err)
	}
}

func TestLoadConfigRefuses(t *testing.T) {
	for name, tc := range map[string]struct{ body, want string }{
		"no repository":      {"agent: a.yaml\nprompt: p.md\n", "repository"},
		"bad repository":     {"agent: a.yaml\nprompt: p.md\nrepository: -x/y z\n", "owner/name"},
		"no agent":           {"prompt: p.md\nrepository: o/r\n", "agent is required"},
		"no prompt":          {"agent: a.yaml\nrepository: o/r\n", "prompt is required"},
		"negative":           {"agent: a.yaml\nprompt: p.md\nrepository: o/r\ndevelopers: -1\n", "developers"},
		"short interval":     {"agent: a.yaml\nprompt: p.md\nrepository: o/r\ninterval: 1s\n", "interval"},
		"an unknown setting": {"agent: a.yaml\nprompt: p.md\nrepository: o/r\ndaily_limit: 3\n", "daily_limit"},
	} {
		if _, err := LoadConfig(writeConfig(t, tc.body)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want %q", name, err, tc.want)
		}
	}
}
