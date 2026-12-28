package agent

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/yagihash/cage/internal/proxy"
)

func taskConfig(t *testing.T) Config {
	t.Helper()
	dir := t.TempDir()
	data := filepath.Join(dir, "data")
	if err := os.MkdirAll(data, 0o700); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "proxy.yaml"), []byte("ca_dir: ca\nroles:\n  dev: {listen: 127.0.0.1:18091}\n  reviewer: {listen: 127.0.0.1:18092}\n"), 0o600)
	yaml := "proxy: proxy.yaml\nworktree: worktrees/dev\ndata_dir: data\ntasks:\n  repository: o/r\n  base: repos/o/r\n"
	os.WriteFile(filepath.Join(dir, "agent.yaml"), []byte(yaml), 0o600)
	c, err := LoadConfig(filepath.Join(dir, "agent.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// claimN makes the claim of task number n, as cage agent run does for a name
// the state store gave.
func claimN(t *testing.T, c Config, n int) string {
	t.Helper()
	name := TaskName(n)
	if err := c.EnsureClaim(name); err != nil {
		t.Fatal(err)
	}
	return name
}

// The name has the form, and its words are chosen at
// random.
func TestTaskNamesAreCages(t *testing.T) {
	c := taskConfig(t)
	name := claimN(t, c, 1)
	if !strings.HasPrefix(name, "00001-") || !ValidTaskName(name) {
		t.Errorf("first name %q", name)
	}
	if got := TaskBranch(name); got != "cage/"+name {
		t.Errorf("branch %q", got)
	}
	if got := c.TaskWorktree(name); got != filepath.Join(c.dir, "worktrees", name) {
		t.Errorf("worktree %q", got)
	}
	for _, bad := range []string{"", "new", "42-brave-otter", "00042-brave", "00042-Brave-otter", "00042-brave-otter/../x", "../00042-brave-otter", "00042-brave-otter-x", "0004a-brave-otter"} {
		if ValidTaskName(bad) {
			t.Errorf("%q is taken as a task name", bad)
		}
	}
	for n := 1; n < 2000; n++ {
		if !ValidTaskName(TaskName(n)) {
			t.Fatalf("TaskName(%d) = %q", n, TaskName(n))
		}
	}
	words := map[string]bool{}
	for range 20 {
		words[strings.TrimPrefix(TaskName(1), "00001-")] = true
	}
	if len(words) < 2 {
		t.Errorf("task 1 got the same words 20 times: %v", words)
	}
}

// A claim is kept after the task is removed, and making it again is not an
// error (the state store may name a task whose directory is there).
func TestClaimsStay(t *testing.T) {
	c := taskConfig(t)
	a := claimN(t, c, 1)
	lock, err := c.LockTask(a)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.RemoveTask(a); err != nil {
		t.Fatal(err)
	}
	lock.Close()
	if err := c.EnsureClaim(a); err != nil {
		t.Errorf("a second claim of %s: %v", a, err)
	}
	b := claimN(t, c, 2)
	names, _ := c.TaskNames()
	if len(names) != 2 || names[0] != a || names[1] != b {
		t.Errorf("names %v", names)
	}
	if err := c.EnsureClaim("../x"); err == nil {
		t.Error("a bad name was claimed")
	}
}

func TestTasksConfig(t *testing.T) {
	for _, tc := range []struct{ yaml, want string }{
		{"tasks: {repository: o/r}\n", "go together"},
		{"tasks: {base: b}\n", "go together"},
		{"tasks: {repository: '-o/r --x', base: b}\n", "not owner/name"},
	} {
		dir := t.TempDir()
		os.WriteFile(filepath.Join(dir, "agent.yaml"), []byte("proxy: p.yaml\nworktree: w\n"+tc.yaml), 0o600)
		if _, err := LoadConfig(filepath.Join(dir, "agent.yaml")); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v", tc.yaml, err)
		}
	}
	c, _ := setup(t, "proxy: proxy.yaml\nworktree: work\n")
	if _, err := c.ForTask("00001-brave-otter"); err == nil {
		t.Error("a config with no tasks: section made a task")
	}
	c = taskConfig(t)
	if _, err := c.ForTask("../x"); err == nil {
		t.Error("a bad name was taken")
	}
	// Without --task, nothing changes: the worktree is agent.yaml's.
	if c.Worktree != filepath.Join(c.dir, "worktrees", "dev") || c.Task() != "" {
		t.Errorf("worktree %q task %q", c.Worktree, c.Task())
	}
}

// Decision 3: each task has its own generated files, apart from the other
// tasks' and from the role's own, and they go with the task.
func TestGeneratedFilesArePerTask(t *testing.T) {
	c := taskConfig(t)
	p := mustProxy(t, c)
	a, b := claimN(t, c, 1), claimN(t, c, 2)
	var dirs []string
	for _, name := range []string{a, b} {
		tc, err := c.ForTask(name)
		if err != nil {
			t.Fatal(err)
		}
		l, err := Plan(tc, p, "dev", "/private/tmp/cage.x", nil)
		if err != nil {
			t.Fatal(err)
		}
		if l.Worktree != c.TaskWorktree(name) {
			t.Errorf("worktree %q", l.Worktree)
		}
		if want := filepath.Join(c.dataRoot(), "agent", "dev", "tasks", name); l.Dir != want {
			t.Errorf("dir %q, want %q", l.Dir, want)
		}
		if !strings.Contains(string(l.Settings), name) || strings.Contains(string(l.Settings), "worktrees/dev\"") {
			t.Errorf("the settings of %s are not the task's", name)
		}
		if err := Write(l); err != nil {
			t.Fatal(err)
		}
		dirs = append(dirs, l.Dir)
	}
	own, _ := Plan(c, p, "dev", "/private/tmp/cage.x", nil)
	if own.Dir == dirs[0] || own.Dir == dirs[1] || dirs[0] == dirs[1] || own.Cache == "" {
		t.Errorf("shared dirs: %q %q %q", own.Dir, dirs[0], dirs[1])
	}
	// The other role's too.
	rev, _ := c.ForTask(a)
	rl, _ := Plan(rev, p, "reviewer", "/private/tmp/cage.x", nil)
	Write(rl)
	if len(c.taskFileDirs(a)) != 2 || len(c.taskFileDirs(b)) != 1 {
		t.Errorf("files of %s: %v, of %s: %v", a, c.taskFileDirs(a), b, c.taskFileDirs(b))
	}
	// Removed with the task; the others stay.
	os.MkdirAll(c.TaskWorktree(a), 0o700)
	if err := c.RemoveTask(a); err != nil {
		t.Fatal(err)
	}
	if c.TaskPresent(a) || !c.TaskPresent(b) {
		t.Errorf("present: %s %v, %s %v", a, c.TaskPresent(a), b, c.TaskPresent(b))
	}
	if _, err := os.Stat(dirs[1]); err != nil {
		t.Errorf("the other task's files: %v", err)
	}
}

func mustProxy(t *testing.T, c Config) proxy.Config {
	t.Helper()
	p, err := proxy.LoadConfig(c.Proxy)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// Decision 4: removing never follows a link out of the worktree, and takes
// only the task's own places.
func TestRemoveTaskStaysInsideTheTask(t *testing.T) {
	c := taskConfig(t)
	outside := filepath.Join(t.TempDir(), "keep")
	os.MkdirAll(outside, 0o700)
	os.WriteFile(filepath.Join(outside, "f"), []byte("x"), 0o600)
	name := claimN(t, c, 1)
	wt := c.TaskWorktree(name)
	os.MkdirAll(wt, 0o700)
	os.Symlink(outside, filepath.Join(wt, "link"))
	os.MkdirAll(filepath.Join(wt, "ro", "sub"), 0o700)
	if err := c.RemoveTask(name); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(outside, "f")); err != nil {
		t.Errorf("a link was followed: %v", err)
	}
	if _, err := os.Lstat(wt); err == nil {
		t.Error("the worktree is still there")
	}
	// The worktree itself a link: the link goes, not its target.
	name = claimN(t, c, 2)
	os.Symlink(outside, c.TaskWorktree(name))
	if err := c.RemoveTask(name); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(outside, "f")); err != nil {
		t.Errorf("the worktree link was followed: %v", err)
	}
	if err := c.RemoveTask("../../x"); err == nil {
		t.Error("a bad name was removed")
	}
}

