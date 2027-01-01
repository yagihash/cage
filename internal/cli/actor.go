package cli

import (
	"bufio"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/yagihash/cage/internal/agent"
	"github.com/yagihash/cage/internal/config"
	"github.com/yagihash/cage/internal/dispatch"
	"github.com/yagihash/cage/internal/github"
	"github.com/yagihash/cage/internal/layout"
	"github.com/yagihash/cage/internal/quota"
	"github.com/yagihash/cage/internal/state"
	agentusage "github.com/yagihash/cage/internal/usage"
)

// developerRole is the role of a developer in proxy.yaml, as cage up writes it.
const developerRole = config.DeveloperRole

// AgentActor starts developers with cage agent run. It is in
// internal/cli, not internal/dispatch, because it runs the cage binary and
// asks the agent's lock, which is what cli has; the dispatch package stays
// a loop over the store and the Actor it is given.
//
// Wake resumes the session that Start records, and starts a new one when it
// is gone.
type AgentActor struct {
	dispatch.LogActor
	Store *state.Store
	Agent agent.Config
	// AgentYAML and Prompt are the paths of the developer's agent.yaml and
	// of its instructions; the prompt is read at each start.
	AgentYAML, Prompt string
	// Cage is the cage binary to run; empty means this one.
	Cage   string
	Stderr io.Writer
	// Busy reports whether a developer holds the task's lock.
	Busy func(name string) (bool, error)
	// LockWait is how long Start waits for the developer to hold the lock.
	LockWait time.Duration
	// GitHub and Repo find the pull request a new session is told of; both
	// may be empty.
	GitHub *github.Client
	Repo   string
	// Ended is told how each run of a developer ended, once it has and its
	// session is kept; nil tells nobody.
	Ended func(ctx context.Context, name string, o dispatch.Outcome) error
	// EndedRetry are the waits before Ended is told again after it failed
	// (nil: endedRetry). The task stays the actor's (Running) meanwhile.
	EndedRetry []time.Duration

	wg sync.WaitGroup
	// inflight counts the runs the actor has in the background for a task,
	// from before the developer holds the lock to its end (see Running).
	mu       sync.Mutex
	inflight map[string]int
	procs    map[*exec.Cmd]*devRun // the developers running
	stopping bool                  // StopNow was called: a developer that starts is stopped
	pausing  bool                  // the pause file was put: every developer is asked to stop
	// asked are the tasks whose developers cage asked to stop, until their
	// runs' ends are looked at (stoppedRun).
	asked map[string]bool
	// cutOff is until when the limit that last cut off a run holds, by task
	// and model (limitedRun).
	cutOff map[[2]string]time.Time
}

// devRun is a developer's run that goes on.
type devRun struct {
	task string
	// stream is the path of its stream.
	stream string
	// termed is when cage sent it SIGTERM; zero while it has not.
	termed time.Time
	// tail is what stopWaiting has read of the stream; only it uses it.
	tail devStreamTail
}

// Running reports whether the actor has a run in the background for the task.
// The dispatcher counts it as busy: between a resume that ends and the new
// session that takes the lock, the lock is free but the task is not idle.
func (a *AgentActor) Running(name string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.inflight[name] > 0
}

func (a *AgentActor) track(name string, d int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.inflight == nil {
		a.inflight = map[string]int{}
	}
	if a.inflight[name] += d; a.inflight[name] <= 0 {
		delete(a.inflight, name)
	}
}

// Start runs the developer in the background and returns when it holds the
// task's lock, or when it has ended without (an error).
//
// A task that has started before (it has a worktree: it came back from a
// design question) is not started from nothing: its session is
// resumed, told that the task was revised, and with no session a new one is
// started in the same worktree.
func (a *AgentActor) Start(ctx context.Context, t state.Task) error {
	if fi, err := os.Lstat(a.Agent.TaskWorktree(t.Name)); err == nil && fi.IsDir() {
		return a.resumeOrStart(ctx, t, revisedMessage(t, t.Session != ""), "the task was revised", 0, "", nil)
	}
	return a.background(t.Name, nil, func() (string, error) {
		session, err := a.newSession(ctx, t.Name)
		if err != nil {
			return "", err
		}
		path, err := a.exec(t.Name, a.startArgs(session, t.Title+bodyOf(t)))
		if path == "" {
			return "", err // nothing ran (the prompt, the state directory)
		}
		a.keepSession(t.Name, path, err)
		return path, err
	})
}

