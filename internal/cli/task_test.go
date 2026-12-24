package cli

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/yagihash/cage/internal/agent"
	"github.com/yagihash/cage/internal/gitcheck"
	"github.com/yagihash/cage/internal/state"
)

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@x", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@x")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// taskFixture is an agent.yaml with a tasks: section, a base clone with a
// stale main and another branch, and a stand-in for GitHub's main in the
// base clone (origin/main is one commit ahead of the base's main).
func taskFixture(t *testing.T, claude string) (dir, base, newMain string) {
	t.Helper()
	dir = agentFixture(t, claude)
	base = filepath.Join(dir, "repos", "o", "r")
	os.MkdirAll(base, 0o700)
	git(t, base, "init", "-q", "-b", "main")
	os.WriteFile(filepath.Join(base, "a.txt"), []byte("one\n"), 0o600)
	git(t, base, "add", ".")
	git(t, base, "commit", "-q", "-m", "one")
	git(t, base, "branch", "other-work")
	os.WriteFile(filepath.Join(base, "a.txt"), []byte("two\n"), 0o600)
	git(t, base, "commit", "-q", "-am", "two")
	newMain = git(t, base, "rev-parse", "HEAD")
	git(t, base, "reset", "-q", "--hard", "HEAD~1") // the base's main is stale
	old := fetchBase
	fetchBase = func(g *safeGit, repo, token string) error {
		if repo != "o/r" || token != "tok" {
			t.Errorf("fetch %s with %q", repo, token)
		}
		_, err := g.run(nil, "update-ref", "refs/remotes/origin/main", newMain)
		return err
	}
	oldArgs := cloneArgs
	cloneArgs = []string{"--no-hardlinks"} // see below: Plan refuses a base in a temp dir
	t.Cleanup(func() { fetchBase, cloneArgs = old, oldArgs })
	yaml := "proxy: proxy.yaml\nworktree: work\nclaude: " + claude + "\ndata_dir: data\ntasks: {repository: o/r, base: repos/o/r, worktrees: tasks}\n"
	os.WriteFile(filepath.Join(dir, "agent.yaml"), []byte(yaml), 0o600)
	os.MkdirAll(filepath.Join(dir, "data"), 0o700)
	return dir, base, newMain
}

func ghToken(env *Env) {
	env.GH = func(context.Context, ...string) ([]byte, error) { return []byte("tok\n"), nil }
}

