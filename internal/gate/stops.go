package gate

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/yagihash/cage/internal/state"
)

// StopCommand is one of the commands whose failure stops every pull
// request: the user's, from cage.yaml.
type StopCommand struct {
	Name string `yaml:"name" json:"name"`
	// Command is the program and its arguments; no shell. It runs outside
	// the sandbox with a small environment (stopEnv).
	Command []string `yaml:"command" json:"command"`
	// OnMain runs it when main's head changes; Every, at that interval.
	// One of the two.
	OnMain bool          `yaml:"on_main" json:"on_main"`
	Every  time.Duration `yaml:"every" json:"every"`
	// Timeout ends a run that takes longer: a stop.
	Timeout time.Duration `yaml:"timeout" json:"timeout"`
}

// DefaultStopTimeout is a stop command's Timeout when it sets none.
const DefaultStopTimeout = 30 * time.Minute

// stopName is what a stop command's name may be: it names files, and is in
// the public check.
var stopName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// Validate checks c: a name, a command, and one of OnMain and Every, with
// times that make sense (a bare number would be nanoseconds).
func (c StopCommand) Validate() error {
	switch {
	case !stopName.MatchString(c.Name):
		return fmt.Errorf("stop command %q: a name is letters, digits, '.', '_' and '-', 64 at most", c.Name)
	case len(c.Command) == 0 || c.Command[0] == "":
		return fmt.Errorf("stop command %s: no command", c.Name)
	case c.OnMain == (c.Every > 0):
		return fmt.Errorf("stop command %s: set one of on_main and every", c.Name)
	case c.Every != 0 && c.Every < time.Minute:
		return fmt.Errorf("stop command %s: every is a duration of 1m or more", c.Name)
	case c.Timeout != 0 && c.Timeout < time.Second:
		return fmt.Errorf("stop command %s: timeout is a duration of 1s or more", c.Name)
	}
	return nil
}

// ValidateStops checks each command, and that their names differ.
func ValidateStops(cmds []StopCommand) error {
	seen := map[string]bool{}
	for _, c := range cmds {
		if err := c.Validate(); err != nil {
			return err
		}
		if seen[c.Name] {
			return fmt.Errorf("two stop commands named %s", c.Name)
		}
		seen[c.Name] = true
	}
	return nil
}

