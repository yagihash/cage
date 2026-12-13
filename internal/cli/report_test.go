package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yagihash/cage/internal/state"
)

func TestReportMessageLeavesOutEndedTasks(t *testing.T) {
	msg, err := reportMessage("goal one", []state.Task{
		{Name: "a", Title: "live", State: state.Running, Body: "do it"},
		{Name: "b", Title: "done", State: state.Merged},
	})
	if err != nil || !strings.Contains(msg, "goal one") || !strings.Contains(msg, `"name": "a"`) || strings.Contains(msg, `"name": "b"`) {
		t.Errorf("%v\n%s", err, msg)
	}
}

func TestReadReport(t *testing.T) {
	dir := t.TempDir()
	write := func(s string) string {
		p := filepath.Join(dir, "r.json")
		if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	a, err := readReport(write(`{"is_error":false,"structured_output":{"summary":"ok","goals":[{"goal":"g","tasks":["a"],"prs":[3]}],"off_goal":[]}}`))
	if err != nil || a.Summary != "ok" || a.Goals[0].PRs[0] != 3 {
		t.Errorf("%+v, %v", a, err)
	}
	for _, bad := range []string{`{"is_error":true}`, `{"is_error":false}`, `nope`} {
		if _, err := readReport(write(bad)); err == nil {
			t.Errorf("%s was read", bad)
		}
	}
}
