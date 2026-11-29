package cli

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/yagihash/cage/internal/agent"
	"github.com/yagihash/cage/internal/task"
)

// cageTask runs cage task with args and returns the output and the code.
func cageTask(t *testing.T, dir string, stdin string, args ...string) (string, string, int) {
	t.Helper()
	env, out, errb := testEnv(dir)
	env.Stdin = strings.NewReader(stdin)
	code := Main(context.Background(), append([]string{"cage", "task"}, args...), env)
	return out.String(), errb.String(), code
}

func runAgentTask(t *testing.T, dir string, args ...string) (string, int) {
	t.Helper()
	env, _, errb := testEnv(dir)
	ghToken(&env)
	code := Main(context.Background(), append([]string{"cage", "agent", "run", "--role", "dev"}, args...), env)
	return errb.String(), code
}

func fakeClaude(t *testing.T) string {
	fake := filepath.Join(t.TempDir(), "claude")
	os.WriteFile(fake, []byte("#!/bin/sh\nexit 0\n"), 0o755)
	return fake
}

// ADR-036 (2): add, list, show and cancel work with nothing else running,
// and say what they did in words for a person.
func TestTaskCommands(t *testing.T) {
	dir := agentFixture(t, "/nonexistent/claude")
	body := filepath.Join(t.TempDir(), "body.md")
	os.WriteFile(body, []byte("Do the thing.\n\nCarefully.\n"), 0o600)

	out, e, code := cageTask(t, dir, "", "add", "first task", "--body", body)
	if code != 0 || out != agent.TaskName(1)+"\n" {
		t.Fatalf("add: %d %q %q", code, out, e)
	}
	// The flags may come before the title too.
	out, e, code = cageTask(t, dir, "", "add", "--config", "agent.yaml", "second")
	if code != 0 || out != agent.TaskName(2)+"\n" {
		t.Fatalf("add: %d %q %q", code, out, e)
	}
	out, _, _ = cageTask(t, dir, "", "list")
	want := agent.TaskName(1) + "\twaiting\tfirst task\n" + agent.TaskName(2) + "\twaiting\tsecond\n"
	if out != want {
		t.Errorf("list %q, want %q", out, want)
	}
	out, _, code = cageTask(t, dir, "", "show", agent.TaskName(1))
	if code != 0 || !strings.HasPrefix(out, "name: "+agent.TaskName(1)+"\nstate: waiting\ntitle: first task\n") || !strings.HasSuffix(out, "\n\nDo the thing.\n\nCarefully.\n") {
		t.Errorf("show %q", out)
	}
	out, _, code = cageTask(t, dir, "", "cancel", agent.TaskName(2))
	if code != 0 || out != agent.TaskName(2)+"\tcancelled\n" {
		t.Errorf("cancel: %d %q", code, out)
	}
	out, _, _ = cageTask(t, dir, "", "list")
	if !strings.Contains(out, agent.TaskName(2)+"\tcancelled\tsecond\n") {
		t.Errorf("list after cancel %q", out)
	}
	// A task that was cancelled does not come back, and one that is not
	// there is said so.
	if _, e, code := cageTask(t, dir, "", "cancel", agent.TaskName(2)); code == 0 || !strings.Contains(e, "cancelled") {
		t.Errorf("a second cancel: %d %q", code, e)
	}
	if _, e, code := cageTask(t, dir, "", "show", "00099-brave-otter"); code == 0 || !strings.Contains(e, "no such task") {
		t.Errorf("show of nothing: %d %q", code, e)
	}
	for _, args := range [][]string{{"add"}, {"add", ""}, {"add", "a", "b"}, {"list", "x"}, {"show"}, {"cancel"}, {"frob"}, {}, {"add", "t", "--body", filepath.Join(dir, "missing")}} {
		if _, _, code := cageTask(t, dir, "", args...); code == 0 {
			t.Errorf("cage task %v was taken", args)
		}
	}
	// A body that is too long is refused, not cut.
	os.WriteFile(body, []byte(strings.Repeat("a", task.MaxBody+1)), 0o600)
	if _, e, code := cageTask(t, dir, "", "add", "long", "--body", body); code == 0 || !strings.Contains(e, "body") {
		t.Errorf("a long body: %d %q", code, e)
	}
	// What a task says cannot rewrite the terminal.
	if _, _, code := cageTask(t, dir, "", "add", "a\x1b[2Jb"); code == 0 {
		t.Error("a title with an escape was taken")
	}
	os.WriteFile(body, []byte("x\x1b[2Jy\n"), 0o600)
	cageTask(t, dir, "", "add", "esc", "--body", body)
	if out, _, _ := cageTask(t, dir, "", "show", agent.TaskName(3)); strings.Contains(out, "\x1b") {
		t.Errorf("show printed an escape: %q", out)
	}
}