// One agent in a task at a time; a task with an agent is not removed.
func TestATaskLocksWhileAnAgentRuns(t *testing.T) {
	c := taskConfig(t)
	name := claimN(t, c, 3)
	l1, err := c.LockTask(name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.LockTask(name); !errors.Is(err, ErrTaskBusy) {
		t.Errorf("second lock: %v", err)
	}
	l1.Close()
	l2, err := c.LockTask(name)
	if err != nil {
		t.Fatalf("after the first ended: %v", err)
	}
	l2.Close()
	if _, err := c.LockTask("00099-brave-otter"); err == nil {
		t.Error("a task that was never claimed was locked")
	}
}

// A probe reports a held lock, and frees it again.
func TestTaskLockedReportsAHeldLock(t *testing.T) {
	c := taskConfig(t)
	name := claimN(t, c, 4)
	if locked, err := c.TaskLocked(name); locked || err != nil {
		t.Fatalf("a free task: %v, %v", locked, err)
	}
	l, err := c.LockTask(name)
	if err != nil {
		t.Fatal(err)
	}
	if locked, err := c.TaskLocked(name); !locked || err != nil {
		t.Errorf("a held task: %v, %v", locked, err)
	}
	l.Close()
	if locked, _ := c.TaskLocked(name); locked {
		t.Error("a released task is locked")
	}
}

// An agent that starts together with probes is never refused because of them.
func TestTaskLockedNeverRefusesAStartingAgent(t *testing.T) {
	c := taskConfig(t)
	name := claimN(t, c, 5)
	for i := 0; i < 200; i++ {
		var wg sync.WaitGroup
		start := make(chan struct{})
		for j := 0; j < 4; j++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				if _, err := c.TaskLocked(name); err != nil {
					t.Errorf("probe: %v", err)
				}
			}()
		}
		var l *os.File
		var lerr error
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			l, lerr = c.LockTask(name)
		}()
		close(start)
		wg.Wait()
		if lerr != nil {
			t.Fatalf("round %d: the agent was refused: %v", i, lerr)
		}
		l.Close()
	}
}

