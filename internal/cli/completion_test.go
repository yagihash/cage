package cli

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
)

func complete(t *testing.T, dir string, words ...string) string {
	t.Helper()
	env, out, _ := testEnv(dir)
	if code := Main(context.Background(), append([]string{"cage", completeCommand}, words...), env); code != 0 {
		t.Fatalf("__complete %q: code %d", words, code)
	}
	return strings.TrimSpace(out.String())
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
		{[]string{"task", "list", "--kind", ""}, "dev\nreview"},
		{[]string{"project", "check", "--j"}, "--json"},
		{[]string{"review", "follow-ups", "--state", "c"}, "closed"},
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
	// Every command with subcommands is in subcommands, as its help names them.
	for cmd, subs := range subcommands {
		if _, ok := commands[cmd]; !ok {
			t.Errorf("subcommands has %s, which is not a command", cmd)
		}
		for _, s := range subs {
			if got := complete(t, dir, cmd, s); got != s {
				t.Errorf("%s %s: %q", cmd, s, got)
			}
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