// Wake resumes the task's session with the wake message, and returns when
// the developer holds the lock. If no session is recorded, or claude says
// that the session is gone (sessionGone), a new session is
// started in its place, with the task, the pull request and the same
// message, and it is the one that is recorded. Any other end of a resume (a
// crash, a kill, a refusal because the task is busy) is an error, and the
// recorded session is kept for the next round.
//
// A session that is too long is not told from the others yet; when it is,
// its test goes where sessionGone is called below, and it takes the same way.
func (a *AgentActor) Wake(ctx context.Context, w dispatch.Wake) error {
	return a.resumeOrStart(ctx, w.Task, w.Message, w.Why, w.Pull, w.Head, w.Recorded)
}

// revisedMessage tells a developer that its task was revised after a design
// question. A resumed session is given the new title and body; a new session
// is given the task already, by freshMessage.
func revisedMessage(t state.Task, withTask bool) string {
	msg := "The task was revised after your question: the answer is in it. Carry on from your pull requests, if any, and work to the revised task."
	if withTask {
		msg += "\n\nThe task now reads:\n\n" + t.Title + bodyOf(t)
	}
	return msg
}

// resumeOrStart is Wake, and the start of a task that started before: it
// resumes the task's session with msg, or starts a new one.
func (a *AgentActor) resumeOrStart(ctx context.Context, t state.Task, msg, why string, pull int, head string, recorded <-chan struct{}) error {
	return a.background(t.Name, recorded, func() (path string, err error) {
		defer func() { a.putBackNote(t, path) }()
		log := a.Log.With("task", t.Name, "why", why)
		// Every wake is logged: nothing else says why a developer started.
		if t.Session != "" {
			log.Info("waking the developer", "pull", pull, "head", head, "session", t.Session)
		} else {
			log.Info("waking the developer in a new session", "pull", pull, "head", head)
		}
		if t.Session != "" {
			path, err := a.exec(t.Name, a.resumeArgs(t.Session, msg))
			if path == "" {
				return "", err // nothing ran (the prompt, the state directory)
			}
			gone := sessionGone(path, t.Session)
			if err == nil {
				os.Remove(stderrOf(path)) // decided, and it went well: nothing needs it
			}
			if !gone {
				a.keepSession(t.Name, path, err)
				r, _ := readResult(path)
				if err == nil && r.IsError {
					err = errors.New("the resumed run ended with an error result")
				} else if err == nil && r.SessionID == "" {
					err = errors.New("the resumed run ended with no session id")
				}
				return path, err
			}
			log.Warn("the session is gone; starting a new one", "session", t.Session, "result", path, "run_err", err)
		} else {
			log.Warn("the task has no session; starting a new one")
		}
		session, err := a.newSession(ctx, t.Name)
		if err != nil {
			return "", err
		}
		path, err = a.exec(t.Name, a.startArgs(session, a.freshMessage(ctx, t, msg)))
		if path == "" {
			return "", err
		}
		a.keepSession(t.Name, path, err)
		return path, err
	})
}

// putBackNote puts the operator's note in the message of t's run back, when
// claude never read it: the run took the task's lock, which is all Wake waits
// for, and failed before claude said a word (path, its stream, is empty).
func (a *AgentActor) putBackNote(t state.Task, path string) {
	if t.Note == "" {
		return
	}
	if fi, err := os.Stat(path); path != "" && (err != nil || fi.Size() > 0) {
		return
	}
	if err := a.Store.PutBackNote(context.Background(), t.Name, t.Note); err != nil {
		a.Log.Error("cannot put back the operator's note, which the developer was not given", "task", t.Name, "err", err)
	}
}

func bodyOf(t state.Task) string {
	if t.Body == "" {
		return ""
	}
	return "\n\n" + t.Body
}

// freshMessage is what a new session is told when the old one cannot go on:
// the task, its pull request, and why it is woken.
func (a *AgentActor) freshMessage(ctx context.Context, t state.Task, wake string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "You are taking over the task %s; the earlier conversation could not be resumed.\n\n%s%s", t.Name, t.Title, bodyOf(t))
	if a.GitHub != nil && a.Repo != "" {
		// Every open pull request of the task's branches: a task may have a
		// stack.
		branches, err := a.GitHub.TaskBranches(ctx, a.Repo, t.Name)
		var open []github.TaskPull
		if err == nil {
			open, err = a.GitHub.OpenTaskPulls(ctx, a.Repo, slices.Sorted(maps.Keys(branches)))
		}
		if err != nil {
			a.Log.Warn("cannot read the task's pull requests", "task", t.Name, "err", err)
		}
		// Bottom first: the stack's branches are numbered from the bottom.
		slices.SortStableFunc(open, func(x, y github.TaskPull) int {
			return cmp.Or(cmp.Compare(len(x.Branch), len(y.Branch)), cmp.Compare(x.Branch, y.Branch), cmp.Compare(x.Number, y.Number))
		})
		for _, p := range open {
			fmt.Fprintf(&b, "\n\nYour pull request #%d: https://github.com/%s/pull/%d (branch %s, base %s).", p.Number, a.Repo, p.Number, p.Branch, p.Base)
		}
		switch {
		case len(open) == 1:
			b.WriteString(" Read it and its comments first.")
		case len(open) > 1:
			b.WriteString(" Read them and their comments first.")
		case err == nil && len(branches) > 0:
			fmt.Fprintf(&b, "\n\nThe task has no open pull request; its branches on GitHub: %s.", strings.Join(slices.Sorted(maps.Keys(branches)), ", "))
		}
	}
	fmt.Fprintf(&b, "\n\n%s", wake)
	return b.String()
}

