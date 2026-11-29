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

// Decision 1: cage names the task, and the name has the form.
func TestTaskNamesAreCages(t *testing.T) {
	c := taskConfig(t)
	name, err := c.ClaimTask()
	if err != nil {
		t.Fatal(err)
	}
	if name != taskName(1) || !strings.HasPrefix(name, "00001-") || !ValidTaskName(name) {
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
		if !ValidTaskName(taskName(n)) {
			t.Fatalf("taskName(%d) = %q", n, taskName(n))
		}
	}
	if seven := taskName(7); seven != taskName(7) || seven == taskName(8) {
		t.Error("a name must follow from its number alone, and differ from the next")
	}
}

// Two that start at once never take the same one.
func TestClaimsAreAtomic(t *testing.T) {
	c := taskConfig(t)
	const n = 40
	var wg sync.WaitGroup
	names := make(chan string, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			name, err := c.ClaimTask()
			if err != nil {
				t.Error(err)
				return
			}
			names <- name
		}()
	}
	wg.Wait()
	close(names)
	seen := map[string]bool{}
	nums := map[string]bool{}
	for name := range names {
		if seen[name] {
			t.Errorf("%s was claimed twice", name)
		}
		seen[name] = true
		nums[name[:5]] = true
	}
	if len(seen) != n || len(nums) != n {
		t.Errorf("%d names, %d numbers, want %d", len(seen), len(nums), n)
	}
}

// A number is not used again, also after the task is removed.
func TestANumberIsNotReused(t *testing.T) {
	c := taskConfig(t)
	a, _ := c.ClaimTask()
	lock, err := c.LockTask(a)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.RemoveTask(a); err != nil {
		t.Fatal(err)
	}
	lock.Close()
	b, err := c.ClaimTask()
	if err != nil || b == a || b[:5] != "00002" {
		t.Errorf("after %s: %q, %v", a, b, err)
	}
	names, _ := c.TaskNames()
	if len(names) != 2 || names[0] != a {
		t.Errorf("names %v", names)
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
	if _, err := c.ClaimTask(); err == nil {
		t.Error("a config with no tasks: section claimed a task")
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
	a, _ := c.ClaimTask()
	b, _ := c.ClaimTask()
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
	name, _ := c.ClaimTask()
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
	name, _ = c.ClaimTask()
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
	name, _ := c.ClaimTask()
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

// ADR-036: a pull request keeps one task, and two pull requests never share
// one.
func TestAPullRequestKeepsItsTask(t *testing.T) {
	c := taskConfig(t)
	a, err := c.ClaimTaskFor("o/r#1")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := c.ClaimTaskFor("o/r#2")
	again, _ := c.ClaimTaskFor("o/r#1")
	if a == b || a != again {
		t.Errorf("o/r#1 got %s and then %s, o/r#2 got %s", a, again, b)
	}
	// o/r#1 must not match o/r#12.
	if twelve, _ := c.ClaimTaskFor("o/r#12"); twelve == a {
		t.Errorf("o/r#12 got the task of o/r#1")
	}
	tasks, err := c.PullTasks()
	if err != nil || tasks[a] != "o/r#1" || tasks[b] != "o/r#2" || len(tasks) != 3 {
		t.Errorf("tasks %v, err %v", tasks, err)
	}
	// A task of another kind (a developer's) is not a pull request's.
	dev, _ := c.ClaimTask()
	if tasks, _ := c.PullTasks(); tasks[dev] != "" {
		t.Errorf("%s has a pull request: %v", dev, tasks)
	}
	// Removing the task's files keeps the claim, and so the name.
	if err := c.RemoveTask(a); err != nil {
		t.Fatal(err)
	}
	if name, _ := c.ClaimTaskFor("o/r#1"); name != a {
		t.Errorf("o/r#1 got %s after its task was removed, want %s", name, a)
	}
}
