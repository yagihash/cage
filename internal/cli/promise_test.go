package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yagihash/cage/internal/state"
)

func cagePromise(t *testing.T, dir string, args ...string) (string, string, int) {
	t.Helper()
	env, out, errb := testEnv(dir)
	code := Main(context.Background(), append([]string{"cage", "promise"}, args...), env)
	return out.String(), errb.String(), code
}

func TestPromise(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	dir := writeProject(t)
	ok := func(out, e string, code int) string {
		t.Helper()
		if code != 0 {
			t.Fatalf("%d: %s", code, e)
		}
		return out
	}
	ok(cageGoal(t, dir, "add", "G1"))
	ok(cageGoal(t, dir, "add", "old"))
	ok(cageGoal(t, dir, "end", "old"))
	task := strings.TrimSpace(ok(cageTask(t, dir, "", "add", "one", "--goal", "G1", "--from", "other")))

	body := filepath.Join(t.TempDir(), "p.md")
	if err := os.WriteFile(body, []byte("after the switch,\u202e drop the old path\nand its tests\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	today := time.Now().Format(time.DateOnly)
	out, e, code := cagePromise(t, dir, "add", "--body", body, "--kind", "later", "--decided", "2026-12-20", "--goal", "G1", "--goal", "G31")
	line := "1\tlater\t2026-12-20\tG1 (open), G31 (not made, given on " + today + ")\tafter the switch,? drop the old path...\n"
	if code != 0 || out != line || strings.Count(e, "\n") != 1 || !strings.HasPrefix(e, "not made yet: G31.") {
		t.Fatalf("add: %d %q %q", code, out, e)
	}
	if out, e, code := cagePromise(t, dir, "add", "small pull requests", "--kind", "policy", "--goal", "none"); code != 0 || out != "2\tpolicy\t"+today+"\tno goal\tsmall pull requests\n" || e != "" {
		t.Errorf("add: %d %q %q", code, out, e)
	}
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{}, "usage:"},
		{[]string{"add", "--kind", "later"}, "one of them"},
		{[]string{"add", "x", "--body", body, "--kind", "later"}, "one of them"},
		{[]string{"add", "x"}, "needs --kind"},
		{[]string{"add", "x", "--kind", "rule"}, "no kind"},
		{[]string{"add", "x", "--kind", "later", "--decided", ""}, "is empty"},
		{[]string{"add", "x", "--kind", "later", "--goal", "old"}, "the goal has ended"},
		{[]string{"list", "x"}, "usage:"},
		{[]string{"show", "x"}, "not the number"},
		{[]string{"show", "9"}, "no such promise"},
		{[]string{"move", "1"}, "usage:"}, // no goal is said with none
		{[]string{"move", "1", "old"}, "the goal has ended"},
		{[]string{"move", "1", "G1", "none"}, "cannot be a goal's name"},
		{[]string{"link", "1"}, "usage:"},
		{[]string{"link", "1", "nope"}, "no such task"},
		{[]string{"unlink", "1", task}, "is not linked"},
		{[]string{"close", "1", "--reason", "x"}, "--user"},
		{[]string{"close", "1", "--user", "x"}, "--reason"},
	} {
		if _, e, code := cagePromise(t, dir, c.args...); code == 0 || !strings.Contains(e, c.want) {
			t.Errorf("%q: %d, %q, want %q", c.args, code, e, c.want)
		}
	}
	if out := ok(cagePromise(t, dir, "link", "1", task)); out != "1\t1 tasks linked\n" {
		t.Errorf("link: %q", out)
	}
	ok(cageTask(t, dir, "", "cancel", task))
	out = ok(cagePromise(t, dir, "show", "1"))
	for _, want := range []string{"kind: later\n", "decided: 2026-12-20\n", "  G1\topen\n", "  G31\tnot made, given on " + today, "  " + task + "\tcancelled\tone\n", "  and its tests\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("show lacks %q: %q", want, out)
		}
	}

	// The goal does not end while the promise goes to it.
	_, e, code = cageGoal(t, dir, "end", "G1")
	if code == 0 || !strings.Contains(e, "cage promise move NUMBER") || !strings.Contains(e, "cage promise close NUMBER") || !strings.Contains(e, "\n  "+line) || strings.Contains(e, "small pull requests") {
		t.Errorf("end: %d %q", code, e)
	}
	if out, e, code := cagePromise(t, dir, "move", "1", "none"); code != 0 || !strings.Contains(out, "\tno goal\t") || e != "" {
		t.Errorf("move: %d %q %q", code, out, e)
	}
	if out := ok(cageGoal(t, dir, "end", "G1")); out != "G1\tended\n" {
		t.Errorf("end after the move: %q", out)
	}

	ok(cagePromise(t, dir, "close", "1", "--reason", "done", "--user", "enough"))
	if out := ok(cagePromise(t, dir, "show", "1")); !strings.Contains(out, "reason:\n  done\n") || !strings.Contains(out, "  enough\n") {
		t.Errorf("show of a closed one: %q", out)
	}
	if out := ok(cagePromise(t, dir, "list")); strings.Count(out, "\n") != 1 || !strings.HasPrefix(out, "2\t") {
		t.Errorf("list: %q", out)
	}
	if out := ok(cagePromise(t, dir, "list", "--all")); strings.Count(out, "\n") != 2 || !strings.Contains(out, "\tclosed "+today+"\t") {
		t.Errorf("list --all: %q", out)
	}
	ok(cagePromise(t, dir, "move", "2", "G40"))
	var ps []state.Promise
	out = ok(cagePromise(t, dir, "list", "--all", "--json"))
	if err := json.Unmarshal([]byte(out), &ps); err != nil || len(ps) != 2 || ps[0].Closed == nil || ps[0].Tasks[0].State != state.Cancelled ||
		len(ps[1].Goals) != 1 || ps[1].Goals[0].State != state.GoalNotMade || ps[1].Goals[0].At.IsZero() {
		t.Errorf("list --json: %v, %s", err, out)
	}
}