// startArgs starts a new session, whose id cage chose (newSession). The
// message comes after "--": it starts with the task's title, which the
// planner or the user wrote, and claude would read one that starts with "-"
// as an option (--settings=... replaces the settings cage gives it).
func (a *AgentActor) startArgs(session, message string) []string {
	return []string{"--session-id", session, "-p", "--", message}
}

// newSession chooses the id of a new session of the task's developer and
// records it before the developer starts, so that a developer stopped
// midway, or a cage that went down, leaves a session to resume.
func (a *AgentActor) newSession(ctx context.Context, name string) (string, error) {
	if ctx.Err() != nil {
		return "", errors.New("not started: cage is stopping")
	}
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = b[6]&0x0f | 0x40 // version 4
	b[8] = b[8]&0x3f | 0x80 // RFC 4122 variant
	id := fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
	if err := a.Store.SetSession(ctx, name, id); err != nil {
		return "", fmt.Errorf("record the new session: %w", err)
	}
	return id, nil
}

func (a *AgentActor) resumeArgs(session, message string) []string {
	return []string{"--resume", session, "-p", "--", message}
}

// endSchema is the JSON schema of the developer's structured output: how
// its run ends. claude holds the developer's
// last answer to it, and puts it in the result's structured_output.
const endSchema = `{"type":"object","properties":{` +
	`"status":{"type":"string","enum":["ci","ready","wait","question"],"description":"ci: you pushed, every pull request the task needs is open, and CI runs; cage wakes you on its result. ready: every pull request the task needs is open (all of a stack's), and each is ready for review (CI passed, gh pr ready); also after you answered the reviewer's change request without a new commit, in a pull request comment that starts with <!-- cage:rereview -->, so that it reads the same head again (never an empty commit for that). wait: you wait for something outside the task (a release, a change in another repository, a slow external job) and give wait_reason and wake_at or wait_minutes; cage wakes you then, or earlier if the pull request gets a push or a request for changes. question: you cannot go on without the user."},` +
	`"wait_reason":{"type":"string","description":"With status wait: what you wait for, in a line; it is in the message that wakes you."},` +
	`"wake_at":{"type":"string","description":"With status wait: when to wake you, a time in RFC 3339 with its zone (or give wait_minutes). Between 5 minutes and 7 days from now: a time outside is moved into them."},` +
	`"wait_minutes":{"type":"integer","description":"With status wait: minutes from now to wake you (or give wake_at)."},` +
	`"question":{"type":"string","description":"With status question: the question for the user, the options, and the one you recommend. Always write the question here, not in report."},` +
	`"report":{"type":"string","description":"What you did, and what you left out."}` +
	`},"required":["status","report"]}`

// result is the part of claude's result event that is read: its
// structure, not the developer's text in result.
type result struct {
	Type      string          `json:"type"`
	SessionID string          `json:"session_id"`
	IsError   bool            `json:"is_error"`
	Error     json.RawMessage `json:"error"`
	Errors    json.RawMessage `json:"errors"`
	// Structured is the developer's answer to endSchema.
	Structured *struct {
		Status   string `json:"status"`
		Question string `json:"question"`
		// Report is raw: a report that is not a string must not make
		// the whole result unreadable (see reportText).
		Report      json.RawMessage `json:"report"`
		WaitReason  string          `json:"wait_reason"`
		WakeAt      string          `json:"wake_at"`
		WaitMinutes int             `json:"wait_minutes"`
	} `json:"structured_output"`
	// stoppedBefore says that a result event before this one ended with no
	// structured output: the pause hook stopped the run there, and claude
	// went on in the same run (a background task's end woke it).
	stoppedBefore bool
	// leftBehind says that background tasks still ran at this event, or
	// after it with no new turn, and
	// wentOn that another turn began after it, whose end is not in the
	// stream.
	leftBehind, wentOn bool
}

// readResult reads the result of a run from its stream (stream-json, one
// event a line): the last result event. A stream with none, or that cannot
// be read, has no result.
func readResult(path string) (result, bool) {
	r, ok, _ := readResultErr(path)
	return r, ok
}