// hash is the hash of the definition: a result of another is not reused.
func (c StopCommand) hash() string {
	b, _ := json.Marshal(c)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// StopRecords are where the stop commands' results are kept
// (state.Store).
type StopRecords interface {
	GateStopResults(ctx context.Context) ([]state.StopResult, error)
	GateRecordStop(ctx context.Context, r state.StopResult) error
	GateForgetStops(ctx context.Context, keep []string) error
}

// CommandStops is the StopSource of the stop commands. Each
// round it starts the commands that are due, in the background, one run of
// a command at a time; a command stops every pull request while its last
// result failed, or while it has none yet.
type CommandStops struct {
	Commands []StopCommand
	Repo     string
	// MainHead reads the head of the repository's default branch.
	MainHead func(ctx context.Context) (string, error)
	// Checkout makes a checkout of commit sha of main, for the command
	// name, and returns its directory and how to remove it.
	Checkout func(ctx context.Context, name, sha string) (dir string, remove func(), err error)
	Records  StopRecords
	Log      *slog.Logger

	once    sync.Once
	invalid error
	life    context.Context
	end     context.CancelFunc
	mu      sync.Mutex
	last    map[string]state.StopResult
	running map[string]bool
	wg      sync.WaitGroup
}

func (c *CommandStops) Name() string { return "the stop commands" }

// load takes the kept results of the definitions that did not change.
func (c *CommandStops) load(ctx context.Context) {
	c.last, c.running = map[string]state.StopResult{}, map[string]bool{}
	c.life, c.end = context.WithCancel(context.WithoutCancel(ctx))
	if c.invalid = ValidateStops(c.Commands); c.invalid != nil {
		return
	}
	kept, err := c.Records.GateStopResults(ctx)
	if err != nil {
		c.Log.Warn("cannot read the stop commands' last results: they run again", "err", err)
		return
	}
	hashes := map[string]string{}
	for _, cmd := range c.Commands {
		hashes[cmd.Name] = cmd.hash()
	}
	var current []string
	for _, r := range kept {
		if hashes[r.Name] == r.DefHash {
			c.last[r.Name] = r
			current = append(current, r.Name)
		}
	}
	// A result of another definition is not shown (cage task list) as if
	// it were this one's.
	if err := c.Records.GateForgetStops(ctx, current); err != nil {
		c.Log.Warn("cannot forget the results of changed stop commands", "err", err)
	}
}

// Stops starts the commands that are due, and returns the stops of the
// last results. A command with no result yet is a stop. When main's head
// cannot be read, the on-main commands keep their last results and do not
// start.
func (c *CommandStops) Stops(ctx context.Context) ([]Stop, error) {
	c.once.Do(func() { c.load(ctx) })
	if c.invalid != nil {
		return nil, c.invalid
	}
	head := ""
	for _, cmd := range c.Commands {
		if cmd.OnMain {
			h, err := c.MainHead(ctx)
			if err != nil {
				c.Log.Warn("cannot read main's head: the on-main stop commands keep their last results", "err", err)
			}
			head = h
			break
		}
	}
	now := time.Now()
	var out []Stop
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, cmd := range c.Commands {
		r, ok := c.last[cmd.Name]
		var due bool
		if cmd.OnMain {
			due = head != "" && (!ok || r.MainSHA != head)
		} else {
			due = !ok || now.Sub(r.At) >= cmd.Every
		}
		if due && !c.running[cmd.Name] && c.life.Err() == nil {
			c.running[cmd.Name] = true
			c.wg.Add(1)
			go c.run(cmd, head)
		}
		switch {
		case !ok:
			out = append(out, Stop{Source: "stop command " + cmd.Name, Reason: "no result yet: it runs"})
		case !r.OK:
			out = append(out, Stop{Source: "stop command " + cmd.Name, Reason: r.Reason})
		}
	}
	return out, nil
}

// Close ends the runs (their process groups), and waits for them; no run
// starts after it. Their results are not kept.
func (c *CommandStops) Close() {
	c.once.Do(func() { c.load(context.Background()) })
	c.mu.Lock()
	c.end()
	c.mu.Unlock()
	c.wg.Wait()
}

// Wait waits for the runs started.
func (c *CommandStops) Wait() { c.wg.Wait() }

// run runs cmd once on a checkout of main (of head for an on-main command,
// of main's head now otherwise), and keeps its result.
func (c *CommandStops) run(cmd StopCommand, head string) {
	defer c.wg.Done()
	ctx := c.life
	log := c.Log.With("command", cmd.Name)
	r := c.result(ctx, cmd, head, log)
	r.Name, r.DefHash, r.At = cmd.Name, cmd.hash(), time.Now()
	c.mu.Lock()
	c.running[cmd.Name] = false
	if ctx.Err() != nil {
		c.mu.Unlock()
		return // stopped: no result
	}
	c.last[cmd.Name] = r
	c.mu.Unlock()
	log = log.With("main", r.MainSHA)
	if r.OK {
		log.Info("the stop command passed")
	} else {
		log.Warn("the stop command failed: every pull request is stopped until it passes", "reason", r.Reason)
	}
	if err := c.Records.GateRecordStop(ctx, r); err != nil {
		log.Warn("cannot keep the stop command's result", "err", err)
	}
}

// result runs cmd; the timeout covers the checkout too. Reasons go into
// the public check: cage's own errors, which may hold local paths, are
// logged, not given.
func (c *CommandStops) result(ctx context.Context, cmd StopCommand, head string, log *slog.Logger) state.StopResult {
	timeout := cmd.Timeout
	if timeout <= 0 {
		timeout = DefaultStopTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	sha := head
	if sha == "" {
		h, err := c.MainHead(ctx)
		if err != nil {
			log.Warn("cannot read main's head for the stop command", "err", err)
			return state.StopResult{Reason: "cannot read main's head"}
		}
		sha = h
	}
	dir, remove, err := c.Checkout(ctx, cmd.Name, sha)
	if err != nil {
		log.Warn("cannot check main out for the stop command", "main", sha, "err", err)
		// The command did not run: the result names no commit, so an
		// on-main command is due again next round, not only once main
		// moves. It stops every pull request meanwhile.
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return state.StopResult{Reason: fmt.Sprintf("took longer than %s", timeout)}
		}
		return state.StopResult{Reason: "cannot check main out"}
	}
	defer remove()
	x := exec.CommandContext(ctx, cmd.Command[0], cmd.Command[1:]...)
	x.Dir = dir
	x.Env = append(stopEnv(), "CAGE_MAIN_SHA="+sha, "CAGE_REPOSITORY="+c.Repo)
	var stdout, stderr tail
	x.Stdout, x.Stderr = &stdout, &stderr
	// A group of its own, ended as one at the timeout, and after the run:
	// nothing it left behind outlives its checkout.
	x.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	x.Cancel = func() error { return syscall.Kill(-x.Process.Pid, syscall.SIGKILL) }
	x.WaitDelay = 10 * time.Second
	err = x.Run()
	if x.Process != nil {
		_ = syscall.Kill(-x.Process.Pid, syscall.SIGKILL)
	}
	if errors.Is(err, exec.ErrWaitDelay) && x.ProcessState != nil {
		// It ended; something it started kept its output open.
		err = nil
		if !x.ProcessState.Success() {
			err = &exec.ExitError{ProcessState: x.ProcessState}
		}
	}
	switch {
	case err == nil:
		return state.StopResult{MainSHA: sha, OK: true}
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return state.StopResult{MainSHA: sha, Reason: fmt.Sprintf("took longer than %s", timeout)}
	}
	reason := lastLine(stdout.String())
	if reason == "" {
		reason = lastLine(stderr.String())
	}
	if reason == "" {
		var exit *exec.ExitError
		switch {
		case !errors.As(err, &exit):
			log.Warn("cannot start the stop command", "err", err)
			reason = "cannot start the command"
		default:
			if ws, ok := exit.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
				reason = "killed by signal: " + ws.Signal().String()
			} else {
				reason = fmt.Sprintf("exit status %d", exit.ExitCode())
			}
		}
	}
	return state.StopResult{MainSHA: sha, Reason: clipReason(reason)}
}