func loadTaskConfig(t *testing.T, dir string) agent.Config {
	t.Helper()
	c, err := agent.LoadConfig(filepath.Join(dir, "agent.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// Decisions 1 and 2: cage names the task, makes the worktree as a shared
// clone on the task's branch cut from origin/main, and the agent starts
// there.
func TestAgentRunNewTask(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "ran")
	fake := filepath.Join(t.TempDir(), "claude")
	os.WriteFile(fake, []byte("#!/bin/sh\nexport GIT_CONFIG_GLOBAL=/dev/null\npwd > "+marker+"\ngit branch --show-current >> "+marker+" 2>&1\ncat a.txt >> "+marker+"\nexit 3\n"), 0o755)
	dir, base, newMain := taskFixture(t, fake)
	env, _, errb := testEnv(dir)
	ghToken(&env)
	code := Main(context.Background(), []string{"cage", "agent", "run", "--role", "dev", "--task", "new"}, env)
	if code != 3 {
		t.Fatalf("code %d, stderr %q", code, errb.String())
	}
	c := loadTaskConfig(t, dir)
	names, _ := c.TaskNames()
	if len(names) != 1 || !strings.HasPrefix(names[0], "00001-") {
		t.Fatalf("names %v", names)
	}
	name := names[0]
	wt := c.TaskWorktree(name)
	if !strings.Contains(errb.String(), "task "+name) || !strings.Contains(errb.String(), "cage/"+name) {
		t.Errorf("the name is not printed: %q", errb.String())
	}
	if filepath.Base(wt) != name || filepath.Base(filepath.Dir(wt)) != "tasks" {
		t.Errorf("worktree %s", wt)
	}
	if got := git(t, wt, "branch", "--show-current"); got != agent.StackBranch(name, 1) {
		t.Errorf("branch %q", got)
	}
	if got := git(t, wt, "rev-parse", "HEAD"); got != newMain {
		t.Errorf("cut from %s, want origin/main %s", got, newMain)
	}
	if got := git(t, wt, "rev-parse", "origin/main"); got != newMain {
		t.Errorf("origin/main %s", got)
	}
	if got := git(t, wt, "for-each-ref", "--format=%(refname)"); got != "refs/heads/"+agent.StackBranch(name, 1)+"\nrefs/remotes/origin/main" {
		t.Errorf("refs %q", got)
	}
	if got := git(t, wt, "config", "remote.origin.url"); got != "https://github.com/o/r.git" {
		t.Errorf("origin %q", got)
	}
	if err := gitcheck.Check(wt); err != nil {
		t.Errorf("not a plain clone: %v", err)
	}
	// The base clone is not touched: its main stays where it was.
	if got := git(t, base, "rev-parse", "main"); got == newMain {
		t.Error("the base clone's main moved")
	}
	// The agent ran in the worktree, on the branch, with main's files.
	b, _ := os.ReadFile(marker)
	real, _ := filepath.EvalSymlinks(wt)
	if want := real + "\n" + agent.StackBranch(name, 1) + "\ntwo\n"; string(b) != want {
		t.Errorf("the agent saw %q, want %q", b, want)
	}
	// Its files are the task's own.
	if _, err := os.Stat(filepath.Join(c.TaskWorktree(name), "..", "..", "data", "agent", "dev", "tasks", name, "settings.json")); err != nil {
		t.Errorf("settings: %v", err)
	}
}

// Decision 2: the worktree is a git clone --shared of the base clone. (The
// flow tests above copy the objects instead, because Plan refuses a base
// clone in a temp directory, where a test has to make one.)
func TestCreateTaskSharesTheBase(t *testing.T) {
	dir, base, newMain := taskFixture(t, "/nonexistent/claude")
	cloneArgs = []string{"--shared"}
	c := loadTaskConfig(t, dir)
	name := claimTask(t, c)
	if err := createTask(context.Background(), c, name, agent.StackBranch(name, 1), func(context.Context) (string, error) { return "tok", nil }); err != nil {
		t.Fatal(err)
	}
	wt := c.TaskWorktree(name)
	alt, _ := os.ReadFile(filepath.Join(wt, ".git", "objects", "info", "alternates"))
	real, _ := filepath.EvalSymlinks(base)
	if got := strings.TrimSpace(string(alt)); got != filepath.Join(base, ".git", "objects") && got != filepath.Join(real, ".git", "objects") {
		t.Errorf("not shared with the base clone: %q", alt)
	}
	if got := git(t, wt, "rev-parse", "HEAD"); got != newMain {
		t.Errorf("HEAD %s", got)
	}
	if err := gitcheck.Check(wt); err != nil {
		t.Error(err)
	}
}

// Decision 1: the caller cannot choose the name; a second run continues
// the same task (decision 5), and a second new task is another one.
func TestAgentRunTaskAgain(t *testing.T) {
	log := filepath.Join(t.TempDir(), "log")
	fake := filepath.Join(t.TempDir(), "claude")
	os.WriteFile(fake, []byte("#!/bin/sh\nexport GIT_CONFIG_GLOBAL=/dev/null\necho \"$(git branch --show-current) $(cat marker 2>/dev/null)\" >> "+log+"\necho seen > marker\n"), 0o755)
	dir, _, _ := taskFixture(t, fake)
	run := func(args ...string) (int, string) {
		env, _, errb := testEnv(dir)
		ghToken(&env)
		return Main(context.Background(), append([]string{"cage", "agent", "run", "--role", "dev"}, args...), env), errb.String()
	}
	if code, e := run("--task", "new"); code != 0 {
		t.Fatalf("new: %d %s", code, e)
	}
	names, _ := loadTaskConfig(t, dir).TaskNames()
	name := names[0]
	if code, e := run("--task", name); code != 0 {
		t.Fatalf("again: %d %s", code, e)
	}
	b, _ := os.ReadFile(log)
	// The second run is in the same worktree: it finds what the first left.
	if lines := strings.Split(strings.TrimSpace(string(b)), "\n"); len(lines) != 2 || lines[0] != agent.StackBranch(name, 1)+" " || lines[1] != agent.StackBranch(name, 1)+" seen" {
		t.Errorf("runs: %q", b)
	}
	if code, e := run("--task", "new"); code != 0 {
		t.Fatalf("second new: %d %s", code, e)
	}
	names, _ = loadTaskConfig(t, dir).TaskNames()
	if len(names) != 2 || !strings.HasPrefix(names[1], "00002-") {
		t.Errorf("names %v", names)
	}
	// Names that cage did not give, or that are not names.
	for _, bad := range []string{"00099-brave-otter", "mine", "../work", "00001-brave-otter/.."} {
		if code, e := run("--task", bad); code == 0 {
			t.Errorf("--task %s ran (%s)", bad, e)
		}
	}
	// A task whose worktree is gone is not made again.
	os.RemoveAll(loadTaskConfig(t, dir).TaskWorktree(name))
	if code, e := run("--task", name); code == 0 || !strings.Contains(e, "no worktree") {
		t.Errorf("removed task: %d %s", code, e)
	}
}

// Two cage agent run started at once do not take one number.
func TestAgentRunNewTasksAtOnce(t *testing.T) {
	fake := filepath.Join(t.TempDir(), "claude")
	os.WriteFile(fake, []byte("#!/bin/sh\nexit 0\n"), 0o755)
	dir, _, _ := taskFixture(t, fake)
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			env, _, errb := testEnv(dir)
			ghToken(&env)
			if code := Main(context.Background(), []string{"cage", "agent", "run", "--role", "dev", "--task", "new"}, env); code != 0 {
				t.Errorf("code %d: %s", code, errb.String())
			}
		}()
	}
	wg.Wait()
	c := loadTaskConfig(t, dir)
	names, _ := c.TaskNames()
	if len(names) != 6 {
		t.Fatalf("names %v", names)
	}
	for _, n := range names {
		if got := git(t, c.TaskWorktree(n), "branch", "--show-current"); got != agent.StackBranch(n, 1) {
			t.Errorf("%s is on %s", n, got)
		}
	}
}