// readResultErr is readResult, with the error of a stream that cannot be
// read.
func readResultErr(path string) (result, bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return result{}, false, err
	}
	defer f.Close()
	var s devStream
	br := bufio.NewReader(f)
	for {
		line, err := br.ReadBytes('\n')
		s.add(line)
		if err == io.EOF {
			return s.last, s.found, nil
		}
		if err != nil {
			return s.last, s.found, err
		}
	}
}

// stderrOf is where exec keeps the stderr of the run whose result is at
// path.
func stderrOf(path string) string {
	return strings.TrimSuffix(path, ".jsonl") + ".stderr"
}

// sessionGone reports whether claude said, of a resumed run, that it has no
// such conversation. claude writes that to stderr as plain text and nothing
// to stdout; an error field of a JSON result saying it is taken too. A run
// that went on (its result has a session id) is never gone, and the
// developer's own reply (result) is not looked at: it may quote the text.
func sessionGone(path, session string) bool {
	// claude's own sentence about the session that was resumed, so that
	// other lines on stderr do not count.
	gone := "no conversation found with session id: " + strings.ToLower(session)
	r, ok := readResult(path)
	if ok && r.SessionID != "" && !r.IsError {
		return false
	}
	if ok && r.IsError && strings.Contains(strings.ToLower(string(r.Error)+string(r.Errors)), gone) {
		return true
	}
	if ok && r.SessionID != "" {
		return false
	}
	b, err := os.ReadFile(stderrOf(path))
	if err != nil {
		return false
	}
	for _, line := range strings.Split(strings.ToLower(string(b)), "\n") {
		if strings.TrimSpace(line) == gone {
			return true
		}
	}
	return false
}

