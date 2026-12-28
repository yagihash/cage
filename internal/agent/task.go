package agent

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
)

// Tasks is the tasks: section of agent.yaml: where cage makes a
// task's worktree from.
type Tasks struct {
	// Repository is the GitHub repository, owner/name. A task's origin is
	// https://github.com/<Repository>.git.
	Repository string `yaml:"repository"`
	// Base is the repository's base clone. The sandbox reads its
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
// queue: review- and five or more digits, or a
// task's name, which the rows made from review tasks keep.
func ValidReviewName(s string) bool { return reviewNamePattern.MatchString(s) || ValidTaskName(s) }

// validWorkName is a name with a worktree, claim and lock: a task's or a
// review's.
func validWorkName(s string) bool { return ValidReviewName(s) }

// TaskBranch is the branch of the task name in the form before stacks: a task that has it keeps it, and cannot stack. A new task gets StackBranch(name, 1).
func TaskBranch(name string) string { return BranchPrefix + name }

// StackBranch is the branch of the task name's n-th pull request of a stack,
// from 1 at the bottom.
func StackBranch(name string, n int) string { return BranchPrefix + name + "/" + strconv.Itoa(n) }

// stackSuffix is the part of a stack's branch after the task's name: a
// number from 1, with no leading zero.
var stackSuffix = regexp.MustCompile(`^/[1-9][0-9]*$`)

// TaskOfBranch is the one rule that tells a task's branch: it returns the task's
// name, and ok, for cage/<name>/<n> and the earlier cage/<name>. Any other
// branch (cage/<name>-x, cage/<name>/2/x) is no task's.
func TaskOfBranch(branch string) (name string, ok bool) {
	rest, ok := strings.CutPrefix(branch, BranchPrefix)
	if !ok {
		return "", false
	}
	name, n, stacked := strings.Cut(rest, "/")
	if !ValidTaskName(name) || stacked && !stackSuffix.MatchString("/"+n) {
		return "", false
	}
	return name, true
}

// IsTaskBranch reports whether branch is one of the task name's branches.
func IsTaskBranch(name, branch string) bool {
	n, ok := TaskOfBranch(branch)
	return ok && n == name
}

var adjectives = []string{
	"agile", "amber", "bold", "brave", "bright", "calm", "clever", "cosmic", "crisp", "daring", "eager",
	"fancy", "fierce", "gentle", "golden", "happy", "humble", "jolly", "keen", "kind", "lively", "lucky",
	"mellow", "merry", "mighty", "nimble", "noble", "plucky", "proud", "quick", "quiet", "rapid", "sharp",
	"shiny", "silent", "smooth", "snowy", "steady", "sunny", "swift", "tidy", "vivid", "warm", "wild", "wise",
	"witty", "young", "zesty", "able", "airy", "alert", "ample", "ancient", "arctic", "ardent", "astral",
	"atomic", "azure", "balmy", "bouncy", "brainy", "breezy", "brisk", "bubbly", "busy", "candid", "cheery",
	"chilly", "cobalt", "comfy", "cozy", "crafty", "curious", "dainty", "dapper", "dashing", "dazzling", "deft",
	"dreamy", "dusky", "dynamic", "earnest", "electric", "elegant", "epic", "exotic", "fabled", "fearless",
	"feisty", "festive", "fiery", "fluffy", "flying", "fond", "fresh", "frisky", "frosty", "funky", "fuzzy",
	"gallant", "giant", "giddy", "glad", "gleaming", "glossy", "graceful", "grand", "groovy", "hardy", "hasty",
	"hearty", "heroic", "hidden", "hopeful", "icy", "indigo", "jade", "jaunty", "jazzy", "joyful", "jumpy",
	"laser", "lofty", "loyal", "lunar", "magic", "majestic", "mystic", "neat", "neon", "nifty", "nocturnal",
	"nomadic", "novel", "oaken", "olive", "orbital", "patient", "peppy", "perky", "placid", "playful", "plush",
	"polar", "polite", "primal", "prime", "quirky", "radiant", "regal", "robust", "rosy", "royal", "ruby",
	"rustic", "rusty", "saffron", "savvy", "scarlet", "serene", "sleek", "sly", "snappy", "snug", "solar",
	"sonic", "sparkly", "speedy", "spicy", "spry", "stellar", "stoic", "stormy", "sturdy", "subtle", "super",
	"tawny", "tender", "thrifty", "tiny", "topaz", "tranquil", "trusty", "turbo", "upbeat", "valiant", "velvet",
	"verdant", "violet", "virtuous", "wandering", "wavy", "whimsical", "windy", "wiry", "wondrous", "zany",
	"zealous", "zippy",
}

var nouns = []string{
	"albatross", "badger", "beaver", "bison", "condor", "coyote", "crane", "dolphin", "eagle", "falcon",
	"ferret", "finch", "gecko", "heron", "ibis", "jackal", "koala", "lemur", "lynx", "marten", "narwhal",
	"newt", "ocelot", "orca", "otter", "owl", "panda", "parrot", "pelican", "puffin", "quail", "raven",
	"salmon", "seal", "sparrow", "stork", "swan", "tapir", "toucan", "turtle", "viper", "walrus", "weasel",
	"wolf", "wombat", "yak", "zebra", "aardvark", "alpaca", "anteater", "antelope", "armadillo", "axolotl",
	"baboon", "barracuda", "bat", "bear", "beetle", "bobcat", "buffalo", "butterfly", "camel", "capybara",
	"caracal", "cardinal", "caribou", "cassowary", "catfish", "chameleon", "cheetah", "chinchilla", "chipmunk",
	"cicada", "clam", "cobra", "cockatoo", "cougar", "crab", "cricket", "crow", "cuckoo", "deer", "dingo",
	"dodo", "donkey", "dove", "dragonfly", "duck", "dugong", "egret", "eland", "elephant", "elk", "emu",
	"firefly", "flamingo", "fox", "frog", "gazelle", "gerbil", "gibbon", "giraffe", "gnu", "goat", "goose",
	"gopher", "gorilla", "grouse", "gull", "hamster", "hare", "hawk", "hedgehog", "hippo", "hornet", "horse",
	"hyena", "iguana", "impala", "jaguar", "jay", "jellyfish", "kangaroo", "kestrel", "kingfisher", "kiwi",
	"kudu", "ladybug", "lark", "leopard", "lion", "lizard", "llama", "lobster", "magpie", "mallard", "manatee",
	"mantis", "meerkat", "mink", "mole", "mongoose", "monkey", "moose", "moth", "mouse", "mule", "ostrich",
	"octopus", "okapi", "opossum", "oriole", "oryx", "osprey", "oyster", "panther", "peacock", "penguin",
	"pheasant", "pika", "platypus", "pony", "porcupine", "possum", "quokka", "quoll", "rabbit", "raccoon",
	"ram", "reindeer", "rhino", "robin", "sardine", "scorpion", "seahorse", "shark", "sheep", "shrimp", "skunk",
	"sloth", "snail", "snipe", "squid", "squirrel", "starling", "stingray", "swallow", "tamarin",
	"termite", "tiger", "toad", "tortoise", "trout", "tuna", "unicorn", "urchin", "vole", "vulture", "wallaby",
	"warbler", "wasp", "whale", "wolverine", "woodpecker", "wren",
}

// TaskName makes a name for task number n, with words chosen at random, so
// that the first tasks of every project do not share their names. The
// state store gives the numbers and keeps the names.
func TaskName(n int) string {
	var w [8]byte
	if predictableNames.Load() {
		h := sha256.Sum256([]byte(strconv.Itoa(n)))
		copy(w[:], h[:])
	} else {
		rand.Read(w[:]) // never fails (crypto/rand)
	}
	a := binary.BigEndian.Uint32(w[0:4])
	b := binary.BigEndian.Uint32(w[4:8])
	return fmt.Sprintf("%05d-%s-%s", n, adjectives[int(a%uint32(len(adjectives)))], nouns[int(b%uint32(len(nouns)))])
}

// predictableNames makes TaskName's words follow from the number alone.
var predictableNames atomic.Bool

// PredictableTaskNamesForTests makes TaskName's words follow from the
// number alone, so that a test knows a task's name before the store gives
// it. Only tests call it, from TestMain.
func PredictableTaskNamesForTests() { predictableNames.Store(true) }

// dataRoot is where the generated files and the tasks' state go: data_dir,
// or agent.yaml's directory.
func (c Config) dataRoot() string {
	if c.DataDir != "" {
		return realPath(c.DataDir)
	}
	return c.dir
}

// StateDir is where cage keeps what agents must not see: the task
// store's database and the claims of the tasks' names.
func (c Config) StateDir() string { return filepath.Join(c.dataRoot(), "state") }

// PauseFile is where cage up puts the mark that asks the developers to stop
// at the end of their current tool: their
// hook (PauseCommand) looks for it.
func (c Config) PauseFile() string { return filepath.Join(c.StateDir(), "pause") }

// TaskClaims is the directory with one directory per task, named as the
// task. A task's lock is in it (LockTask), and it stays after the task is
// removed. Before the state store it was also where the numbers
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
// agent's, and its generated files are the task's own.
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
// which the state store has named.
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

// MarkRunner writes the pid of this process into lock, the task's lock
// file as LockTask returned it: cage agent run does, so that cage task
// cancel --force can find the run that holds the lock and stop it. The pid
// stays in the file after the run; TaskRunner is read only while the lock
// is held, and its reader checks the process.
func MarkRunner(lock *os.File) error {
	if err := lock.Truncate(0); err != nil {
		return err
	}
	_, err := lock.WriteAt([]byte(strconv.Itoa(os.Getpid())+"\n"), 0)
	return err
}

// TaskRunner reads the pid the last cage agent run of the task wrote into
// its lock file (MarkRunner); 0 when there is none. It does not say whether
// that process still runs, or holds the lock.
func (c Config) TaskRunner(name string) (int, error) {
	if !validWorkName(name) {
		return 0, fmt.Errorf("%q is not a task name", name)
	}
	b, err := os.ReadFile(filepath.Join(c.TaskClaims(), name, "lock"))
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid <= 0 {
		return 0, nil
	}
	return pid, nil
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

// sessionFiles are the files the dispatcher kept of the task's developer
// runs: their streams and stderr (state/sessions/<task>-<time>.*). A stream
// holds what the developer read and ran, so it goes with the task. The
// streams come first: one left without its model (quota.WriteRunModel) would
// be read as a run on the project's own.
func (c Config) sessionFiles(name string) []string {
	files, _ := filepath.Glob(filepath.Join(c.StateDir(), "sessions", name+"-[0-9]*T*Z.*"))
	slices.SortStableFunc(files, func(a, b string) int {
		return boolInt(!strings.HasSuffix(a, ".jsonl")) - boolInt(!strings.HasSuffix(b, ".jsonl"))
	})
	return files
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// RemoveTask removes the task's worktree, its generated files and the
// streams of its developer runs. It never runs git: the worktree was the
// agent's, and is not trusted. The caller holds the task's lock.
// The claim stays.
func (c Config) RemoveTask(name string) error {
	if !validWorkName(name) {
		return fmt.Errorf("%q is not a task name", name)
	}
	var errs []error
	// RemoveAll on a symbolic link removes the link, not what it names.
	for _, d := range append(append([]string{c.TaskWorktree(name)}, c.taskFileDirs(name)...), c.sessionFiles(name)...) {
		if err := RemoveAll(d); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
