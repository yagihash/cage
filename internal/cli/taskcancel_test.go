package cli

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// cage task cancel --force cancels a running task: its open pull requests
// are closed with a comment, the top of the stack first, and its worktree
// is removed. Run again, it closes nothing more and still succeeds.
func TestForceCancelRunningTask(t *testing.T) {
	dir, _, _ := taskFixture(t, fakeClaude(t))
	c := loadTaskConfig(t, dir)
	added, _, _ := cageTask(t, dir, "", "add", "too long")
	name := strings.TrimSpace(added)
	if e, code := runAgentTask(t, dir, "--task", name); code != 0 {
		t.Fatal(e)
	}
	// cage agent run kept its pid in the task's lock (here, the test's
	// own: it ran in this process).
	if pid, err := c.TaskRunner(name); err != nil || pid != os.Getpid() {
		t.Errorf("runner = %d, %v", pid, err)
	}
	var mu sync.Mutex
	var writes []string
	closed := map[string]bool{}
	gh := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		mu.Lock()
		defer mu.Unlock()
		body := "[]"
		switch {
		case r.URL.Path == "/repos/o/r/git/matching-refs/heads/cage/"+name:
			body = `[{"ref":"refs/heads/cage/` + name + `/1","object":{"sha":"a1"}},{"ref":"refs/heads/cage/` + name + `/2","object":{"sha":"a2"}}]`
		case r.URL.Path == "/repos/o/r/pulls" && r.URL.Query().Get("state") == "all" && r.URL.Query().Get("head") == "o:cage/"+name+"/1":
			// An earlier pull request of the first branch merged.
			body = `[{"number":8,"state":"closed","merged_at":"2026-12-01T00:00:00Z","base":{"ref":"main","repo":{"default_branch":"main"}}}]`
		case r.URL.Path == "/repos/o/r/pulls" && r.URL.Query().Get("state") == "all":
		case r.URL.Path == "/repos/o/r/pulls" && r.URL.Query().Get("head") == "o:cage/"+name+"/1" && !closed["9"]:
			body = `[{"number":9,"head":{"sha":"a1"},"base":{"ref":"main"}}]`
		case r.URL.Path == "/repos/o/r/pulls" && r.URL.Query().Get("head") == "o:cage/"+name+"/2" && !closed["10"]:
			body = `[{"number":10,"head":{"sha":"a2"},"base":{"ref":"cage/` + name + `/1"}}]`
		case r.Method != http.MethodGet:
			b, _ := io.ReadAll(r.Body)
			writes = append(writes, r.Method+" "+r.URL.Path+" "+string(b))
			if r.Method == http.MethodPatch {
				closed[r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]] = true
			}
			body = "{}"
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{"Content-Type": {"application/json"}}}, nil
	})
	cancel := func() (string, string, int) {
		env, out, errb := testEnv(dir)
		ghToken(&env)
		env.HTTPClient = &http.Client{Transport: gh}
		code := Main(context.Background(), []string{"cage", "task", "cancel", name, "--force"}, env)
		return out.String(), errb.String(), code
	}
	out, e, code := cancel()
	if code != 0 {
		t.Fatalf("force cancel: %d %s", code, e)
	}
	if !strings.Contains(out, name+"\tclosed o/r#10\n"+name+"\tclosed o/r#9\n") || !strings.Contains(out, name+"\tcancelled (was running)\n") {
		t.Errorf("out %q", out)
	}
	if !strings.Contains(out, name+"\twarning: a pull request of cage/"+name+"/1 merged;") || strings.Contains(out, "of cage/"+name+"/2 merged") {
		t.Errorf("no warning of the merged one: %q", out)
	}
	if len(writes) != 4 || !strings.HasPrefix(writes[0], "PATCH /repos/o/r/pulls/10 ") || !strings.HasPrefix(writes[1], "POST /repos/o/r/issues/10/comments ") || !strings.Contains(writes[1], "cage task cancel --force "+name) || !strings.HasPrefix(writes[2], "PATCH /repos/o/r/pulls/9 ") {
		t.Errorf("writes %q", writes)
	}
	if show, _, _ := cageTask(t, dir, "", "show", name); !strings.Contains(show, "state: cancelled\n") {
		t.Errorf("show %q", show)
	}
	if _, err := os.Lstat(c.TaskWorktree(name)); err == nil {
		t.Error("the worktree stayed")
	}
	if e, code := runAgentTask(t, dir, "--task", name); code == 0 {
		t.Errorf("a cancelled task ran: %s", e)
	}
	writes = nil
	if out, e, code := cancel(); code != 0 || len(writes) != 0 || !strings.Contains(out, "cancelled (was cancelled)") {
		t.Errorf("again: %d %q %q %q", code, out, e, writes)
	}
	// Without --force, a started task is refused with the way to do it.
	other, _, _ := cageTask(t, dir, "", "add", "other")
	name2 := strings.TrimSpace(other)
	runAgentTask(t, dir, "--task", name2)
	if _, e, code := cageTask(t, dir, "", "cancel", name2); code == 0 || !strings.Contains(e, "--force") {
		t.Errorf("cancel of a running task: %d %q", code, e)
	}
}

