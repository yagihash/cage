package agent

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
)

// Tasks is the tasks: section of agent.yaml (ADR-035): where cage makes a
// task's worktree from.
type Tasks struct {
	// Repository is the GitHub repository, owner/name. A task's origin is
	// https://github.com/<Repository>.git.
	Repository string `yaml:"repository"`
	// Base is the repository's base clone (ADR-028). The sandbox reads its
	// objects, which allow_read must open.
	Base string `yaml:"base"`
	// Worktrees is the directory the tasks' worktrees go in. Empty means
	// the directory of worktree.
	Worktrees string `yaml:"worktrees"`
}

// BranchPrefix starts the name of every task's branch.
const BranchPrefix = "cage/"

// TaskNew is the --task value that asks for a new task.
const TaskNew = "new"

var (
	taskNamePattern = regexp.MustCompile(`^[0-9]{5,}-[a-z]+-[a-z]+$`)
	tasksRepoRegexp = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9._-]+$`)
)

// ValidTaskName reports whether s is a task's name as cage makes it: five
// or more digits, an adjective and a noun.
func ValidTaskName(s string) bool { return taskNamePattern.MatchString(s) }

// TaskBranch is the branch of the task name.
func TaskBranch(name string) string { return BranchPrefix + name }

var adjectives = []string{"agile", "amber", "bold", "brave", "bright", "calm", "clever", "cosmic", "crisp", "daring", "eager", "fancy",
	"fierce", "gentle", "golden", "happy", "humble", "jolly", "keen", "kind", "lively", "lucky", "mellow", "merry",
	"mighty", "nimble", "noble", "plucky", "proud", "quick", "quiet", "rapid", "sharp", "shiny", "silent", "smooth",
	"snowy", "steady", "sunny", "swift", "tidy", "vivid", "warm", "wild", "wise", "witty", "young", "zesty"}

var nouns = []string{"albatross", "badger", "beaver", "bison", "condor", "coyote", "crane", "dolphin", "eagle", "falcon", "ferret", "finch",
	"gecko", "heron", "ibis", "jackal", "koala", "lemur", "lynx", "marten", "narwhal", "newt", "ocelot", "orca",
	"otter", "owl", "panda", "parrot", "pelican", "puffin", "quail", "raven", "salmon", "seal", "sparrow", "stork",
	"swan", "tapir", "toucan", "turtle", "viper", "walrus", "weasel", "wolf", "wombat", "yak", "zebra"}

// taskName makes the name of task number n. The words follow from the
// number, so that the number alone decides the name: two cage agent run that
// pick one number make one name, and only one can create it.
func taskName(n int) string {
	h := sha256.Sum256([]byte(strconv.Itoa(n)))
	a := binary.BigEndian.Uint32(h[0:4])
	b := binary.BigEndian.Uint32(h[4:8])
	return fmt.Sprintf("%05d-%s-%s", n, adjectives[int(a%uint32(len(adjectives)))], nouns[int(b%uint32(len(nouns)))])
}

// dataRoot is where the generated files and the tasks' state go: data_dir,
// or agent.yaml's directory.
func (c Config) dataRoot() string {
	if c.DataDir != "" {
		return realPath(c.DataDir)
	}
	return c.dir
}

// taskClaims is the directory of the claimed task names. It is under
// state/, where the sandbox cannot read (ADR-012). A name stays there after
// the task is removed, so that no number is used twice: a branch name that
// comes back would reach an old pull request (ADR-035).
func (c Config) taskClaims() string { return filepath.Join(c.dataRoot(), "state", "tasks") }

// worktreesDir is the directory of the tasks' worktrees.
func (c Config) worktreesDir() string {
	if c.Tasks.Worktrees != "" {
		return c.Tasks.Worktrees
	}
	return filepath.Dir(c.Worktree)
}

// HasTasks reports whether agent.yaml says where tasks come from.
func (c Config) HasTasks() bool { return c.Tasks.Repository != "" && c.Tasks.Base != "" }

// TaskWorktree is where the worktree of the task name is.
func (c Config) TaskWorktree(name string) string { return filepath.Join(c.worktreesDir(), name) }

// ForTask returns c as it is for the task name: the task's worktree is the
// agent's, and its generated files are the task's own (ADR-035).
func (c Config) ForTask(name string) (Config, error) {
	if !c.HasTasks() {
		return c, errors.New("agent.yaml has no tasks: section (repository and base)")
	}
	if !ValidTaskName(name) {
		return c, fmt.Errorf("%q is not a task name (like 00042-brave-otter)", name)
	}
	c.Worktree = c.TaskWorktree(name)
	c.task = name
	return c, nil
}

// Task is the task name c is for, or "".
func (c Config) Task() string { return c.task }

// ClaimTask takes the next free task number and returns the task's name.
// The claim is making the directory of the name, which only one process can
// do: two that pick one number make one name, and the one that fails takes
// the next number.
func (c Config) ClaimTask() (string, error) {
	if !c.HasTasks() {
		return "", errors.New("agent.yaml has no tasks: section (repository and base)")
	}
	dir := c.taskClaims()
	if err := ensurePrivateDir(dir); err != nil {
		return "", err
	}
	for {
		n, err := nextTaskNumber(dir)
		if err != nil {
			return "", err
		}
		name := taskName(n)
		err = os.Mkdir(filepath.Join(dir, name), 0o700)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		return name, nil
	}
}

// nextTaskNumber is one more than the highest number in dir.
func nextTaskNumber(dir string) (int, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, err
	}
	max := 0
	for _, e := range entries {
		num, _, _ := strings.Cut(e.Name(), "-")
		if n, err := strconv.Atoi(num); err == nil && n > max {
			max = n
		}
	}
	return max + 1, nil
}

// TaskNames lists the claimed task names, the oldest first.
func (c Config) TaskNames() ([]string, error) {
	entries, err := os.ReadDir(c.taskClaims())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() && ValidTaskName(e.Name()) {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	return names, nil
}

// ErrTaskBusy means an agent runs in the task.
var ErrTaskBusy = errors.New("an agent is running in the task")

// LockTask takes the task's lock for as long as the returned file is open:
// one agent runs in a task at a time, and a task is not removed under a
// running agent. The lock is the kernel's: it ends with the process that
// holds it, so a crash leaves nothing to clean up. The agent does not
// inherit it.
func (c Config) LockTask(name string) (*os.File, error) {
	if !ValidTaskName(name) {
		return nil, fmt.Errorf("%q is not a task name", name)
	}
	dir := filepath.Join(c.taskClaims(), name)
	if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() {
		return nil, fmt.Errorf("no task %s (cage names tasks itself: use --task new)", name)
	}
	f, err := os.OpenFile(filepath.Join(dir, "lock"), os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("%s: %w", name, ErrTaskBusy)
		}
		return nil, err
	}
	return f, nil
}

// TaskPresent reports whether the task still has a worktree or generated
// files.
func (c Config) TaskPresent(name string) bool {
	if _, err := os.Lstat(c.TaskWorktree(name)); err == nil {
		return true
	}
	return len(c.taskFileDirs(name)) > 0
}

// taskFileDirs are the task's generated files, one directory per role.
func (c Config) taskFileDirs(name string) []string {
	dirs, _ := filepath.Glob(filepath.Join(c.dataRoot(), "agent", "*", "tasks", name))
	return dirs
}

// RemoveTask removes the task's worktree and its generated files. It never
// runs git: the worktree was the agent's, and is not trusted (ADR-030). The
// caller holds the task's lock. The claim stays.
func (c Config) RemoveTask(name string) error {
	if !ValidTaskName(name) {
		return fmt.Errorf("%q is not a task name", name)
	}
	var errs []error
	// RemoveAll on a symbolic link removes the link, not what it names.
	for _, d := range append([]string{c.TaskWorktree(name)}, c.taskFileDirs(name)...) {
		if err := os.RemoveAll(d); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// pullFile, in a task's claim, names the pull request the task reviews. A
// review is per pull request, so a pull request keeps one task for as long
// as it is open, and the next head of it reuses the worktree (ADR-036).
const pullFile = "pull"

// ClaimTaskFor returns the task that reviews pull, "owner/name#N": the one
// it already has, or a new one claimed for it. A claim is never removed, so
// the name is the pull request's for good.
func (c Config) ClaimTaskFor(pull string) (string, error) {
	if pull == "" || strings.ContainsAny(pull, "\n\r") {
		return "", fmt.Errorf("%q is not a pull request", pull)
	}
	tasks, err := c.PullTasks()
	if err != nil {
		return "", err
	}
	for name, p := range tasks {
		if p == pull {
			return name, nil
		}
	}
	name, err := c.ClaimTask()
	if err != nil {
		return "", err
	}
	if err := writeFile(filepath.Join(c.taskClaims(), name, pullFile), []byte(pull), 0o600); err != nil {
		return "", err
	}
	return name, nil
}

// PullTasks lists the tasks that review a pull request, by name, with the
// pull request ("owner/name#N") each is for.
func (c Config) PullTasks() (map[string]string, error) {
	names, err := c.TaskNames()
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, name := range names {
		b, err := os.ReadFile(filepath.Join(c.taskClaims(), name, pullFile))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out[name] = strings.TrimSpace(string(b))
	}
	return out, nil
}
