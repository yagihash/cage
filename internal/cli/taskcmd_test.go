package cli

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yagihash/cage/internal/agent"
	"github.com/yagihash/cage/internal/config"
	"github.com/yagihash/cage/internal/dispatch"
	"github.com/yagihash/cage/internal/layout"
	"github.com/yagihash/cage/internal/quota"
	"github.com/yagihash/cage/internal/state"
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

// Add, list, show and cancel work with nothing else running,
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
	want := "1\t" + agent.TaskName(1) + "\twaiting\tfirst task\n2\t" + agent.TaskName(2) + "\twaiting\tsecond\n"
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
	if !strings.Contains(out, "-\t"+agent.TaskName(2)+"\tcancelled\tsecond\n") {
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
	for _, args := range [][]string{{"move"}, {"move", agent.TaskName(1)}, {"move", agent.TaskName(1), "--top", "--bottom"}, {"depend"}, {"depend", agent.TaskName(1)}, {"add", "t", "--bottom"}, {"add", "t", "--top", "--before", agent.TaskName(1)}, {"add"}, {"add", ""}, {"add", "a", "b"}, {"list", "x"}, {"show"}, {"cancel"}, {"frob"}, {}, {"add", "t", "--body", filepath.Join(dir, "missing")}} {
		if _, _, code := cageTask(t, dir, "", args...); code == 0 {
			t.Errorf("cage task %v was taken", args)
		}
	}
	// A body that is too long is refused, not cut.
	os.WriteFile(body, []byte(strings.Repeat("a", state.MaxBody+1)), 0o600)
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

// --json on list and show.
func TestTaskJSON(t *testing.T) {
	dir := agentFixture(t, "/nonexistent/claude")
	out, _, code := cageTask(t, dir, "", "list", "--json")
	if code != 0 || strings.TrimSpace(out) != "[]" {
		t.Errorf("an empty list: %d %q", code, out)
	}
	cageTask(t, dir, "", "add", "日本語の題")
	out, _, code = cageTask(t, dir, "", "list", "--json")
	var list []state.Task
	if err := json.Unmarshal([]byte(out), &list); err != nil || code != 0 || len(list) != 1 || list[0].Title != "日本語の題" || list[0].State != state.Waiting {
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

// Two cage task add at once do not give one number.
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

// --task new makes a task in the store, running; a task that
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
	if len(lines) != 7 || !strings.HasPrefix(lines[6], "-\t"+agent.TaskName(7)+"\trunning\t") || !strings.HasPrefix(lines[5], "-\t"+agent.TaskName(6)+"\trunning\t(made before") {
		t.Fatalf("list %q", list)
	}
	if got := git(t, c.TaskWorktree(agent.TaskName(7)), "branch", "--show-current"); got != agent.StackBranch(agent.TaskName(7), 1) {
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
	if got := git(t, c.TaskWorktree(name), "branch", "--show-current"); got != agent.StackBranch(name, 1) {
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

// A cancelled task is not started, and no worktree is made for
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

// A cancel and a start made at once leave one standing: the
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

// cage agent clean tells the store how a task's pull request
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
		"o:cage/" + merged: `[{"state":"closed","merged_at":"2026-01-01T00:00:00Z","base":{"ref":"main","repo":{"default_branch":"main"}}}]`,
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

// Tasks are moved only relative to others; list shows the
// position and no stored value.
func TestTaskMove(t *testing.T) {
	dir := agentFixture(t, "/nonexistent/claude")
	var n []string
	for _, title := range []string{"a", "b", "c"} {
		out, _, _ := cageTask(t, dir, "", "add", title)
		n = append(n, strings.TrimSpace(out))
	}
	order := func() []string {
		out, _, _ := cageTask(t, dir, "", "list", "--json")
		var list []state.Task
		if err := json.Unmarshal([]byte(out), &list); err != nil {
			t.Fatal(err)
		}
		var got []string
		for i, tk := range list {
			if tk.Position != i+1 {
				t.Errorf("%s has position %d", tk.Name, tk.Position)
			}
			got = append(got, tk.Title)
		}
		if strings.Contains(out, "rank") {
			t.Errorf("the stored rank is shown: %s", out)
		}
		return got
	}
	check := func(want string, args ...string) {
		t.Helper()
		if out, e, code := cageTask(t, dir, "", args...); code != 0 {
			t.Fatalf("%v: %q %q", args, out, e)
		}
		if got := strings.Join(order(), ""); got != want {
			t.Fatalf("after %v: %s, want %s", args, got, want)
		}
	}
	check("cab", "move", n[2], "--top")
	check("abc", "move", n[2], "--bottom")
	check("bac", "move", n[1], "--before", n[0])
	check("bca", "move", n[0], "--after", n[2])
	// add puts a task at the bottom, or where it is told.
	check("bcad", "add", "d")
	check("ebcad", "add", "e", "--top")
	check("ebfcad", "add", "f", "--after", n[1])
	check("ebfcgad", "add", "g", "--before", n[0])
	if _, e, code := cageTask(t, dir, "", "move", n[0], "--before", "00099-brave-otter"); code == 0 || !strings.Contains(e, "no such task") {
		t.Errorf("a move against nothing: %d %q", code, e)
	}
	if out, _, _ := cageTask(t, dir, "", "move", n[0], "--top"); out != n[0]+"\tposition 1\n" {
		t.Errorf("move says %q", out)
	}
}

// Dependencies by add --depends-on and by depend; a cycle is
// refused; a dependency that did not merge blocks and show says so.
func TestTaskDepend(t *testing.T) {
	dir, _, _ := taskFixture(t, fakeClaude(t))
	a, _, _ := cageTask(t, dir, "", "add", "a")
	a = strings.TrimSpace(a)
	b, _, code := cageTask(t, dir, "", "add", "b", "--depends-on", a)
	b = strings.TrimSpace(b)
	if code != 0 {
		t.Fatal("add --depends-on")
	}
	c, _, _ := cageTask(t, dir, "", "add", "c", "--depends-on", a, "--depends-on", b)
	c = strings.TrimSpace(c)
	out, _, _ := cageTask(t, dir, "", "list")
	if !strings.Contains(out, "\t"+b+"\twaiting (blocked)\t") || strings.Contains(out, a+"\twaiting (blocked)") {
		t.Errorf("list %q", out)
	}
	out, _, _ = cageTask(t, dir, "", "show", c)
	if !strings.Contains(out, "depends on:\n  "+a+"\twaiting\n  "+b+"\twaiting\n") || !strings.Contains(out, "blocked") {
		t.Errorf("show %q", out)
	}
	out, _, _ = cageTask(t, dir, "", "show", c, "--json")
	var one state.Task
	if err := json.Unmarshal([]byte(out), &one); err != nil || len(one.DependsOn) != 2 || one.DependsOn[0].Name != a || one.Position != 3 {
		t.Errorf("show --json: %v %+v", err, one)
	}
	// A cycle, and a dependency of nothing, are refused.
	if _, e, code := cageTask(t, dir, "", "depend", a, "--on", c); code == 0 || !strings.Contains(e, "cycle") {
		t.Errorf("a cycle: %d %q", code, e)
	}
	if _, e, code := cageTask(t, dir, "", "depend", a, "--on", a); code == 0 || !strings.Contains(e, "cycle") {
		t.Errorf("a self dependency: %d %q", code, e)
	}
	if _, e, code := cageTask(t, dir, "", "add", "x", "--depends-on", "00099-brave-otter"); code == 0 || !strings.Contains(e, "no such task") {
		t.Errorf("a dependency of nothing: %d %q", code, e)
	}
	// A task whose dependency is not merged is not started.
	if e, code := runAgentTask(t, dir, "--task", b); code == 0 || !strings.Contains(e, "not merged") {
		t.Errorf("agent run of a blocked task: %d %q", code, e)
	}
	// A cancelled dependency blocks, and show says it will not come.
	cageTask(t, dir, "", "cancel", a)
	out, _, _ = cageTask(t, dir, "", "show", b)
	if !strings.Contains(out, "ended without a merge") || !strings.Contains(out, "depend "+b+" --remove "+a) {
		t.Errorf("show with a cancelled dependency %q", out)
	}
	if out, _, code := cageTask(t, dir, "", "depend", b, "--remove", a); code != 0 || out != b+"\tdepends on 0\n" {
		t.Errorf("remove: %d %q", code, out)
	}
	out, _, _ = cageTask(t, dir, "", "show", b)
	if strings.Contains(out, "depends on") || strings.Contains(out, "blocked") {
		t.Errorf("show after remove %q", out)
	}
}

// cage task move from several processes' worth of callers at
// once keeps one rank to a task.
func TestTaskMoveAtOnce(t *testing.T) {
	dir := agentFixture(t, "/nonexistent/claude")
	var n []string
	for range 5 {
		out, _, _ := cageTask(t, dir, "", "add", "t")
		n = append(n, strings.TrimSpace(out))
	}
	var wg sync.WaitGroup
	for i := range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			args := []string{"move", n[i%5], "--before", n[(i+1)%5]}
			if i%3 == 0 {
				args = []string{"move", n[i%5], "--top"}
			}
			if _, e, code := cageTask(t, dir, "", args...); code != 0 {
				t.Errorf("%v: %q", args, e)
			}
		}()
	}
	wg.Wait()
	out, _, _ := cageTask(t, dir, "", "list")
	seen := map[string]bool{}
	for i, l := range strings.Split(strings.TrimSpace(out), "\n") {
		f := strings.Split(l, "\t")
		if f[0] != strconv.Itoa(i+1) || seen[f[1]] {
			t.Errorf("list %q", out)
		}
		seen[f[1]] = true
	}
	if len(seen) != 5 {
		t.Errorf("list %q", out)
	}
}

// cage agent run --task new that cannot make the worktree
// cancels its placeholder task, and does not leave it waiting.
func TestAgentRunNewTaskCancelledWhenTheWorktreeFails(t *testing.T) {
	dir, _, _ := taskFixture(t, fakeClaude(t))
	old := fetchBase
	fetchBase = func(*safeGit, string, string) error { return io.ErrUnexpectedEOF }
	defer func() { fetchBase = old }()
	if e, code := runAgentTask(t, dir, "--task", "new"); code == 0 {
		t.Fatalf("ran: %s", e)
	}
	out, _, _ := cageTask(t, dir, "", "show", agent.TaskName(1))
	if !strings.Contains(out, "state: cancelled\n") {
		t.Errorf("show %q", out)
	}
	if st, _ := state.Open(loadTaskConfig(t, dir).StateDir(), ""); st != nil {
		defer st.Close()
		if ts, _ := st.Startable(context.Background()); len(ts) != 0 {
			t.Errorf("startable %v", ts)
		}
	}
	// A task the user named is not cancelled by a failed start.
	name, _, _ := cageTask(t, dir, "", "add", "mine")
	name = strings.TrimSpace(name)
	if _, code := runAgentTask(t, dir, "--task", name); code == 0 {
		t.Fatal("ran")
	}
	if out, _, _ := cageTask(t, dir, "", "show", name); !strings.Contains(out, "state: waiting\n") {
		t.Errorf("show %q", out)
	}
}

// "--" ends the flags: a title that starts with "-" can be given after it.
func TestTaskAddAfterDoubleDash(t *testing.T) {
	dir := agentFixture(t, "/nonexistent/claude")
	out, e, code := cageTask(t, dir, "", "add", "--config", "agent.yaml", "--", "-fix the flag")
	if code != 0 || out != agent.TaskName(1)+"\n" {
		t.Fatalf("add: %d %q %q", code, out, e)
	}
	// A flag after "--" is part of the title, so two words are two titles.
	if _, _, code := cageTask(t, dir, "", "add", "--", "a", "--top"); code == 0 {
		t.Error("add with two positionals after -- succeeded")
	}
	out, _, _ = cageTask(t, dir, "", "list")
	if want := "1\t" + agent.TaskName(1) + "\twaiting\t-fix the flag\n"; out != want {
		t.Errorf("list %q, want %q", out, want)
	}
}

// A design question is answered with cage task revise, and cage agent run
// does not move such a task back to running in silence.
func TestTaskReviseAndTheDesignQuestion(t *testing.T) {
	dir, _, _ := taskFixture(t, fakeClaude(t))
	c := loadTaskConfig(t, dir)
	s, err := openStore(c)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	tk, _ := s.Add(ctx0, "the question", "old")
	s.Start(ctx0, tk.Name)
	s.AskDesign(ctx0, tk.Name, "A or B?\nI recommend A.")
	if out, _, code := cageTask(t, dir, "", "show", tk.Name); code != 0 || !strings.Contains(out, "question:\n  A or B?\n  I recommend A.\n") {
		t.Errorf("show of a design question: %d %q", code, out)
	}
	if e, code := runAgentTask(t, dir, "--task", tk.Name); code == 0 || !strings.Contains(e, "cage task revise") {
		t.Errorf("agent run on a design question: %d %s", code, e)
	}
	if got, _ := s.Get(ctx0, tk.Name); got.State != state.DesignQuestion {
		t.Errorf("state = %s", got.State)
	}
	if _, _, code := cageTask(t, dir, "", "revise", tk.Name); code == 0 {
		t.Error("a revision of nothing")
	}
	file := filepath.Join(t.TempDir(), "body.md")
	os.WriteFile(file, []byte("the decision\n"), 0o600)
	out, errs, code := cageTask(t, dir, "", "revise", tk.Name, "--title", "the answer", "--body", file)
	if code != 0 || strings.TrimSpace(out) != tk.Name+"\twaiting" {
		t.Fatalf("revise: %d %q %q", code, out, errs)
	}
	got, _ := s.Get(ctx0, tk.Name)
	if got.State != state.Waiting || got.Title != "the answer" || got.Body != "the decision\n" {
		t.Errorf("task = %+v", got)
	}
	// Only the title: the body stays. A running task is refused.
	if _, _, code := cageTask(t, dir, "", "revise", tk.Name, "--title", "again"); code != 0 {
		t.Error("revise of a task that waits")
	}
	if got, _ := s.Get(ctx0, tk.Name); got.Title != "again" || got.Body != "the decision\n" {
		t.Errorf("task = %+v", got)
	}
	s.Start(ctx0, tk.Name)
	if _, _, code := cageTask(t, dir, "", "revise", tk.Name, "--title", "late"); code == 0 {
		t.Error("revise of a running task")
	}
	// A task that waits for a design decision can be cancelled (it was split).
	tk2, _ := s.Add(ctx0, "split me", "")
	s.Start(ctx0, tk2.Name)
	s.AskDesign(ctx0, tk2.Name, "q")
	if out, _, code := cageTask(t, dir, "", "cancel", tk2.Name); code != 0 || strings.TrimSpace(out) != tk2.Name+"\tcancelled" {
		t.Errorf("cancel of a design question: %d %q", code, out)
	}
}

// In a project directory, cage task works on the project's tasks without
// --config: the store the agents cage up configures use.
func TestTaskInAProjectDirectory(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	dir := writeProject(t)
	out, e, code := cageTask(t, dir, "", "add", "from the project")
	if code != 0 || out != agent.TaskName(1)+"\n" {
		t.Fatalf("add: %d %q %q", code, out, e)
	}
	// The developer's configuration cage up writes reads the same store.
	w, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	l, err := layout.For("rivus")
	if err != nil {
		t.Fatal(err)
	}
	ps, err := w.WriteParts(l)
	if err != nil {
		t.Fatal(err)
	}
	c, err := agent.LoadConfig(ps.Developer)
	if err != nil {
		t.Fatal(err)
	}
	s, err := openStore(c)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	got, err := s.Get(context.Background(), agent.TaskName(1))
	if err != nil || got.Title != "from the project" {
		t.Errorf("the developer's store has %+v, %v", got, err)
	}
	// --config still names another project's agent.yaml.
	if _, e, code := cageTask(t, dir, "", "list", "--config", "agent.yaml"); code == 0 || !strings.Contains(e, "agent.yaml") {
		t.Errorf("list --config agent.yaml in a project without one: %d %q", code, e)
	}
}

// A cage.yaml that does not load is an error, not a quiet fall back to
// agent.yaml.
func TestTaskInABrokenProjectDirectory(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	dir := writeProject(t)
	if err := os.WriteFile(filepath.Join(dir, config.ProjectFile), []byte("name: rivus\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, e, code := cageTask(t, dir, "", "list"); code == 0 || !strings.Contains(e, config.ProjectFile) {
		t.Errorf("list: %d %q", code, e)
	}
}

// With cage.yaml and agent.yaml side by side, which store is meant cannot
// be told: cage task asks for --config rather than pick one.
func TestTaskWithBothConfigs(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	dir := writeProject(t)
	if err := os.WriteFile(filepath.Join(dir, "agent.yaml"), []byte("proxy: proxy.yaml\nworktree: w\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, e, code := cageTask(t, dir, "", "add", "x"); code == 0 || !strings.Contains(e, "both here") {
		t.Errorf("add: %d %q", code, e)
	}
}

// cage task list says how the planner
// stands, on stderr, once it has run.
func TestTaskListShowsThePlanner(t *testing.T) {
	dir := agentFixture(t, "/nonexistent/claude")
	if _, e, _ := cageTask(t, dir, "", "list"); strings.Contains(e, "planner") {
		t.Errorf("before any run: %q", e)
	}
	ac, err := agent.LoadConfig(filepath.Join(dir, "agent.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	s, err := openStore(ac)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RecordPlanAnswer(context.Background(), state.PlanWait, "g", "0/0", "waits for #3\nmore"); err != nil {
		t.Fatal(err)
	}
	s.Close()
	out, e, _ := cageTask(t, dir, "", "list")
	if !strings.Contains(e, "planner: wait (") || !strings.HasSuffix(strings.TrimSpace(e), "waits for #3") || strings.Contains(out, "planner") {
		t.Errorf("stdout %q, stderr %q", out, e)
	}
	for i := 0; i < state.MaxPlanFailures; i++ {
		s, _ = openStore(ac)
		s.RecordPlanFailure(context.Background(), "g", "0/0", "no answer")
		s.Close()
	}
	if _, e, _ := cageTask(t, dir, "", "list"); !strings.Contains(e, "planner: stopped after 3 failed runs") {
		t.Errorf("stderr %q", e)
	}
}

// cage task list says which stop commands stop every pull request.
func TestTaskListShowsStops(t *testing.T) {
	dir := agentFixture(t, "/nonexistent/claude")
	cageTask(t, dir, "", "add", "t")
	ac, err := agent.LoadConfig(filepath.Join(dir, "agent.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	st, err := state.OpenForGate(ac.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []state.StopResult{
		{Name: "main-ci", OK: false, Reason: "main's ci-ok failed", MainSHA: "0123456789", At: time.Now()},
		{Name: "fine", OK: true, At: time.Now()},
	} {
		if err := st.GateRecordStop(context.Background(), r); err != nil {
			t.Fatal(err)
		}
	}
	st.Close()
	_, e, _ := cageTask(t, dir, "", "list")
	if !strings.Contains(e, "gate: stop command main-ci stops every pull request: main's ci-ok failed (main 0123456") || strings.Contains(e, "fine") {
		t.Errorf("stderr %q", e)
	}
}

// While the dispatcher holds every agent for
// the usage, cage task list says so on stderr; once the window has started
// again, it says nothing.
func TestTaskListShowsTheUsageHold(t *testing.T) {
	dir := agentFixture(t, "/nonexistent/claude")
	cageTask(t, dir, "", "add", "t")
	ac, err := agent.LoadConfig(filepath.Join(dir, "agent.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	until := time.Now().Add(time.Hour)
	if err := quota.Write(ac.StateDir(), quota.State{Hold: &quota.Hold{Window: quota.SevenDay, Utilization: 0.985, Limit: 98, Until: until}}); err != nil {
		t.Fatal(err)
	}
	_, e, _ := cageTask(t, dir, "", "list")
	if !strings.Contains(e, "usage: cage holds every agent: the 7d window is at 98% (cage holds at 98%) until "+until.Local().Format(time.DateTime)+"; it starts them again then") {
		t.Errorf("stderr %q", e)
	}
	if err := quota.Write(ac.StateDir(), quota.State{Hold: &quota.Hold{Window: quota.SevenDay, Until: time.Now().Add(-time.Minute)}}); err != nil {
		t.Fatal(err)
	}
	if _, e, _ := cageTask(t, dir, "", "list"); strings.Contains(e, "usage:") {
		t.Errorf("after the reset, stderr %q", e)
	}
}

// While the usage limit of the extra place's model is used up, list and show
// say which task waits, until when, and how to run it now; the planner's
// show does not.
func TestTasksShowTheHoldOfTheExtraPlacesModel(t *testing.T) {
	dir := agentFixture(t, "/nonexistent/claude")
	out, _, _ := cageTask(t, dir, "", "add", "t")
	name := strings.TrimSpace(out)
	ac, err := agent.LoadConfig(filepath.Join(dir, "agent.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	until := time.Now().Add(time.Hour)
	if err := quota.Write(ac.StateDir(), quota.State{Models: map[string]quota.ModelReport{
		"fable scope:s1": {Asked: "fable", Scope: "s1", Window: quota.Window{Status: "rejected", ResetsAt: until}},
	}}); err != nil {
		t.Fatal(err)
	}
	want := "usage: the task " + name + " waits: the usage limit of its model fable is used up until " + until.Local().Format(time.DateTime)
	said := func(when string, yes bool) {
		t.Helper()
		_, e, _ := cageTask(t, dir, "", "list", "--grep", "nothing has this")
		o, _, _ := cageTask(t, dir, "", "show", name)
		for where, s := range map[string]string{"list": e, "show": o} {
			if strings.Contains(s, want) != yes || strings.Contains(s, "cage task extra "+name+"\n") != yes || strings.Contains(s, "every agent") {
				t.Errorf("%s, %s: %q", when, where, s)
			}
		}
	}
	said("with no model", false)
	cageTask(t, dir, "", "extra", name, "--model", "fable")
	said("on fable", true)
	s, err := openStore(loadTaskConfig(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var planner strings.Builder
	if err := showTask(context.Background(), &planner, &planner, s, name, false, ""); err != nil || strings.Contains(planner.String(), "usage:") {
		t.Errorf("the planner is shown %q %v", planner.String(), err)
	}
	cageTask(t, dir, "", "extra", name)
	said("back on developer.model", false)
}

// show says which heads a developer waits for CI on, and since when.
func TestTaskShowSaysItWaitsForCI(t *testing.T) {
	dir, _, _ := taskFixture(t, fakeClaude(t))
	s, err := openStore(loadTaskConfig(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	tk, _ := s.Add(ctx0, "waits", "")
	s.Start(ctx0, tk.Name)
	at := time.Date(2026, 12, 6, 14, 0, 0, 0, time.UTC)
	if err := s.SetCIHeads(ctx0, tk.Name, []state.Pull{{Number: 7, Branch: agent.StackBranch(tk.Name, 1), Head: "abc123"}}, 1, at); err != nil {
		t.Fatal(err)
	}
	if out, _, code := cageTask(t, dir, "", "show", tk.Name); code != 0 || !strings.Contains(out, "waits for CI on #7: abc123 (since 2026-12-06 14:00:00Z)\n") {
		t.Errorf("show: %d %q", code, out)
	}
}

// show says that a developer waits until a time, and for what.
func TestTaskShowSaysWhatTheDeveloperWaitsFor(t *testing.T) {
	dir, _, _ := taskFixture(t, fakeClaude(t))
	s, err := openStore(loadTaskConfig(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	tk, _ := s.Add(ctx0, "waits", "")
	s.Start(ctx0, tk.Name)
	due := time.Date(2026, 12, 6, 14, 0, 0, 0, time.UTC)
	ref := `{"heads":"h1","reason":"the release of o/dep"}`
	if _, err := s.SetTimer(ctx0, state.Timer{Kind: dispatch.KindWake, Task: tk.Name, Due: due, Ref: ref}); err != nil {
		t.Fatal(err)
	}
	out, _, code := cageTask(t, dir, "", "show", tk.Name)
	if want := "waits until 2026-12-06 14:00:00Z, then the developer is woken"; code != 0 || !strings.Contains(out, want) || !strings.Contains(out, ": the release of o/dep\n") {
		t.Errorf("show: %d %q", code, out)
	}
}

// The commands that only show the store make nothing, and leave a store of
// an older form as it is: a cage up of the older cage may run on it. So does
// the shell's completion, which runs them.
func TestReadingTheTasksWritesNothing(t *testing.T) {
	data := t.TempDir()
	t.Setenv("XDG_DATA_HOME", data)
	dir := writeProject(t)
	reads := [][]string{
		{"task", "list"}, {"task", "list", "--json"}, {"task", "show", "00001-x-y"},
		{"review", "list"}, {"review", "list", "--json"},
		{"promise", "list"}, {"promise", "list", "--json"}, {"promise", "show", "1"},
		{completeCommand, "task", "show", ""}, {completeCommand, "review", "retry", ""},
	}
	run := func(args []string) (string, string, int) {
		env, out, errb := testEnv(dir)
		code := Main(context.Background(), append([]string{"cage"}, args...), env)
		return out.String(), errb.String(), code
	}
	for _, args := range reads {
		out, e, code := run(args)
		switch {
		case args[1] == "show":
			if code == 0 || !strings.Contains(e, "no such "+args[0]) {
				t.Errorf("%q with no store: %d %q", args, code, e)
			}
		case args[0] == completeCommand:
			if out != "" {
				t.Errorf("%q with no store: %q", args, out)
			}
		case code != 0 || strings.TrimSpace(out) != map[bool]string{true: "[]"}[args[len(args)-1] == "--json"]:
			t.Errorf("%q with no store: %d %q %q", args, code, out, e)
		}
		if es, _ := os.ReadDir(data); len(es) != 0 {
			t.Fatalf("%q made %v", args, es)
		}
	}

	if _, e, code := cageTask(t, dir, "", "add", "one"); code != 0 {
		t.Fatal(e)
	}
	db := filepath.Join(data, "cage", "projects", "rivus", "state", state.DBFile)
	form := func() byte { // user_version, in the header of the database
		b, err := os.ReadFile(db)
		if err != nil {
			t.Fatal(err)
		}
		return b[63]
	}
	now := form()
	b, _ := os.ReadFile(db)
	b[63] = now - 1
	if err := os.WriteFile(db, b, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range reads {
		out, e, code := run(args)
		if out != "" || args[0] != completeCommand && (code == 0 || !strings.Contains(e, "cage up does, and any cage task command that changes a task")) {
			t.Errorf("%q of an older form: %d %q %q", args, code, out, e)
		}
		if form() != now-1 {
			t.Fatalf("%q upgraded the store", args)
		}
	}
}

// What an agent wrote reaches no terminal as a control character through
// --json either, and the JSON still holds it.
func TestTaskJSONEscapesControls(t *testing.T) {
	dir := agentFixture(t, "/nonexistent/claude")
	text := "a\u009b2Jb\x1b[2J\x7f\u202ec \U000e0041 日本語\u3000👩\u200d💻\n"
	body := filepath.Join(t.TempDir(), "body.md")
	os.WriteFile(body, []byte(text), 0o600)
	name, e, code := cageTask(t, dir, "", "add", "t", "--body", body)
	if code != 0 {
		t.Fatal(e)
	}
	name = strings.TrimSpace(name)
	show, _, _ := cageTask(t, dir, "", "show", name, "--json")
	list, _, _ := cageTask(t, dir, "", "list", "--json")
	for _, out := range []string{show, list} {
		if strings.ContainsAny(out, "\u009b\x1b\x7f\u202e\U000e0041") {
			t.Errorf("a control character came through: %q", out)
		}
		if !strings.Contains(out, "日本語\u3000") {
			t.Errorf("text was escaped: %q", out)
		}
	}
	var one state.Task
	if err := json.Unmarshal([]byte(show), &one); err != nil || one.Body != text {
		t.Errorf("body %q, %v", one.Body, err)
	}
}

// --body is a file: an empty name (an unset variable of the shell) is a
// mistake, not an empty body.
func TestAnEmptyBodyPathIsRefused(t *testing.T) {
	dir := agentFixture(t, "/nonexistent/claude")
	body := filepath.Join(t.TempDir(), "body.md")
	os.WriteFile(body, []byte("keep me\n"), 0o600)
	if _, e, code := cageTask(t, dir, "", "add", "t", "--body", body); code != 0 {
		t.Fatal(e)
	}
	for _, args := range [][]string{{"revise", agent.TaskName(1), "--body", ""}, {"revise", agent.TaskName(1), "--title", "u", "--body="}, {"add", "u", "--body", ""}} {
		if _, e, code := cageTask(t, dir, "", args...); code == 0 || !strings.Contains(e, "--body") {
			t.Errorf("%q: %d %q", args, code, e)
		}
	}
	if out, _, _ := cageTask(t, dir, "", "show", agent.TaskName(1)); !strings.Contains(out, "title: t\n") || !strings.HasSuffix(out, "keep me\n") {
		t.Errorf("the task changed: %q", out)
	}
	// An empty file still empties it.
	os.WriteFile(body, nil, 0o600)
	if _, e, code := cageTask(t, dir, "", "revise", agent.TaskName(1), "--body", body); code != 0 {
		t.Error(e)
	}
	if out, _, _ := cageTask(t, dir, "", "show", agent.TaskName(1)); strings.Contains(out, "keep me") {
		t.Errorf("an empty file left the body: %q", out)
	}
}

// cage agent clean leaves the worktree of a task that waits again (it was
// revised), and removes one whose task the store does not have.
func TestAgentCleanOfARevisedAndAnUnknownTask(t *testing.T) {
	dir, _, _ := taskFixture(t, fakeClaude(t))
	c := loadTaskConfig(t, dir)
	s, err := openStore(c)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	db := filepath.Join(c.StateDir(), state.DBFile)
	empty, err := os.ReadFile(db)
	if err != nil {
		t.Fatal(err)
	}
	if e, code := runAgentTask(t, dir, "--task", "new"); code != 0 {
		t.Fatal(e)
	}
	names, _ := c.TaskNames()
	name := names[0]
	clean := func(extra ...string) string {
		t.Helper()
		env, out, errb := testEnv(dir)
		ghToken(&env)
		env.HTTPClient = &http.Client{Transport: pullsFake{"o:cage/" + name: `[{"state":"closed","merged_at":"2026-01-01T00:00:00Z","base":{"ref":"main","repo":{"default_branch":"main"}}}]`}}
		if code := Main(context.Background(), append([]string{"cage", "agent", "clean"}, extra...), env); code != 0 {
			t.Errorf("clean %q: %s", extra, errb)
		}
		return out.String()
	}
	if s, err = openStore(c); err != nil {
		t.Fatal(err)
	}
	title := "revised"
	if err := errors.Join(s.AskDesign(ctx0, name, "A or B?"), s.Revise(ctx0, name, &title, nil, state.Place{})); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if out := clean(); !strings.Contains(out, name+"\tkept: the task waits") || !c.TaskPresent(name) {
		t.Errorf("a revised task: %q, present %v", out, c.TaskPresent(name))
	}
	// The store from before the task was added.
	if err := os.WriteFile(db, empty, 0o600); err != nil {
		t.Fatal(err)
	}
	if out := clean("--dry-run"); !strings.Contains(out, name+"\twould remove: merged") || !c.TaskPresent(name) {
		t.Errorf("a dry run of an unknown task: %q, present %v", out, c.TaskPresent(name))
	}
	if out := clean(); !strings.Contains(out, name+"\tremoved: merged") || c.TaskPresent(name) {
		t.Errorf("an unknown task: %q, present %v", out, c.TaskPresent(name))
	}
	// A dry run makes no store.
	if err := os.Remove(db); err != nil {
		t.Fatal(err)
	}
	env, _, errb := testEnv(dir)
	ghToken(&env)
	if code := Main(context.Background(), []string{"cage", "agent", "clean", "--dry-run"}, env); code == 0 || !strings.Contains(errb.String(), "no state store yet") {
		t.Errorf("a dry run with no store: %d %q", code, errb)
	}
	if _, err := os.Stat(db); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a dry run made the store: %v", err)
	}
}

// cage task extra gives the one extra place to a task, says so where the
// tasks are read, and takes it back.
func TestTaskExtra(t *testing.T) {
	dir := agentFixture(t, "/nonexistent/claude")
	out, _, _ := cageTask(t, dir, "", "add", "a")
	a := strings.TrimSpace(out)
	out, _, _ = cageTask(t, dir, "", "add", "b")
	b := strings.TrimSpace(out)

	if out, e, code := cageTask(t, dir, "", "extra", a); code != 0 || !strings.HasPrefix(out, a+"\tin the extra place") {
		t.Fatalf("extra: %d %q %q", code, out, e)
	}
	if _, e, code := cageTask(t, dir, "", "extra", b); code == 0 || !strings.Contains(e, a) || !strings.Contains(e, "--off") {
		t.Errorf("a second one: %d %q", code, e)
	}
	out, _, _ = cageTask(t, dir, "", "list")
	if !strings.Contains(out, a+"\twaiting (extra)\t") || !strings.Contains(out, b+"\twaiting\t") {
		t.Errorf("list %q", out)
	}
	if out, _, _ := cageTask(t, dir, "", "show", a); !strings.Contains(out, "\nextra: ") {
		t.Errorf("show %q", out)
	}
	if out, _, _ := cageTask(t, dir, "", "show", a, "--json"); !strings.Contains(out, `"extra": true`) {
		t.Errorf("show --json %q", out)
	}
	if _, _, code := cageTask(t, dir, "", "extra", b, "--off"); code == 0 {
		t.Error("the place was taken from a task that does not hold it")
	}
	if out, e, code := cageTask(t, dir, "", "extra", a, "--off"); code != 0 {
		t.Errorf("--off: %q %q", out, e)
	}
	if _, e, code := cageTask(t, dir, "", "extra", b); code != 0 {
		t.Errorf("after --off: %q", e)
	}
}

// cage task extra --model names the model of the task's developer, shown
// where the tasks are read, until a command names none.
func TestTaskExtraModel(t *testing.T) {
	dir := agentFixture(t, "/nonexistent/claude")
	out, _, _ := cageTask(t, dir, "", "add", "a")
	a := strings.TrimSpace(out)

	for _, args := range [][]string{
		{"--model", "fable", "--off"}, {"--off", "--model="}, {"--model", ""}, {"--model="},
		{"--model", "--off"}, {"--model", "-p"}, {"--model", "a b"}, {"--model", "a\n"},
	} {
		if out, e, code := cageTask(t, dir, "", append([]string{"extra", a}, args...)...); code == 0 || !strings.Contains(e, "--model") {
			t.Errorf("%q: %d %q %q", args, code, out, e)
		}
	}
	if out, _, _ := cageTask(t, dir, "", "list"); strings.Contains(out, "extra") {
		t.Errorf("a refused command gave the place: %q", out)
	}

	if out, e, code := cageTask(t, dir, "", "extra", a, "--model", "fable"); code != 0 || !strings.Contains(out, "in the extra place") || !strings.Contains(out, "fable") {
		t.Fatalf("extra --model: %d %q %q", code, out, e)
	}
	if out, _, _ := cageTask(t, dir, "", "list"); !strings.Contains(out, a+"\twaiting (extra: fable)\t") {
		t.Errorf("list %q", out)
	}
	if out, _, _ := cageTask(t, dir, "", "show", a); !strings.Contains(out, "\nextra: ") || !strings.Contains(out, "\nmodel: fable") {
		t.Errorf("show %q", out)
	}
	for _, args := range [][]string{{"show", a, "--json"}, {"list", "--json"}} {
		if out, _, _ := cageTask(t, dir, "", args...); !strings.Contains(out, `"extra_model": "fable"`) {
			t.Errorf("%q %q", args, out)
		}
	}
	if out, e, code := cageTask(t, dir, "", "extra", a); code != 0 || strings.Contains(out, "fable") {
		t.Errorf("again without --model: %d %q %q", code, out, e)
	}
	if out, _, _ := cageTask(t, dir, "", "show", a, "--json"); !strings.Contains(out, `"extra": true`) || strings.Contains(out, "extra_model") {
		t.Errorf("show --json after a command without --model: %q", out)
	}
}

// cage task note leaves a note for the developer of a started task, shows
// it until it is given, and takes it back.
func TestTaskNote(t *testing.T) {
	dir := agentFixture(t, "/nonexistent/claude")
	out, _, _ := cageTask(t, dir, "", "add", "a")
	a := strings.TrimSpace(out)
	if _, e, code := cageTask(t, dir, "", "note", a, "x"); code == 0 || !strings.Contains(e, "cage task revise "+a) {
		t.Errorf("a task that waits: %d %q", code, e)
	}
	s, err := openStore(loadTaskConfig(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.Start(ctx0, a); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "note.md")
	os.WriteFile(file, []byte("from a file\nand \x1b[31mred\n"), 0o600)
	for _, args := range [][]string{{a}, {a, "x", "--body", file}, {a, "x", "--drop"}, {a, "--body", file, "--drop"}, {a, ""}, {a, "--drop"}} {
		if _, _, code := cageTask(t, dir, "", append([]string{"note"}, args...)...); code == 0 {
			t.Errorf("note %q was taken", args)
		}
	}
	if _, e, code := cageTask(t, dir, "", "note", a, "in words"); code != 0 {
		t.Fatal(e)
	}
	if _, e, code := cageTask(t, dir, "", "note", a, "--body", file); code != 0 {
		t.Fatal(e)
	}
	out, _, _ = cageTask(t, dir, "", "show", a)
	if !strings.Contains(out, "note for the developer, not given yet") || !strings.Contains(out, "\n  from a file\n  and ?[31mred\n") || strings.Contains(out, "in words") {
		t.Errorf("show %q", out)
	}
	if err := s.AskDesign(ctx0, a, "q"); err != nil {
		t.Fatal(err)
	}
	if out, _, _ := cageTask(t, dir, "", "show", a); !strings.Contains(out, "cage task revise drops it") {
		t.Errorf("show of a design question %q", out)
	}
	if _, e, code := cageTask(t, dir, "", "note", a, "x"); code == 0 || !strings.Contains(e, "cage task revise "+a) {
		t.Errorf("a design question: %d %q", code, e)
	}
	if _, e, code := cageTask(t, dir, "", "note", a, "--drop"); code != 0 {
		t.Fatal(e)
	}
	if out, _, _ := cageTask(t, dir, "", "show", a); strings.Contains(out, "note for the developer") {
		t.Errorf("show after --drop %q", out)
	}
	if err := s.Cancel(ctx0, a); err != nil {
		t.Fatal(err)
	}
	if _, e, code := cageTask(t, dir, "", "note", a, "x"); code == 0 || strings.Contains(e, "revise") {
		t.Errorf("an ended task: %d %q", code, e)
	}
}