// stopRunner sends SIGTERM to the run that holds the task's lock, and
// returns once the lock is free.
func TestStopRunner(t *testing.T) {
	dir, _, _ := taskFixture(t, fakeClaude(t))
	c := loadTaskConfig(t, dir)
	const name = "00042-brave-otter"
	if err := c.EnsureClaim(name); err != nil {
		t.Fatal(err)
	}
	lock, err := c.LockTask(name)
	if err != nil {
		t.Fatal(err)
	}
	child := exec.Command("sleep", "60")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	lock.Truncate(0)
	lock.WriteAt([]byte(strconv.Itoa(child.Process.Pid)+"\n"), 0)
	// The child stands for cage agent run: the lock is let go as it ends.
	go func() { child.Wait(); lock.Close() }()
	runs, poll := isRunner, runnerPoll
	isRunner = func(_ context.Context, pid int, n string) bool { return pid == child.Process.Pid && n == name }
	runnerPoll = 10 * time.Millisecond
	defer func() { isRunner, runnerPoll = runs, poll }()
	var out strings.Builder
	if err := stopRunner(context.Background(), c, name, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "stopping its developer (pid "+strconv.Itoa(child.Process.Pid)+")") {
		t.Errorf("out %q", out.String())
	}
	if busy, _ := c.TaskLocked(name); busy {
		t.Error("the lock is held")
	}
	// A task never started here has no lock to wait for.
	if err := stopRunner(context.Background(), c, "00043-calm-heron", &out); err != nil {
		t.Error(err)
	}
}

// runsTask takes cage agent run's command line for the task in each form
// of --task, and nothing else.
func TestRunsTask(t *testing.T) {
	const name = "00042-brave-otter"
	for cmd, want := range map[string]bool{
		"/bin/cage agent run --config a.yaml --role developer --task " + name + " --pausable -- -p x": true,
		"cage agent run --task " + name:                        true,
		"cage agent run --task=" + name:                        true,
		"cage agent run -task " + name:                         true,
		"cage agent run --config a.yaml --role dev --task new": true,
		"cage agent run --task 00043-calm-heron":               false,
		"cage agent run -- --task " + name:                     false,
		"cage review --task " + name:                           false,
		"sleep 60":                                             false,
	} {
		if got := runsTask(strings.Fields(cmd), name); got != want {
			t.Errorf("%q: %v", cmd, got)
		}
	}
}

// A task that never started has no branches: --force cancels it without
// asking GitHub.
func TestForceCancelWaitingTask(t *testing.T) {
	dir, _, _ := taskFixture(t, fakeClaude(t))
	added, _, _ := cageTask(t, dir, "", "add", "never started")
	name := strings.TrimSpace(added)
	env, out, errb := testEnv(dir)
	env.GH = func(context.Context, ...string) ([]byte, error) { return nil, errors.New("not logged in") }
	if code := Main(context.Background(), []string{"cage", "task", "cancel", "--force", name}, env); code != 0 || !strings.Contains(out.String(), "cancelled (was waiting)") {
		t.Errorf("%d %q %q", code, out.String(), errb.String())
	}
	if _, e, code := cageTask(t, dir, "", "cancel", "--force", "00099-no-task"); code == 0 || !strings.Contains(e, "no such task") {
		t.Errorf("no such task: %d %q", code, e)
	}
}

// A plain cancel of a task that waits for a design decision removes its
// worktree; cage agent clean removes what is left of a cancelled task
// without asking GitHub.
func TestCancelRemovesTheWorktree(t *testing.T) {
	dir, _, _ := taskFixture(t, fakeClaude(t))
	c := loadTaskConfig(t, dir)
	s, err := openStore(c)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var names []string
	for range 2 {
		added, _, _ := cageTask(t, dir, "", "add", "asks")
		name := strings.TrimSpace(added)
		if e, code := runAgentTask(t, dir, "--task", name); code != 0 {
			t.Fatal(e)
		}
		if err := s.AskDesign(context.Background(), name, "A or B?"); err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
	}
	if out, e, code := cageTask(t, dir, "", "cancel", names[0]); code != 0 || out != names[0]+"\tcancelled\n" {
		t.Fatalf("cancel: %d %q %q", code, out, e)
	}
	if c.TaskPresent(names[0]) {
		t.Error("the worktree of the cancelled task stayed")
	}
	// Cancelled with its files left (as before this fix): clean removes them.
	if err := s.Cancel(context.Background(), names[1]); err != nil {
		t.Fatal(err)
	}
	env, out, errb := testEnv(dir)
	ghToken(&env)
	env.HTTPClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		t.Errorf("GitHub was asked: %s", r.URL)
		return nil, errors.New("no")
	})}
	if code := Main(context.Background(), []string{"cage", "agent", "clean"}, env); code != 0 || !strings.Contains(out.String(), names[1]+"\tremoved: cancelled\n") {
		t.Errorf("clean: %d %q %q", code, out.String(), errb.String())
	}
	if c.TaskPresent(names[1]) {
		t.Error("clean left the cancelled task's files")
	}
}