// background runs steps in the background, and returns when the developer
// holds the task's lock, or when steps are over without that (an error).
// steps return the last result file and error of the runs. recorded is the
// wake's (dispatch.Wake.Recorded), nil for a start, which records none.
func (a *AgentActor) background(name string, recorded <-chan struct{}, steps func() (string, error)) error {
	type end struct {
		path string
		err  error
	}
	ended := make(chan end, 1)
	// Exactly one side says that the run failed: the caller in its error,
	// or, once the caller has returned (the first run held the lock), the
	// one of the two that comes last, under mu.
	var (
		mu   sync.Mutex
		left bool
		done *end
	)
	report := func() {
		// The end of a run cage stopped is what cage asked for.
		if left && done != nil && done.err != nil && !errors.As(done.err, new(*stoppedError)) {
			a.Log.Warn("the developer's run ended with an error", "task", name, "result", done.path, "err", done.err)
		}
	}
	leave := func() {
		mu.Lock()
		defer mu.Unlock()
		left = true
		report()
	}
	// timedOut is the caller's leaving at the deadline: when the run has
	// ended already, its own error is returned instead, and nothing logged.
	timedOut := func() *end {
		mu.Lock()
		defer mu.Unlock()
		if done != nil {
			return done
		}
		left = true
		return nil
	}
	a.wg.Add(1)
	a.track(name, 1)
	began := time.Now()
	go func() {
		defer a.wg.Done()
		defer a.track(name, -1)
		p, err := steps()
		mu.Lock()
		done = &end{p, err}
		report()
		mu.Unlock()
		ended <- end{p, err}
		// After the caller can see the end: Ended reads GitHub.
		if p != "" {
			// Both are looked at: stoppedRun also forgets that cage asked.
			stopped := a.stoppedRun(name, p)
			switch h, limited := a.limitedRun(name, p, began); {
			case stopped:
				a.keepStopped(name, p, recorded, "cage stopped the developer; its session goes on at the next start")
			case limited:
				a.keepStopped(name, p, recorded, fmt.Sprintf("the usage limit of the model %s cut the developer off; its session goes on once the limit resets (%s), or on another model", h.Model, h.Until.Local().Format(time.DateTime)))
			default:
				a.ended(name, p)
			}
		}
	}()
	wait := a.LockWait
	if wait == 0 {
		wait = 5 * time.Minute // a margin: the lock comes before the worktree, which fetches and clones
	}
	deadline := time.After(wait)
	// blind is set when the lock could not be looked at: the run may have
	// held it unseen, so its end does not say that it never started.
	blind := false
	for {
		busy, err := a.Busy(name)
		if err == nil && busy {
			leave()
			return nil
		}
		blind = blind || err != nil
		select {
		case e := <-ended:
			return endedErr(e.path, e.err, blind)
		case <-deadline:
			if e := timedOut(); e != nil { // it ended just now: say that
				return endedErr(e.path, e.err, blind)
			}
			return fmt.Errorf("the developer does not hold the lock after %s", wait)
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// endedErr is the error of a run that ended before the lock was seen held.
// It is dispatch.ErrNotStarted, which the dispatcher counts as a wake, only
// when the run is known not to have worked: it failed, and the lock was
// looked at all along. A run that ended well, or one whose lock could not be
// looked at, may have held it unseen.
func endedErr(path string, err error, blind bool) error {
	where := ""
	if path != "" {
		where = " (see " + path + ")"
	}
	if err == nil || blind {
		return fmt.Errorf("the developer ended before it held the lock, as far as cage saw: %v%s", err, where)
	}
	return fmt.Errorf("%w: %v%s", dispatch.ErrNotStarted, err, where)
}

// exec runs the developer for the task to its end, and keeps its stream
// (stream-json, whose last event is the result) in a private file: one per
// run. It is what a screen shows of the developer as it works. claudeArgs go after the developer's own
// (prompt, output).
func (a *AgentActor) exec(name string, claudeArgs []string) (string, error) {
	prompt, err := os.ReadFile(a.Prompt)
	if err != nil {
		return "", err
	}
	// Read now, not taken from the dispatcher's task, which was read before
	// the round's reads of GitHub: the operator may have changed the model, or
	// taken the place back, since.
	t, err := a.Store.Get(context.Background(), name)
	if err != nil {
		return "", fmt.Errorf("read the model of the developer's run: %w", err)
	}
	exe, err := (Env{Cage: a.Cage}).self()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(a.Agent.StateDir(), "sessions")
	if err := layout.EnsurePrivateDir(dir); err != nil {
		return "", err
	}
	resultPath := filepath.Join(dir, fmt.Sprintf("%s-%s.jsonl", name, time.Now().UTC().Format("20060102T150405.000000000Z")))
	// claude says on stderr when a session is gone (sessionGone); it is
	// kept next to the result, and still goes to the dispatcher's log. It
	// is made first, so that a failure leaves no result without a run.
	errFile, err := os.OpenFile(stderrOf(resultPath), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	defer errFile.Close()
	if t.ExtraModel != "" {
		// Before the stream is there: a round that reads it must know whose
		// limit it speaks of.
		if err := quota.WriteRunModel(resultPath, t.ExtraModel); err != nil {
			os.Remove(stderrOf(resultPath))
			return "", err
		}
	}
	result, err := os.OpenFile(resultPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		os.Remove(stderrOf(resultPath))
		return "", err
	}
	defer result.Close()
	// A failed write (a full disk, a log reader that went away) must not
	// stop the other copy, nor the developer, whose stderr would then break.
	var stderr io.Writer = bestEffort{errFile}
	if a.Stderr != nil {
		// The dispatcher's log reads the developer's stderr a line a record.
		lines := newLineLog(newLogger(a.Stderr).With("component", "developer", "task", name, "stream", "stderr"))
		defer lines.Close()
		stderr = io.MultiWriter(bestEffort{errFile}, bestEffort{lines})
	}
	args := []string{"agent", "run", "--config", a.AgentYAML, "--role", developerRole, "--task", name, "--pausable"}
	if t.ExtraModel != "" {
		args = append(args, "--model", t.ExtraModel)
		a.Log.Info("the developer runs on the model given with the extra place", "task", name, "model", t.ExtraModel)
	} else if a.Agent.Model == "" && len(claudeArgs) > 0 && claudeArgs[0] == "--resume" {
		// A session resumed with no --model stays on the model it ran on last,
		// which may be one the task had with the extra place. "default" is
		// claude's own default, which is what no model in cage.yaml means.
		args = append(args, "--model", "default")
	}
	args = append(append(args, "--", "--append-system-prompt", string(prompt), "--output-format", "stream-json", "--verbose", "--json-schema", endSchema), claudeArgs...)
	cmd := exec.Command(exe, args...)
	cmd.Stdout, cmd.Stderr = result, stderr // stdin is /dev/null
	// A group of its own: the terminal's Ctrl-C does not reach it; cage
	// stops it, at the second stop signal (StopNow), or at the first when it
	// only waits for its background commands (stopWaiting).
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// A child the developer left that holds its output does not keep cage
	// waiting.
	cmd.WaitDelay = 5 * time.Second
	if err = cmd.Start(); err == nil {
		a.mu.Lock()
		if a.procs == nil {
			a.procs = map[*exec.Cmd]*devRun{}
		}
		run := &devRun{task: name, stream: resultPath}
		a.procs[cmd] = run
		if a.stopping {
			// Started as StopNow stopped the others: stopped too.
			a.term(cmd, run)
		}
		a.mu.Unlock()
		err = cmd.Wait()
		a.mu.Lock()
		delete(a.procs, cmd)
		if !run.termed.IsZero() && endedByTerm(err) {
			err = &stoppedError{err}
		}
		a.mu.Unlock()
	}
	if len(claudeArgs) == 0 || claudeArgs[0] != "--resume" {
		os.Remove(stderrOf(resultPath)) // only a resume needs it (sessionGone)
	}
	// The stream goes with the task; what the run used stays.
	keepUsage(a.Log, a.Agent.StateDir(), resultPath, agentusage.Record{Role: "developer", Task: name}, err == nil)
	return resultPath, err
}

// stoppedError is the error of a run that ended by the SIGTERM cage sent it.
type stoppedError struct{ error }

func (e *stoppedError) Unwrap() error { return e.error }

// endedByTerm reports whether err is that of a cage agent run that SIGTERM
// ended: the exit code it gives for its claude, or, before it runs one, the
// signal itself.
func endedByTerm(err error) bool {
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		return false
	}
	ws, ok := exit.Sys().(syscall.WaitStatus)
	return exit.ExitCode() == 128+int(syscall.SIGTERM) || ok && ws.Signaled() && ws.Signal() == syscall.SIGTERM
}

// bestEffort writes to w and says it wrote all, whatever w answers.
type bestEffort struct{ w io.Writer }

func (b bestEffort) Write(p []byte) (int, error) {
	b.w.Write(p)
	return len(p), nil
}

// keepSession records the session id of a developer that has ended on its
// task, so that a later part can resume it. A result with no session id is
// logged and the task is left as it is.
func (a *AgentActor) keepSession(name, resultPath string, runErr error) {
	log := a.Log.With("task", name, "result", resultPath)
	r, ok, err := readResultErr(resultPath)
	if err != nil {
		log.Error("cannot read the developer's stream", "err", err)
		return
	}
	if !ok || r.SessionID == "" {
		log.Warn("the developer ended with no session id; the task is left as it is", "run_err", runErr, "has_result", ok)
		return
	}
	if err := a.Store.SetSession(context.Background(), name, r.SessionID); err != nil {
		log.Error("cannot record the session", "err", err)
		return
	}
	log.Info("the developer ended; its session is kept", "session", r.SessionID, "run_err", runErr)
}

// ask keeps that cage asked the task's developer to stop. a.mu is held.
func (a *AgentActor) ask(name string) {
	if a.asked == nil {
		a.asked = map[string]bool{}
	}
	a.asked[name] = true
}

// stoppedRun reports whether the run whose result is at path is one cage
// stopped: cage asked it to stop, and it
// ended with no structured output, or with a question or a wait after the
// pause hook had stopped it. A run the hook stopped can go on (a background
// task's end wakes claude), and the developer, told that cage is stopping,
// ends with a question or a wait that only says so: it is no question for
// the user, and nothing to wait for, and the next start goes on with the
// session. A real wait taken so costs one early wake: the developer ends
// with it again. So is a wait that the stop itself made void: background
// tasks ran on as the developer ended with it, which went with the run (what
// they were to tell it never came), or a new turn had begun after it, which
// was cut. Whether the wait was for them is not known, and the same early
// wake is the cost when it was not. Any other question or wait is judged as
// any, even as cage stops: it may be a real one, and a question stands
// whatever ran in the background. So is a
// run that ended as ready or to wait for CI: its push is done. One whose
// stream claude wrote nothing to did not run (it was stopped while it
// prepared).
func (a *AgentActor) stoppedRun(name, path string) bool {
	a.mu.Lock()
	asked := a.asked[name] || a.pausing
	delete(a.asked, name)
	a.mu.Unlock()
	if !asked {
		return false
	}
	if fi, err := os.Stat(path); err != nil || fi.Size() == 0 {
		return false
	}
	r, ok := readResult(path)
	if ok && r.SessionID == "" {
		return false
	}
	if !ok || r.Structured == nil {
		return true
	}
	switch r.Structured.Status {
	case dispatch.StatusQuestion:
		return r.stoppedBefore
	case dispatch.StatusWait:
		return r.stoppedBefore || r.leftBehind || r.wentOn
	}
	return false
}

// limitedRun reports whether the run whose result is at path, which began at
// began, was cut off by the usage limit of the model it was given with the
// extra place: it ended with no structured output, and its own stream says
// that the limit is used up. The dispatcher holds the task until the limit
// resets, so the wake that goes on with the run need not be counted. A run
// that began while the limit that cut off the one before was to hold, and
// never said that there was room again, shows that nothing held it: it is
// judged as any other, so that the wakes that are not counted do not go on
// and on.
func (a *AgentActor) limitedRun(name, path string, began time.Time) (quota.ModelHold, bool) {
	if r, ok := readResult(path); ok && r.Structured != nil {
		return quota.ModelHold{}, false
	}
	h, room, limited, err := quota.CutOff(path, began, time.Now())
	if err != nil {
		a.Log.Warn("cannot tell whether a usage limit cut the developer off", "task", name, "result", path, "err", err)
	}
	if !limited {
		return quota.ModelHold{}, false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	key := [2]string{name, h.Model}
	before := a.cutOff[key]
	if a.cutOff == nil {
		a.cutOff = map[[2]string]time.Time{}
	}
	a.cutOff[key] = h.Until
	return h, room || !began.Before(before)
}

// keepStopped records that the task's developer's last run was cut off, and
// logs said: its end is not judged, and the next wake goes on with it,
// uncounted. It waits until the run's own wake is recorded.
func (a *AgentActor) keepStopped(name, path string, recorded <-chan struct{}, said string) {
	log := a.Log.With("task", name, "result", path)
	if recorded != nil {
		<-recorded
	}
	if err := a.Store.RecordStopped(context.Background(), name); err != nil {
		log.Error("cannot record that the developer was cut off: the next start may take it for one that ended without a push, and ask the user", "err", err)
		return
	}
	log.Info(said)
}

// ended tells Ended how the run whose result is at path ended. A run with
// no session (it failed before claude ran) is not told: the developer did
// not run. One with no structured output is an end that said nothing:
// Ended still reads the pull request.
func (a *AgentActor) ended(name, path string) {
	if a.Ended == nil {
		return
	}
	r, ok := readResult(path)
	if !ok || r.SessionID == "" {
		return // the developer did not run: its end says nothing of the task
	}
	var o dispatch.Outcome
	if r.Structured != nil {
		s := r.Structured
		o = dispatch.Outcome{Status: s.Status, Question: s.Question, Report: reportText(s.Report), WaitReason: s.WaitReason, WakeAt: s.WakeAt, WaitMinutes: s.WaitMinutes}
	}
	// The developer says how it ended once: an end that is not applied
	// (as ready, to wait) is lost, and the next round takes the task for
	// one whose developer ended without a word. Ended reads GitHub, which
	// fails now and then, so it is told again; the run is still the
	// actor's, so no round looks at the task between.
	waits := a.EndedRetry
	if waits == nil {
		waits = endedRetry
	}
	for i := 0; ; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		err := a.Ended(ctx, name, o)
		cancel()
		if err == nil {
			return
		}
		if i >= len(waits) || errors.Is(err, state.ErrNotFound) || a.isStopping() {
			a.Log.Warn("cannot check how the developer ended: its end is not applied", "task", name, "result", path, "status", o.Status, "err", err)
			return
		}
		a.Log.Warn("cannot check how the developer ended: trying again", "task", name, "in", waits[i], "err", err)
		// In steps: a stop of cage is not held up by the wait.
		for end := time.Now().Add(waits[i]); time.Now().Before(end) && !a.isStopping(); {
			time.Sleep(min(time.Second, time.Until(end)))
		}
	}
}

// endedRetry are the waits between the tries to apply a developer's end:
// some minutes in all, past a short failure of GitHub's.
var endedRetry = []time.Duration{5 * time.Second, 15 * time.Second, time.Minute, 2 * time.Minute}

func (a *AgentActor) isStopping() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.stopping
}

// reportText is the developer's report as text, or "" when it is not a
// string: it is only read for a question left out of the question field.
func reportText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return ""
	}
	return s
}