// stopEnvNames are what a stop command gets of cage's own environment, with
// the LC_* names: what programs need to run and to find the user's files.
var stopEnvNames = []string{
	"PATH", "HOME", "USER", "LOGNAME", "SHELL", "TMPDIR", "TERM", "LANG", "TZ",
	"XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME",
}

// stopEnv is the environment of a stop command. It runs what is on main,
// outside the sandbox, and agents write most of that: the tokens and agent
// sockets of the shell that started cage are not for it.
func stopEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		if name, _, _ := strings.Cut(kv, "="); slices.Contains(stopEnvNames, name) || strings.HasPrefix(name, "LC_") {
			env = append(env, kv)
		}
	}
	return env
}

// tail keeps the last bytes written to it: enough for the last line.
type tail struct{ b []byte }

func (t *tail) Write(p []byte) (int, error) {
	const keep = 4096
	t.b = append(t.b, p...)
	if len(t.b) > keep {
		t.b = t.b[len(t.b)-keep:]
	}
	return len(p), nil
}

func (t *tail) String() string { return string(t.b) }

// lastLine is the last line of s with something in it.
func lastLine(s string) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if l := strings.TrimSpace(lines[i]); l != "" {
			return l
		}
	}
	return ""
}

// clipReason makes a reason one short printable line: it goes into the
// check's public text.
func clipReason(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return ' '
		}
		return r
	}, s)
	const max = 200
	if utf8.RuneCountInString(s) > max {
		s = string([]rune(s)[:max]) + "…"
	}
	return strings.TrimSpace(string(bytes.ToValidUTF8([]byte(s), []byte("?"))))
}
