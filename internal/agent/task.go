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
	taskNamePattern   = regexp.MustCompile(`^[0-9]{5,}-[a-z]+-[a-z]+$`)
	reviewNamePattern = regexp.MustCompile(`^review-[0-9]{5,}$`)
	tasksRepoRegexp   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9._-]+$`)
)

// ValidTaskName reports whether s is a task's name as cage makes it: five
// or more digits, an adjective and a noun.
func ValidTaskName(s string) bool { return taskNamePattern.MatchString(s) }

// ValidReviewName reports whether s is the name of a row of the review
// queue (ADR-062): review- and five or more digits, or a
// task's name, which the rows made from review tasks keep.
func ValidReviewName(s string) bool { return reviewNamePattern.MatchString(s) || ValidTaskName(s) }

// validWorkName is a name with a worktree, claim and lock: a task's or a
// review's.
func validWorkName(s string) bool { return ValidReviewName(s) }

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

// TaskName makes the name of task number n. The words follow from the
// number, so that the number alone decides the name. The state store gives
// the numbers (ADR-036).
func TaskName(n int) string {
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

// StateDir is where cage keeps what agents must not see (ADR-012): the task
// store's database (ADR-036) and the claims of the tasks' names.
func (c Config) StateDir() string { return filepath.Join(c.dataRoot(), "state") }

// TaskClaims is the directory with one directory per task, named as the
// task. A task's lock is in it (LockTask), and it stays after the task is
// removed. Before the state store (ADR-036) it was also where the numbers
// were taken; the store imports what is in it when it is made, so that no
// number is used twice.
func (c Config) TaskClaims() string { return filepath.Join(c.StateDir(), "tasks") }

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
	if !validWorkName(name) {
		return c, fmt.Errorf("%q is not a task name (like 00042-brave-otter)", name)
	}
	c.Worktree = c.TaskWorktree(name)
	c.task = name
	return c, nil
}

// Task is the task name c is for, or "".
func (c Config) Task() string { return c.task }

// EnsureClaim makes the directory that holds the lock of the task name,
// which the state store has named (ADR-036).
func (c Config) EnsureClaim(name string) error {
	if !validWorkName(name) {
		return fmt.Errorf("%q is not a task name", name)
	}
	if err := ensurePrivateDir(c.TaskClaims()); err != nil {
		return err
	}
	err := os.Mkdir(filepath.Join(c.TaskClaims(), name), 0o700)
	if err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	return nil
}

// TaskNames lists the claimed task names, the oldest first.
func (c Config) TaskNames() ([]string, error) {
	entries, err := os.ReadDir(c.TaskClaims())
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
//
// The lock is taken behind the task's gate (see TaskLocked), which is held
// only for the moment of taking it.
func (c Config) LockTask(name string) (*os.File, error) {
	gate, err := c.openGate(name)
	if err != nil {
		return nil, err
	}
	defer gate.Close() // closing it releases the gate
	return c.lockTask(name)
}

// TaskLocked reports whether an agent holds the task's lock, without ever
// making an agent that starts at the same time fail. It takes the lock for a
// moment, as LockTask does, but behind the gate: an agent that starts then
// waits at the gate (for a few microseconds) and does not meet the probe's
// hold on the lock, which it would take for a running agent (ErrTaskBusy).
func (c Config) TaskLocked(name string) (bool, error) {
	gate, err := c.openGate(name)
	if err != nil {
		return false, err
	}
	defer gate.Close()
	f, err := c.lockTask(name)
	if errors.Is(err, ErrTaskBusy) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	return false, f.Close()
}

// openGate opens the task's gate file and takes it. Whoever takes the task's
// lock, or looks at it, goes through the gate one at a time, and holds it only
// while doing so. It is not the lock: an agent that runs holds no gate.
func (c Config) openGate(name string) (*os.File, error) {
	if !validWorkName(name) {
		return nil, fmt.Errorf("%q is not a task name", name)
	}
	dir := filepath.Join(c.TaskClaims(), name)
	if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() {
		return nil, fmt.Errorf("no task %s (cage names tasks itself: use --task new, or cage task add)", name)
	}
	f, err := os.OpenFile(filepath.Join(dir, "gate"), os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func (c Config) lockTask(name string) (*os.File, error) {
	f, err := os.OpenFile(filepath.Join(c.TaskClaims(), name, "lock"), os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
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
	if !validWorkName(name) {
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