// Wait waits for the developers started to end and their sessions to be
// kept.
func (a *AgentActor) Wait() {
	a.wg.Wait()
}

// stopGrace is how long the developers stopped by StopNow have to end
// before they are killed: longer than cage agent run takes to end claude
// itself (SIGTERM, then SIGKILL after agent.KillAfter), which only it can
// do: claude runs in a group of its own.
var stopGrace = agent.KillAfter + agent.GroupGrace + 10*time.Second

// waitingPoll is how often the first stop looks for developers that only
// wait for their background commands. A variable for tests.
var waitingPoll = 500 * time.Millisecond

// WaitOrStop is Wait at cage's stop: it pauses the developers at
// the end of their current tool, says which
// it waits for, stops those that only wait for their background commands
// (stopWaiting), as they are and as they come to it, and stops them all when now is closed (the second stop signal).
// ctx is the dispatcher's: done when cage stops. It is called once the
// dispatcher's rounds are over, so that a stop is recorded after the wake.
func (a *AgentActor) WaitOrStop(ctx context.Context, now <-chan struct{}) {
	done := make(chan struct{})
	go func() {
		a.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return
	default:
	}
	var look <-chan time.Time
	if ctx.Err() != nil {
		defer func() {
			if err := a.unpause(); err != nil {
				a.Log.Warn(err.Error())
			}
		}()
		if names, paused := a.pause(); len(names) > 0 {
			how := "stop again (Ctrl-C, SIGINT or SIGTERM) to stop them now"
			if !errors.Is(context.Cause(ctx), context.Canceled) {
				// Stopped by a part that failed, not by a signal.
				how = "stop cage twice (Ctrl-C, SIGINT or SIGTERM) to stop them now"
			}
			what := "to end"
			if paused {
				what = "to pause at the end of their current tool"
			}
			a.Log.Info(fmt.Sprintf("stopping: waiting for %d developer(s) %s (%s); %s", len(names), what, strings.Join(names, ", "), how))
		}
		a.stopWaiting()
		tick := time.NewTicker(waitingPoll)
		defer tick.Stop()
		look = tick.C
	}
	for {
		select {
		case <-done:
			return
		case <-look:
			a.stopWaiting()
			continue
		case <-now:
		}
		a.StopNow()
		<-done
		return
	}
}

