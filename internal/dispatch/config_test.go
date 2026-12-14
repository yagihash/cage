package dispatch

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yagihash/cage/internal/gate"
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
	p := writeConfig(t, "agent: agent.yaml\nprompt: prompts/developer.md\nrepository: yagihash/cage\nreviewer: yagihash-cage-reviewer\nuser: yagihash\n")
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
	// With no ci and ci_workflow, the CI is the gate's defaults.
	if c.CI.Check != gate.DefaultCICheck || c.CI.App != gate.DefaultCIApp || c.CIWorkflowPath() != gate.DefaultCIWorkflow {
		t.Errorf("CI = %+v, workflow %q", c.CI, c.CIWorkflowPath())
	}
}

// The CI that dispatch.yaml names is the one used: the check, its App and
// the workflow that makes it.
func TestLoadConfigCI(t *testing.T) {
	c, err := LoadConfig(writeConfig(t, base+"ci: {check: test-ok, app: buildkite}\nci_workflow: .github/workflows/test.yml\n"))
	if err != nil {
		t.Fatal(err)
	}
	if c.CI.Check != "test-ok" || c.CI.App != "buildkite" || c.CIWorkflowPath() != ".github/workflows/test.yml" {
		t.Errorf("CI = %+v, workflow %q", c.CI, c.CIWorkflowPath())
	}
	// One of the two left out takes its default.
	c, err = LoadConfig(writeConfig(t, base+"ci: {check: test-ok}\n"))
	if err != nil || c.CI.Check != "test-ok" || c.CI.App != gate.DefaultCIApp {
		t.Errorf("CI = %+v, %v", c.CI, err)
	}
}

func TestLoadConfigZeroDevelopersIsAPause(t *testing.T) {
	c, err := LoadConfig(writeConfig(t, "agent: a.yaml\nprompt: p.md\nrepository: o/r\nreviewer: yagihash-cage-reviewer\nuser: yagihash\ndevelopers: 0\n"))
	if err != nil || c.MaxDevelopers() != 0 {
		t.Errorf("developers: 0 gave %v, %v", c.MaxDevelopers(), err)
	}
}

const base = "agent: a.yaml\nprompt: p.md\nrepository: o/r\nreviewer: yagihash-cage-reviewer\nuser: yagihash\n"

func TestLoadConfigRefuses(t *testing.T) {
	for name, tc := range map[string]struct{ body, want string }{
		"no repository":          {"agent: a.yaml\nprompt: p.md\nreviewer: yagihash-cage-reviewer\nuser: yagihash\n", "repository"},
		"reviewer with [bot]":    {"agent: a.yaml\nprompt: p.md\nrepository: o/r\nreviewer: r[bot]\nuser: u\n", "without [bot]"},
		"no user":                {"agent: a.yaml\nprompt: p.md\nrepository: o/r\nreviewer: r\n", "user"},
		"bad repository":         {"agent: a.yaml\nprompt: p.md\nrepository: -x/y z\nreviewer: yagihash-cage-reviewer\nuser: yagihash\n", "owner/name"},
		"no agent":               {"prompt: p.md\nrepository: o/r\nreviewer: yagihash-cage-reviewer\nuser: yagihash\n", "agent is required"},
		"no prompt":              {"agent: a.yaml\nrepository: o/r\nreviewer: yagihash-cage-reviewer\nuser: yagihash\n", "prompt is required"},
		"planner alone":          {"agent: a.yaml\nprompt: p.md\nrepository: o/r\nreviewer: yagihash-cage-reviewer\nuser: yagihash\nplanner: pl.yaml\n", "go together"},
		"negative":               {"agent: a.yaml\nprompt: p.md\nrepository: o/r\nreviewer: yagihash-cage-reviewer\nuser: yagihash\ndevelopers: -1\n", "developers"},
		"short interval":         {"agent: a.yaml\nprompt: p.md\nrepository: o/r\nreviewer: yagihash-cage-reviewer\nuser: yagihash\ninterval: 1s\n", "interval"},
		"report alone":           {base + "report: {interval: 1h, repository: o/r, title: t, author: \"a[bot]\", token_policy: p}\n", "report needs the planner"},
		"report too often":       {base + "planner: pl.yaml\nplanner_prompt: pp.md\ngoals: g.md\nreport: {interval: 1m, repository: o/r, title: t, author: \"a[bot]\", token_policy: p}\n", "report.interval"},
		"report without a title": {base + "planner: pl.yaml\nplanner_prompt: pp.md\ngoals: g.md\nreport: {interval: 1h, repository: o/r, author: \"a[bot]\", token_policy: p}\n", "report needs"},
		"a bad ci_workflow":      {base + "ci_workflow: \".github/workflows/{ci\"\n", "ci_workflow"},
		"an unknown setting":     {"agent: a.yaml\nprompt: p.md\nrepository: o/r\nreviewer: yagihash-cage-reviewer\nuser: yagihash\ndaily_limit: 3\n", "daily_limit"},
	} {
		if _, err := LoadConfig(writeConfig(t, tc.body)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want %q", name, err, tc.want)
		}
	}
}
