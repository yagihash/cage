package cli

import (
	"context"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func complete(t *testing.T, dir string, words ...string) string {
	t.Helper()
	got, _ := completeCode(t, dir, words...)
	return got
}

func completeCode(t *testing.T, dir string, words ...string) (string, int) {
	t.Helper()
	env, out, _ := testEnv(dir)
	code := Main(context.Background(), append([]string{"cage", completeCommand}, words...), env)
	if got := strings.TrimSpace(out.String()); got == "" || code == 0 {
		return got, code
	}
	t.Fatalf("__complete %q: code %d with an answer", words, code)
	return "", 0
}

// With nothing to offer, the exit status tells a file name's place from one
// where nothing goes.
func TestCompleteFiles(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	dir := writeProject(t)
	for _, c := range []struct {
		words []string
		code  int
	}{
		{[]string{"task", "add", "--body", ""}, 0},
		{[]string{"task", "cancel", "--config", ""}, 0},
		{[]string{"gate", "--config", ""}, 0},
		{[]string{"skill", "check", ""}, 0},
		{[]string{"pr", "approve", "1", "abcdef0", ""}, 0},
		{[]string{"agent", "run", "--", ""}, 0},
		{[]string{"task", "retry", ""}, 1},
		{[]string{"task", "show", "x", ""}, 1},
		{[]string{"review", "retry", ""}, 1},
		{[]string{"agent", "run", "--review", ""}, 1},
		{[]string{"nosuch"}, 1},
	} {
		if got, code := completeCode(t, dir, c.words...); got != "" || code != c.code {
			t.Errorf("%q: %q, code %d, want %d", c.words, got, code, c.code)
		}
	}
}

func TestComplete(t *testing.T) {
	dir := t.TempDir()
	for _, c := range []struct {
		words []string
		want  string
	}{
		{[]string{"ta"}, "task"},
		{[]string{"task", "sh"}, "show"},
		{[]string{"task", "add", "--b"}, "--before\n--body"},
		{[]string{"project", "check", "--j"}, "--json"},
		{[]string{"review", "follow-ups", "--state", "c"}, "closed"},
		{[]string{"promise", "add", "--kind", ""}, "later\npolicy"},
		// A file name: the shell completes it.
		{[]string{"task", "add", "--body", ""}, ""},
		{[]string{"nosuch", "--"}, ""},
	} {
		if got := complete(t, dir, c.words...); got != c.want {
			t.Errorf("%q: %q, want %q", c.words, got, c.want)
		}
	}
	// Every command is offered, and __complete is not.
	all := complete(t, dir, "")
	for name := range commands {
		if !strings.Contains("\n"+all+"\n", "\n"+name+"\n") {
			t.Errorf("%s is not offered: %q", name, all)
		}
	}
	if strings.Contains(all, completeCommand) {
		t.Errorf("%s is offered", completeCommand)
	}
}

// The subcommands offered are those in the usage lines of each command's
// help: one added to a command and not to subcommands fails here.
func TestCompleteSubcommands(t *testing.T) {
	dir := t.TempDir()
	for cmd := range subcommands {
		if _, ok := commands[cmd]; !ok {
			t.Errorf("subcommands has %s, which is not a command", cmd)
		}
	}
	for cmd := range commands {
		env, _, help := testEnv(dir)
		Main(context.Background(), []string{"cage", cmd, "-h"}, env)
		usage := regexp.MustCompile(`(?:usage: |\| |\n +)cage ` + cmd + ` ([a-z-]+(?:\|[a-z-]+)*)`)
		var want []string
		for _, m := range usage.FindAllStringSubmatch(help.String(), -1) {
			for _, sub := range strings.Split(m[1], "|") {
				if !strings.HasPrefix(sub, "-") && !slices.Contains(want, sub) {
					want = append(want, sub)
				}
			}
		}
		slices.Sort(want)
		if got := complete(t, dir, cmd, ""); got != strings.Join(want, "\n") {
			t.Errorf("%s: offered %q, its help has %q", cmd, got, want)
		}
	}
}

// The task names come from the project's store.
func TestCompleteTaskNames(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	dir := writeProject(t)
	if _, e, code := cageTask(t, dir, "", "add", "one"); code != 0 {
		t.Fatal(e)
	}
	if got := complete(t, dir, "task", "show", ""); !strings.HasPrefix(got, "00001-") {
		t.Errorf("task show: %q", got)
	}
	if got := complete(t, dir, "task", "move", "x", "--before", ""); !strings.HasPrefix(got, "00001-") {
		t.Errorf("--before: %q", got)
	}
}

// A task is offered where its state lets the command take it, after flags
// too, and once.
func TestCompleteTaskStates(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	dir := writeProject(t)
	add := func(title string) string {
		out, e, code := cageTask(t, dir, "", "add", title)
		if code != 0 {
			t.Fatal(e)
		}
		return strings.TrimSpace(out)
	}
	ended, open := add("one"), add("two")
	if _, e, code := cageTask(t, dir, "", "cancel", ended); code != 0 {
		t.Fatal(e)
	}
	both := ended + "\n" + open
	for _, c := range []struct {
		words []string
		want  string
	}{
		{[]string{"task", "show", ""}, both},
		{[]string{"task", "show", "--json", ""}, both},
		{[]string{"task", "show", open, ""}, ""},
		{[]string{"task", "cancel", ""}, open},
		{[]string{"task", "cancel", "--force", ""}, open},
		{[]string{"task", "cancel", open, "--force", ""}, ""},
		{[]string{"task", "revise", "--title", ""}, ""},
		{[]string{"task", "revise", "--title", "new title", ""}, open},
		{[]string{"task", "revise", "--title=new", ""}, open},
		{[]string{"task", "revise", "--title", "=", "new", ""}, open}, // bash 4 and later
		{[]string{"task", "revise", open, "--before", "="}, open},
		{[]string{"task", "revise", open, "--before", "=", "0"}, open},
		{[]string{"task", "add", "x", "--depends-on", ""}, open},
		{[]string{"task", "depend", open, "--remove", ""}, both},
		{[]string{"task", "retry", ""}, ""}, // none is in review_stuck
		{[]string{"remind", "add", "x", "--when-ended", ""}, open},
		{[]string{"promise", "link", "1", ""}, both},
		{[]string{"task", "note", ""}, ""}, // none has started
		{[]string{"agent", "clean", "--task", ""}, both},
		{[]string{"agent", "run", "--task", ""}, both + "\nnew"},
		{[]string{"agent", "run", "--", ""}, ""},
	} {
		if got := complete(t, dir, c.words...); got != c.want {
			t.Errorf("%q: %q, want %q", c.words, got, c.want)
		}
	}
}

// cage review retry is offered the pull requests cage review gave up on,
// and cage agent run --review the names of the open reviews.
func TestCompleteReviews(t *testing.T) {
	dir := agentFixture(t, "/nonexistent/claude")
	s, err := openStore(loadTaskConfig(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	a, _ := s.Reviews().Add(ctx, "o/r", 1)
	b, _ := s.Reviews().Add(ctx, "o/r", 2)
	if err := s.Reviews().SetGaveUp(ctx, b.Name, sha); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if got := complete(t, dir, "review", "retry", ""); got != "o/r#2" {
		t.Errorf("review retry: %q", got)
	}
	// --config names another directory's project.
	for _, conf := range [][]string{{"--config", dir + "/agent.yaml"}, {"--config=" + dir + "/agent.yaml"}} {
		words := append(append([]string{"review", "retry"}, conf...), "")
		if got := complete(t, t.TempDir(), words...); got != "o/r#2" {
			t.Errorf("%q: %q", words, got)
		}
	}
	if got, want := complete(t, dir, "agent", "run", "--role", "review", "--review", ""), a.Name+"\n"+b.Name; got != want {
		t.Errorf("--review: %q, want %q", got, want)
	}
}

// The scripts parse in their shells.
func TestCompletionScripts(t *testing.T) {
	for _, sh := range []string{"bash", "zsh", "fish"} {
		env, out, _ := testEnv(t.TempDir())
		if code := Main(context.Background(), []string{"cage", "completion", sh}, env); code != 0 || !strings.Contains(out.String(), completeCommand) {
			t.Fatalf("%s: code %d, %q", sh, code, out.String())
		}
		path, err := exec.LookPath(sh)
		if err != nil {
			continue
		}
		f := t.TempDir() + "/script"
		os.WriteFile(f, out.Bytes(), 0o644)
		if b, err := exec.Command(path, "-n", f).CombinedOutput(); err != nil {
			t.Errorf("%s -n: %v %s", sh, err, b)
		}
	}
	env, _, _ := testEnv(t.TempDir())
	if code := Main(context.Background(), []string{"cage", "completion", "tcsh"}, env); code == 0 {
		t.Error("tcsh: code 0")
	}
}