// Without --task, cage agent run is as it was.
func TestAgentRunWithoutTaskIsAsBefore(t *testing.T) {
	fake := filepath.Join(t.TempDir(), "claude")
	os.WriteFile(fake, []byte("#!/bin/sh\nexit 7\n"), 0o755)
	dir, _, _ := taskFixture(t, fake)
	env, _, errb := testEnv(dir)
	if code := Main(context.Background(), []string{"cage", "agent", "run", "--role", "dev"}, env); code != 7 {
		t.Errorf("code %d, stderr %q", code, errb.String())
	}
	c := loadTaskConfig(t, dir)
	if names, _ := c.TaskNames(); len(names) != 0 {
		t.Errorf("a task was made: %v", names)
	}
	if _, err := os.Stat(filepath.Join(dir, "data", "agent", "dev", "settings.json")); err != nil {
		t.Errorf("the role's own files: %v", err)
	}
}

func TestAgentRunTaskNeedsASection(t *testing.T) {
	dir := agentFixture(t, "/nonexistent/claude")
	env, _, errb := testEnv(dir)
	if code := Main(context.Background(), []string{"cage", "agent", "run", "--role", "dev", "--task", "new"}, env); code == 0 || !strings.Contains(errb.String(), "tasks:") {
		t.Errorf("code %d, stderr %q", code, errb.String())
	}
	dir, _, _ = taskFixture(t, "/nonexistent/claude")
	env, _, errb = testEnv(dir)
	if code := Main(context.Background(), []string{"cage", "agent", "run", "--role", "dev", "--task", "new", "--dry-run"}, env); code == 0 || !strings.Contains(errb.String(), "dry-run") {
		t.Errorf("dry-run new: code %d, stderr %q", code, errb.String())
	}
	if names, _ := loadTaskConfig(t, dir).TaskNames(); len(names) != 0 {
		t.Errorf("a task was made: %v", names)
	}
}

