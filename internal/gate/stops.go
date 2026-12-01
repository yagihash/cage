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
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/yagihash/cage/internal/state"
)

// StopCommand is one of the commands whose failure stops every pull
// request (ADR-064): the user's, from cage.yaml.
type StopCommand struct {
	Name string `yaml:"name" json:"name"`
	// Command is the program and its arguments; no shell.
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

// CommandStops is the StopSource of the stop commands (ADR-064). Each
// round it starts the commands that are due, in the background, one run of
// a command at a time; a command stops every pull request while its last
// result failed, or while it has none yet.
type CommandStops struct {
	Commands []StopCommand
	Repo     string
	// MainHead reads the head of the repository's default branch.
	MainHead func(ctx context.Context) (string, error)
	// Checkout makes a checkout of main's head now, returns its directory,
	// the commit checked out, and how to remove it.
	Checkout func(ctx context.Context, name string) (dir, sha string, remove func(), err error)
	Records  StopRecords
	Log      *slog.Logger

	once    sync.Once
	mu      sync.Mutex
	last    map[string]state.StopResult
	running map[string]bool
	wg      sync.WaitGroup
}

func (c *CommandStops) Name() string { return "the stop commands" }

// load takes the kept results of the definitions that did not change.
func (c *CommandStops) load(ctx context.Context) {
	c.last, c.running = map[string]state.StopResult{}, map[string]bool{}
	var names []string
	for _, cmd := range c.Commands {
		names = append(names, cmd.Name)
	}
	if err := c.Records.GateForgetStops(ctx, names); err != nil {
		c.Log.Warn("cannot forget the results of the stop commands no longer there", "err", err)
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
	for _, r := range kept {
		if hashes[r.Name] == r.DefHash {
			c.last[r.Name] = r
		}
	}
}

// Stops starts the commands that are due, and returns the stops of the
// last results. A command with no result yet is a stop.
func (c *CommandStops) Stops(ctx context.Context) ([]Stop, error) {
	c.once.Do(func() { c.load(ctx) })
	head, err := c.MainHead(ctx)
	if err != nil {
		return nil, fmt.Errorf("main's head: %w", err)
	}
	now := time.Now()
	var out []Stop
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, cmd := range c.Commands {
		r, ok := c.last[cmd.Name]
		due := !ok || (cmd.OnMain && r.MainSHA != head) || (cmd.Every > 0 && now.Sub(r.At) >= cmd.Every)
		if due && !c.running[cmd.Name] {
			c.running[cmd.Name] = true
			c.wg.Add(1)
			go c.run(context.WithoutCancel(ctx), cmd)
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

// Wait waits for the runs started.
func (c *CommandStops) Wait() { c.wg.Wait() }

// run runs cmd once on a checkout of main, and keeps its result.
func (c *CommandStops) run(ctx context.Context, cmd StopCommand) {
	defer c.wg.Done()
	r := c.result(ctx, cmd)
	r.Name, r.DefHash, r.At = cmd.Name, cmd.hash(), time.Now()
	c.mu.Lock()
	c.last[cmd.Name] = r
	c.running[cmd.Name] = false
	c.mu.Unlock()
	log := c.Log.With("command", cmd.Name, "main", r.MainSHA)
	if r.OK {
		log.Info("the stop command passed")
	} else {
		log.Warn("the stop command failed: every pull request is stopped until it passes", "reason", r.Reason)
	}
	if err := c.Records.GateRecordStop(ctx, r); err != nil {
		log.Warn("cannot keep the stop command's result", "err", err)
	}
}

func (c *CommandStops) result(ctx context.Context, cmd StopCommand) state.StopResult {
	dir, sha, remove, err := c.Checkout(ctx, cmd.Name)
	if err != nil {
		return state.StopResult{Reason: "cannot check main out: " + clipReason(err.Error())}
	}
	defer remove()
	if len(cmd.Command) == 0 {
		return state.StopResult{MainSHA: sha, Reason: "no command"}
	}
	timeout := cmd.Timeout
	if timeout <= 0 {
		timeout = DefaultStopTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	x := exec.CommandContext(ctx, cmd.Command[0], cmd.Command[1:]...)
	x.Dir = dir
	x.Env = append(os.Environ(), "CAGE_MAIN_SHA="+sha, "CAGE_REPOSITORY="+c.Repo)
	var stdout, stderr tail
	x.Stdout, x.Stderr = &stdout, &stderr
	// A group of its own, ended as one at the timeout.
	x.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	x.Cancel = func() error { return syscall.Kill(-x.Process.Pid, syscall.SIGKILL) }
	x.WaitDelay = 10 * time.Second
	err = x.Run()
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
		if errors.As(err, &exit) {
			reason = fmt.Sprintf("exit status %d", exit.ExitCode())
		} else {
			reason = err.Error()
		}
	}
	return state.StopResult{MainSHA: sha, Reason: clipReason(reason)}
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
		if unicode.IsControl(r) {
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