// ADR-036 (2): --json on list and show.
func TestTaskJSON(t *testing.T) {
	dir := agentFixture(t, "/nonexistent/claude")
	out, _, code := cageTask(t, dir, "", "list", "--json")
	if code != 0 || strings.TrimSpace(out) != "[]" {
		t.Errorf("an empty list: %d %q", code, out)
	}
	cageTask(t, dir, "", "add", "日本語の題")
	out, _, code = cageTask(t, dir, "", "list", "--json")
	var list []task.Task
	if err := json.Unmarshal([]byte(out), &list); err != nil || code != 0 || len(list) != 1 || list[0].Title != "日本語の題" || list[0].State != task.Waiting {
		t.Fatalf("list --json: %v %q", err, out)
	}
	out, _, _ = cageTask(t, dir, "", "show", list[0].Name, "--json")
	var one map[string]any
	if err := json.Unmarshal([]byte(out), &one); err != nil {
		t.Fatalf("show --json: %v %q", err, out)
	}
	for _, k := range []string{"number", "name", "title", "body", "state", "created_at", "updated_at"} {
		if _, ok := one[k]; !ok {
			t.Errorf("show --json has no %q: %v", k, one)
		}
	}
	if one["state"] != "waiting" || one["name"] != list[0].Name {
		t.Errorf("show --json: %v", one)
	}
	if _, _, code := cageTask(t, dir, "", "add", "t", "--json"); code == 0 {
		t.Error("add took --json")
	}
}

// ADR-036 (2): two cage task add at once do not give one number.
func TestTaskAddAtOnce(t *testing.T) {
	dir := agentFixture(t, "/nonexistent/claude")
	var wg sync.WaitGroup
	var mu sync.Mutex
	seen := map[string]bool{}
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out, e, code := cageTask(t, dir, "", "add", "t")
			mu.Lock()
			defer mu.Unlock()
			if code != 0 || seen[out] {
				t.Errorf("add: %d %q %q (seen: %v)", code, out, e, seen[out])
			}
			seen[out] = true
		}()
	}
	wg.Wait()
	if len(seen) != 8 {
		t.Errorf("%d names", len(seen))
	}
}

// ADR-036 (1): --task new makes a task in the store, running; a task that
// the user added waits, and --task NAME makes its worktree and starts it.
func TestAgentRunUsesTheStore(t *testing.T) {
	dir, _, _ := taskFixture(t, fakeClaude(t))
	c := loadTaskConfig(t, dir)
	// Claims from before the store: their numbers are not given again.
	for n := 1; n <= 6; n++ {
		os.MkdirAll(filepath.Join(c.TaskClaims(), agent.TaskName(n)), 0o700)
	}
	if e, code := runAgentTask(t, dir, "--task", "new"); code != 0 {
		t.Fatal(e)
	}
	list, _, _ := cageTask(t, dir, "", "list")
	lines := strings.Split(strings.TrimSpace(list), "\n")
	if len(lines) != 7 || !strings.HasPrefix(lines[6], agent.TaskName(7)+"\trunning\t") || !strings.HasPrefix(lines[5], agent.TaskName(6)+"\trunning\t(made before") {
		t.Fatalf("list %q", list)
	}
	if got := git(t, c.TaskWorktree(agent.TaskName(7)), "branch", "--show-current"); got != "cage/"+agent.TaskName(7) {
		t.Errorf("branch %q", got)
	}

	added, _, _ := cageTask(t, dir, "", "add", "wait for it")
	name := strings.TrimSpace(added)
	if name != agent.TaskName(8) {
		t.Fatalf("added %q", added)
	}
	if _, err := os.Lstat(c.TaskWorktree(name)); err == nil {
		t.Error("add made a worktree")
	}
	if e, code := runAgentTask(t, dir, "--task", name); code != 0 {
		t.Fatal(e)
	}
	if got := git(t, c.TaskWorktree(name), "branch", "--show-current"); got != "cage/"+name {
		t.Errorf("branch %q", got)
	}
	if out, _, _ := cageTask(t, dir, "", "show", name); !strings.Contains(out, "state: running\n") {
		t.Errorf("show %q", out)
	}
	// Once started, the task cannot be cancelled; running it again is fine.
	if _, _, code := cageTask(t, dir, "", "cancel", name); code == 0 {
		t.Error("a running task was cancelled")
	}
	if e, code := runAgentTask(t, dir, "--task", name); code != 0 {
		t.Errorf("run again: %s", e)
	}
}