// The guards of safeGit apply to the base clone,
// and a failed try leaves no worktree.
func TestCreateTaskRefusesAnUnsafeBase(t *testing.T) {
	dir, base, _ := taskFixture(t, "/nonexistent/claude")
	c := loadTaskConfig(t, dir)
	name := claimTask(t, c)
	git(t, base, "config", "core.fsmonitor", "touch /tmp/pwned")
	tok := func(context.Context) (string, error) { return "tok", nil }
	if err := createTask(context.Background(), c, name, agent.StackBranch(name, 1), tok); err == nil || !strings.Contains(err.Error(), "refused") && !strings.Contains(err.Error(), "not a plain clone") {
		t.Errorf("err = %v", err)
	}
	if _, err := os.Lstat(c.TaskWorktree(name)); err == nil {
		t.Error("a worktree was left")
	}
	// And one that fails half-way leaves nothing.
	git(t, base, "config", "--unset", "core.fsmonitor")
	fetchBase = func(*safeGit, string, string) error { return io.ErrUnexpectedEOF }
	if err := createTask(context.Background(), c, name, agent.StackBranch(name, 1), tok); err == nil {
		t.Error("a failed fetch went on")
	}
	if _, err := os.Lstat(c.TaskWorktree(name)); err == nil {
		t.Error("a worktree was left")
	}
	// An existing path is not taken over.
	os.MkdirAll(c.TaskWorktree(name), 0o700)
	if err := createTask(context.Background(), c, name, agent.StackBranch(name, 1), tok); err == nil || !strings.Contains(err.Error(), "exists") {
		t.Errorf("err = %v", err)
	}
}

type pullsFake map[string]string // head → the answer, of every state; none for another head, and a failure of everything when empty

// RoundTrip answers the task branches' refs (each head the fake knows), and
// their pull requests: of every state, or the open ones.
func (f pullsFake) RoundTrip(r *http.Request) (*http.Response, error) {
	code, body := 200, ""
	if len(f) == 0 {
		code, body = 500, "boom" // GitHub fails
	} else if prefix, ok := strings.CutPrefix(r.URL.Path, "/repos/o/r/git/matching-refs/heads/"); ok {
		var refs []string
		for head := range f {
			if b := strings.TrimPrefix(head, "o:"); strings.HasPrefix(b, prefix) {
				refs = append(refs, `{"ref":"refs/heads/`+b+`","object":{"sha":"h"}}`)
			}
		}
		body = "[" + strings.Join(refs, ",") + "]"
	} else if all, ok := f[r.URL.Query().Get("head")]; !ok {
		body = "[]" // a branch with no pull request
	} else if body = all; r.URL.Query().Get("state") == "open" {
		var pulls []map[string]any
		json.Unmarshal([]byte(all), &pulls)
		var open []map[string]any
		for i, p := range pulls {
			if p["state"] == "open" {
				p["number"] = i + 1
				open = append(open, p)
			}
		}
		b, _ := json.Marshal(open)
		body = string(b)
		if open == nil {
			body = "[]"
		}
	} else if r.URL.Path != "/repos/o/r/pulls" {
		code, body = 403, "no"
	}
	if r.Header.Get("Authorization") != "Bearer tok" {
		code, body = 403, "no"
	}
	return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}, Request: r}, nil
}

