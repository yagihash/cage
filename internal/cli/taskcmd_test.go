package cli

import (
	"context"
	"encoding/json"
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
	"github.com/yagihash/cage/internal/layout"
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
	want := "1\t" + agent.TaskName(1) + "\twaiting\tfirst task\n2\t" + agent.TaskName(2) + "\twaiting\tsecond\n"
	if out != want {
		t.Errorf("list %q, want %q", out, want)
	}
	out, _, code = cageTask(t, dir, "", "show", agent.TaskName(1))
	if code != 0 || !strings.HasPrefix(out, "name: "+agent.TaskName(1)+"\nkind: dev\nstate: waiting\ntitle: first task\n") || !strings.HasSuffix(out, "\n\nDo the thing.\n\nCarefully.\n") {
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

// ADR-036 (2): --json on list and show.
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
	if len(lines) != 7 || !strings.HasPrefix(lines[6], "-\t"+agent.TaskName(7)+"\trunning\t") || !strings.HasPrefix(lines[5], "-\t"+agent.TaskName(6)+"\trunning\t(made before") {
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

// ADR-039 (2): tasks are moved only relative to others; list shows the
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

// ADR-039 (3): dependencies by add --depends-on and by depend; a cycle is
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

// ADR-039 (5): cage task move from several processes' worth of callers at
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

// ADR-044 (2), (3): cage task list shows the dev tasks; --kind review and
// --all show the review tasks; --json has the kind; a review task cannot be
// moved or depended on, and nothing can depend on it.
func TestTaskKinds(t *testing.T) {
	dir := agentFixture(t, "/nonexistent/claude")
	c := loadTaskConfig(t, dir)
	s, err := openStore(c)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	dev, _ := s.Add(ctx, "work", "")
	rev, err := s.AddReview(ctx, reviewTitle("o/r", 5), "")
	if err != nil {
		t.Fatal(err)
	}
	s.Close()

	out, _, _ := cageTask(t, dir, "", "list")
	if out != "1\t"+dev.Name+"\twaiting\twork\n" {
		t.Errorf("list %q", out)
	}
	out, _, _ = cageTask(t, dir, "", "list", "--kind", "review")
	if out != "-\t"+rev.Name+"\trunning\tcage review: o/r#5\n" {
		t.Errorf("list --kind review %q", out)
	}
	out, _, _ = cageTask(t, dir, "", "list", "--all")
	if strings.Count(out, "\n") != 2 || !strings.Contains(out, dev.Name) || !strings.Contains(out, rev.Name) {
		t.Errorf("list --all %q", out)
	}
	if _, _, code := cageTask(t, dir, "", "list", "--kind", "nope"); code == 0 {
		t.Error("an unknown kind was listed")
	}
	out, _, _ = cageTask(t, dir, "", "list", "--all", "--json")
	var got []state.Task
	if err := json.Unmarshal([]byte(out), &got); err != nil || len(got) != 2 || got[0].Kind != state.Dev || got[1].Kind != state.Review {
		t.Errorf("json %q, %v", out, err)
	}
	if out, _, _ := cageTask(t, dir, "", "show", rev.Name); !strings.Contains(out, "kind: review\n") {
		t.Errorf("show %q", out)
	}
	for _, args := range [][]string{
		{"move", rev.Name, "--top"},
		{"move", dev.Name, "--after", rev.Name},
		{"depend", rev.Name, "--on", dev.Name},
		{"depend", dev.Name, "--on", rev.Name},
		{"add", "x", "--depends-on", rev.Name},
	} {
		if _, _, code := cageTask(t, dir, "", args...); code == 0 {
			t.Errorf("%v was allowed", args)
		}
	}
}

// ADR-044 (5): cage agent run --task new that cannot make the worktree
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
// --config: the store the agents cage up configures use (ADR-052).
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

// ADR-059: cage task show says the head cage review
// gave up on, and cage task retry forgets it; a review task it has not
// given up on is refused, and so is a dev task that is not review_stuck.
func TestTaskRetry(t *testing.T) {
	dir := agentFixture(t, "/nonexistent/claude")
	ac, err := agent.LoadConfig(filepath.Join(dir, "agent.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	s, err := openStore(ac)
	if err != nil {
		t.Fatal(err)
	}
	r, err := s.AddReview(context.Background(), state.ReviewTitle("o/r", 7), "")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetGaveUp(context.Background(), r.Name, "0123456789abcdef"); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if out, _, _ := cageTask(t, dir, "", "show", r.Name); !strings.Contains(out, "gave up on: 0123456789abcdef") {
		t.Errorf("show %q", out)
	}
	if out, e, code := cageTask(t, dir, "", "retry", r.Name); code != 0 || out != r.Name+"\tthe reviewer is started on 0123456789ab again\n" {
		t.Errorf("retry: %d %q %q", code, out, e)
	}
	if _, e, code := cageTask(t, dir, "", "retry", r.Name); code == 0 || !strings.Contains(e, "has not given up") {
		t.Errorf("a second retry: %d %q", code, e)
	}
	cageTask(t, dir, "", "add", "a dev task")
	if _, e, code := cageTask(t, dir, "", "retry", agent.TaskName(2)); code == 0 || !strings.Contains(e, "has not given up") {
		t.Errorf("retry of a dev task: %d %q", code, e)
	}
}

// ADR-061: cage task list says how the planner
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
	cageTask(t, dir, "", "list")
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