// stopWaiting stops the developers that have ended their turn and only wait
// for their background commands (devStream.onlyWaits): SIGTERM, and SIGKILL
// after stopGrace, as StopNow does. The pause would hold cage until those
// commands end. One of them may end as its run is stopped, and begin a turn:
// that turn is cut, as at the second stop, and the session goes on at the
// next start.
func (a *AgentActor) stopWaiting() {
	a.mu.Lock()
	runs := maps.Clone(a.procs)
	a.mu.Unlock()
	for cmd, run := range runs {
		// Not under the lock: a stream may be long. An error is as nothing
		// new: the run is waited for.
		if err := run.tail.read(run.stream); err != nil {
			a.Log.Debug("cannot read the developer's stream", "task", run.task, "err", err)
		}
		waits := run.tail.onlyWaits()
		a.mu.Lock()
		// Only one still running: an ended one's pid may be another's now.
		if a.procs[cmd] == run {
			switch {
			case run.termed.IsZero() && waits:
				a.Log.Info("stopping the developer now: it has ended its turn, and only waits for its background commands", "task", run.task)
				a.term(cmd, run)
			case !run.termed.IsZero() && time.Since(run.termed) > stopGrace:
				syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			}
		}
		a.mu.Unlock()
	}
}

// term sends the run SIGTERM, and keeps that cage did. a.mu is held.
func (a *AgentActor) term(cmd *exec.Cmd, run *devRun) {
	a.ask(run.task)
	run.termed = time.Now()
	syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
}