// Decision 4: a task goes when its pull request ended and no agent runs in
// it; not when it is open, when there is none, or when an agent runs.
func TestAgentClean(t *testing.T) {
	fake := filepath.Join(t.TempDir(), "claude")
	os.WriteFile(fake, []byte("#!/bin/sh\nexit 0\n"), 0o755)
	dir, _, _ := taskFixture(t, fake)
	var names []string
	for i := 0; i < 5; i++ {
		env, _, errb := testEnv(dir)
		ghToken(&env)
		if code := Main(context.Background(), []string{"cage", "agent", "run", "--role", "dev", "--task", "new"}, env); code != 0 {
			t.Fatal(errb.String())
		}
	}
	c := loadTaskConfig(t, dir)
	names, _ = c.TaskNames()
	merged, closed, open, none, busy := names[0], names[1], names[2], names[3], names[4]
	// Something in a worktree that would run if git ran there: it is not run.
	os.WriteFile(filepath.Join(c.TaskWorktree(merged), ".git", "config"), []byte("[core]\n\tfsmonitor = touch "+filepath.Join(dir, "PWNED")+"\n"), 0o600)
	os.Symlink(dir, filepath.Join(c.TaskWorktree(merged), "up"))
	pulls := pullsFake{}
	for name, body := range map[string]string{merged: `[{"state":"closed","merged_at":"2026-01-01T00:00:00Z","base":{"ref":"main","repo":{"default_branch":"main"}}}]`, closed: `[{"state":"closed"},{"state":"closed"}]`, open: `[{"state":"closed"},{"state":"open"}]`, none: `[]`, busy: `[{"state":"closed"}]`} {
		pulls["o:cage/"+name] = body
	}
	lock, err := c.LockTask(busy)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	clean := func(extra ...string) (string, string, int) {
		env, out, errb := testEnv(dir)
		ghToken(&env)
		env.HTTPClient = &http.Client{Transport: pulls}
		code := Main(context.Background(), append([]string{"cage", "agent", "clean"}, extra...), env)
		return out.String(), errb.String(), code
	}
	out, e, code := clean("--dry-run")
	if code != 0 {
		t.Fatalf("dry run: %d %s", code, e)
	}
	for _, name := range []string{merged, closed} {
		if !strings.Contains(out, name+"\twould remove: "+map[string]string{merged: "merged", closed: "closed without merging"}[name]) {
			t.Errorf("dry run %s: %s", name, out)
		}
	}
	for _, name := range names {
		if !c.TaskPresent(name) {
			t.Errorf("dry run removed %s", name)
		}
	}
	out, e, code = clean()
	if code != 0 {
		t.Fatalf("clean: %d %s", code, e)
	}
	for name, want := range map[string]string{merged: "removed: merged", closed: "removed: closed without merging", open: "kept: a pull request is open", none: "kept: no pull request", busy: "kept: an agent is running"} {
		if !strings.Contains(out, name+"\t"+want) {
			t.Errorf("%s: want %q in %s", name, want, out)
		}
		if gone := !c.TaskPresent(name); gone != strings.HasPrefix(want, "removed") {
			t.Errorf("%s: removed = %v", name, gone)
		}
	}
	if _, err := os.Lstat(filepath.Join(dir, "PWNED")); err == nil {
		t.Error("git ran in the worktree")
	}
	if _, err := os.Stat(dir); err != nil {
		t.Error("a link in the worktree was followed")
	}
	if matches, _ := filepath.Glob(filepath.Join(dir, "data", "agent", "*", "tasks", merged)); len(matches) != 0 {
		t.Errorf("generated files left: %v", matches)
	}
	if matches, _ := filepath.Glob(filepath.Join(dir, "data", "agent", "*", "tasks", open)); len(matches) != 1 {
		t.Errorf("the open task's files: %v", matches)
	}
	// The numbers are not given again.
	env, _, _ := testEnv(dir)
	ghToken(&env)
	if code := Main(context.Background(), []string{"cage", "agent", "run", "--role", "dev", "--task", "new"}, env); code != 0 {
		t.Fatal("new")
	}
	all, _ := loadTaskConfig(t, dir).TaskNames()
	if len(all) != 6 || !strings.HasPrefix(all[5], "00006-") {
		t.Errorf("names %v", all)
	}
	// GitHub's failure is reported, and the task stays.
	pulls = pullsFake{}
	_, e, code = clean("--task", open)
	if code == 0 || !c.TaskPresent(open) || !strings.Contains(e, open) {
		t.Errorf("failure: %d %s", code, e)
	}
}