// ADR-036 (3): a cancelled task is not started, and no worktree is made for
// it; a task the store does not have is not started either.
func TestAgentRunRefusesWhatIsNotStartable(t *testing.T) {
	dir, _, _ := taskFixture(t, fakeClaude(t))
	c := loadTaskConfig(t, dir)
	added, _, _ := cageTask(t, dir, "", "add", "never mind")
	name := strings.TrimSpace(added)
	if _, _, code := cageTask(t, dir, "", "cancel", name); code != 0 {
		t.Fatal("cancel")
	}
	if e, code := runAgentTask(t, dir, "--task", name); code == 0 || !strings.Contains(e, "cancelled") {
		t.Errorf("a cancelled task ran: %d %s", code, e)
	}
	if _, err := os.Lstat(c.TaskWorktree(name)); err == nil {
		t.Error("a worktree was made for a cancelled task")
	}
	if e, code := runAgentTask(t, dir, "--task", agent.TaskName(50)); code == 0 || !strings.Contains(e, "no such task") {
		t.Errorf("a task the store does not have: %d %s", code, e)
	}
	// A claim directory alone does not make a task: the store names them.
	os.MkdirAll(filepath.Join(c.TaskClaims(), agent.TaskName(60)), 0o700)
	if _, code := runAgentTask(t, dir, "--task", agent.TaskName(60)); code == 0 {
		t.Error("a claim alone was run")
	}
}

// ADR-036 (3): a cancel and a start made at once leave one standing: the
// task is cancelled with no worktree, or running with one.
func TestCancelAgainstRun(t *testing.T) {
	for range 4 {
		dir, _, _ := taskFixture(t, fakeClaude(t))
		c := loadTaskConfig(t, dir)
		added, _, _ := cageTask(t, dir, "", "add", "race")
		name := strings.TrimSpace(added)
		var wg sync.WaitGroup
		var runCode, cancelCode int
		wg.Add(2)
		go func() { defer wg.Done(); _, runCode = runAgentTask(t, dir, "--task", name) }()
		go func() { defer wg.Done(); _, _, cancelCode = cageTask(t, dir, "", "cancel", name) }()
		wg.Wait()
		out, _, _ := cageTask(t, dir, "", "show", name)
		_, werr := os.Lstat(c.TaskWorktree(name))
		switch {
		case runCode == 0 && cancelCode != 0 && strings.Contains(out, "state: running") && werr == nil:
		case runCode != 0 && cancelCode == 0 && strings.Contains(out, "state: cancelled") && werr != nil:
		default:
			t.Fatalf("run %d, cancel %d, worktree %v: %s", runCode, cancelCode, werr, out)
		}
	}
}

// ADR-036 (3): cage agent clean tells the store how a task's pull request
// ended; a task it keeps stays as it is.
func TestAgentCleanMovesTheTask(t *testing.T) {
	dir, _, _ := taskFixture(t, fakeClaude(t))
	var names []string
	for range 3 {
		if e, code := runAgentTask(t, dir, "--task", "new"); code != 0 {
			t.Fatal(e)
		}
	}
	c := loadTaskConfig(t, dir)
	names, _ = c.TaskNames()
	merged, closed, open := names[0], names[1], names[2]
	pulls := pullsFake{
		"o:cage/" + merged: `[{"state":"closed","merged_at":"2026-01-01T00:00:00Z"}]`,
		"o:cage/" + closed: `[{"state":"closed"}]`,
		"o:cage/" + open:   `[{"state":"open"}]`,
	}
	clean := func(extra ...string) {
		env, _, errb := testEnv(dir)
		ghToken(&env)
		env.HTTPClient = &http.Client{Transport: pulls}
		if code := Main(context.Background(), append([]string{"cage", "agent", "clean"}, extra...), env); code != 0 {
			t.Fatal(errb.String())
		}
	}
	clean("--dry-run")
	if out, _, _ := cageTask(t, dir, "", "list"); strings.Contains(out, "merged") || strings.Contains(out, "closed") {
		t.Errorf("a dry run moved a task: %s", out)
	}
	clean()
	out, _, _ := cageTask(t, dir, "", "list")
	for name, state := range map[string]string{merged: "merged", closed: "closed", open: "running"} {
		if !strings.Contains(out, name+"\t"+state+"\t") {
			t.Errorf("%s should be %s: %s", name, state, out)
		}
	}
	// A task that has ended is not started again.
	if e, code := runAgentTask(t, dir, "--task", merged); code == 0 || !strings.Contains(e, "merged") {
		t.Errorf("a merged task ran: %d %s", code, e)
	}
}