// pause puts the pause file, which the developers' hook looks for, and
// keeps that cage asked the developers to stop: those running, and those
// that start later, at their first tool. It returns the tasks running, and
// whether they are paused: a pause file that cannot be written is logged,
// and the developers run to their end.
func (a *AgentActor) pause() ([]string, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := os.WriteFile(a.Agent.PauseFile(), nil, 0o600); err != nil {
		a.Log.Error("cannot pause the developers: they run to their end", "err", err)
		return a.runningLocked(), false
	}
	a.pausing = true
	return a.runningLocked(), true
}

// unpause removes the pause file: a developer started later is not paused.
func (a *AgentActor) unpause() error {
	if err := os.Remove(a.Agent.PauseFile()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("cannot remove the pause file, which pauses every developer: %w", err)
	}
	return nil
}

// runningLocked are the tasks whose developers run now, sorted. a.mu is
// held.
func (a *AgentActor) runningLocked() []string {
	seen := map[string]bool{}
	var names []string
	for _, r := range a.procs {
		if !seen[r.task] {
			seen[r.task] = true
			names = append(names, r.task)
		}
	}
	for n := range a.inflight {
		if !seen[n] {
			seen[n] = true
			names = append(names, n)
		}
	}
	sort.Strings(names)
	return names
}

// StopNow stops the developers that run: SIGTERM to each one's group, and
// SIGKILL after stopGrace to those still there. Their tasks stay as they
// are, and their sessions, recorded before they started, are resumed later.
func (a *AgentActor) StopNow() {
	a.mu.Lock()
	a.stopping = true
	var names []string
	for cmd, run := range a.procs {
		names = append(names, run.task)
		if run.termed.IsZero() { // else stopWaiting has stopped it
			a.term(cmd, run)
		}
	}
	a.mu.Unlock()
	if len(names) > 0 {
		sort.Strings(names)
		a.Log.Info("stopping the developers now; their tasks stay running, and their sessions are resumed at the next start", "tasks", strings.Join(names, ", "))
	}
	deadline := time.Now().Add(stopGrace)
	for time.Now().Before(deadline) {
		a.mu.Lock()
		left := len(a.procs)
		a.mu.Unlock()
		if left == 0 {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	// Only those still running: an ended one's pid may be another's now.
	a.mu.Lock()
	for cmd := range a.procs {
		syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	a.mu.Unlock()
}