// claimTask adds a task to the store of c and makes its claim, as cage agent
// run does for a task that waits.
func claimTask(t *testing.T, c agent.Config) string {
	t.Helper()
	s, err := openStore(c)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	tk, err := s.Add(context.Background(), "a task", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.EnsureClaim(tk.Name); err != nil {
		t.Fatal(err)
	}
	return tk.Name
}

// The store is told before the files are removed, so a failed
// store write leaves the files for the next clean, and a failed removal
// leaves an ended task whose files clean still removes.
func TestTaskCleanerTellsTheStoreFirst(t *testing.T) {
	fake := filepath.Join(t.TempDir(), "claude")
	os.WriteFile(fake, []byte("#!/bin/sh\nexit 0\n"), 0o755)
	dir, _, _ := taskFixture(t, fake)
	env, _, errb := testEnv(dir)
	ghToken(&env)
	if code := Main(context.Background(), []string{"cage", "agent", "run", "--role", "dev", "--task", "new"}, env); code != 0 {
		t.Fatal(errb.String())
	}
	c := loadTaskConfig(t, dir)
	names, _ := c.TaskNames()
	name := names[0]
	store, err := openStore(c)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	tk, err := store.Get(context.Background(), name)
	if err != nil {
		t.Fatal(err)
	}
	tc := taskCleaner{agent: c, store: store}
	// A developer runs: left alone.
	lock, err := c.LockTask(name)
	if err != nil {
		t.Fatal(err)
	}
	if done, err := tc.Clean(context.Background(), tk, state.Merged); done || err != nil || !c.TaskPresent(name) {
		t.Fatalf("busy: done=%v err=%v", done, err)
	}
	lock.Close()
	// The store cannot be written: the files stay, and the task is not ended.
	closed, err := openStore(c)
	if err != nil {
		t.Fatal(err)
	}
	closed.Close()
	if _, err := (taskCleaner{agent: c, store: closed}).Clean(context.Background(), tk, state.Merged); err == nil || !c.TaskPresent(name) {
		t.Fatalf("a failed store write removed the files: %v", err)
	}
	if done, err := tc.Clean(context.Background(), tk, state.Merged); !done || err != nil || c.TaskPresent(name) {
		t.Fatalf("done=%v err=%v", done, err)
	}
	if got, _ := store.Get(context.Background(), name); got.State != state.Merged {
		t.Fatalf("state %s", got.State)
	}
}

// The planner's clone of main is detached,
// with no branch of its own, and only origin/main left.
func TestCloneOfMainDetached(t *testing.T) {
	dir, _, newMain := taskFixture(t, "/nonexistent/claude")
	c := loadTaskConfig(t, dir)
	parent := t.TempDir()
	if err := os.Chmod(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(parent, "plan")
	if err := cloneOfMain(context.Background(), c.Tasks.Repository, c.Tasks.Base, dest, "", func(context.Context) (string, error) { return "tok", nil }); err != nil {
		t.Fatal(err)
	}
	if got := git(t, dest, "rev-parse", "HEAD"); got != newMain {
		t.Errorf("HEAD %s, want %s", got, newMain)
	}
	if got := git(t, dest, "branch", "--show-current"); got != "" {
		t.Errorf("on branch %q", got)
	}
	if got := git(t, dest, "for-each-ref", "--format=%(refname)"); got != "refs/remotes/origin/main" {
		t.Errorf("refs %q", got)
	}
}