// One rule tells a task's branch, in either form.
func TestTaskOfBranch(t *testing.T) {
	const name = "00042-brave-otter"
	for branch, want := range map[string]bool{
		TaskBranch(name):        true,
		StackBranch(name, 1):    true,
		StackBranch(name, 12):   true,
		"cage/" + name + "/0":   false,
		"cage/" + name + "/01":  false,
		"cage/" + name + "/2/x": false,
		"cage/" + name + "/x":   false,
		"cage/" + name + "/":    false,
		"cage/" + name + "-2":   false,
		"cage/00042-brave":      false,
		"feat/" + name:          false,
		"cage/" + name + "/-1":  false,
		"cage/" + name + "/1 ":  false,
	} {
		got, ok := TaskOfBranch(branch)
		if ok != want || ok && got != name {
			t.Errorf("TaskOfBranch(%q) = %q, %v; want %v", branch, got, ok, want)
		}
		if IsTaskBranch(name, branch) != want || IsTaskBranch("00043-brave-otter", branch) {
			t.Errorf("IsTaskBranch(%q) is not %v", branch, want)
		}
	}
}

// A task's developer streams go with it; another task's stay.
func TestRemoveTaskRemovesItsStreams(t *testing.T) {
	c := taskConfig(t)
	name, other := claimN(t, c, 1), claimN(t, c, 2)
	dir := filepath.Join(c.StateDir(), "sessions")
	os.MkdirAll(dir, 0o700)
	mine := []string{name + "-20261205T054544.650549000Z.jsonl", name + "-20261205T054544.650549000Z.stderr", name + "-20261201T000000.000000000Z.json"}
	theirs := other + "-20261205T054544.650549000Z.jsonl"
	for _, f := range append(mine, theirs) {
		os.WriteFile(filepath.Join(dir, f), []byte("{}"), 0o600)
	}
	if err := c.RemoveTask(name); err != nil {
		t.Fatal(err)
	}
	for _, f := range mine {
		if _, err := os.Lstat(filepath.Join(dir, f)); err == nil {
			t.Errorf("%s is still there", f)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, theirs)); err != nil {
		t.Errorf("another task's stream went: %v", err)
	}
}

// The streams are removed before what is kept beside them.
func TestSessionFilesListTheStreamsFirst(t *testing.T) {
	c := Config{DataDir: t.TempDir()}
	dir := filepath.Join(c.StateDir(), "sessions")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"20261205T000000.000000000Z.extra-model", "20261205T000000.000000000Z.jsonl", "20261206T000000.000000000Z.extra-model", "20261206T000000.000000000Z.jsonl"} {
		if err := os.WriteFile(filepath.Join(dir, "00001-a-"+f), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got := c.sessionFiles("00001-a")
	if len(got) != 4 || !strings.HasSuffix(got[0], ".jsonl") || !strings.HasSuffix(got[1], ".jsonl") {
		t.Errorf("in the order %v", got)
	}
}
