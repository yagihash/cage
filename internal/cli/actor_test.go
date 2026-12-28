package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/yagihash/cage/internal/agent"
	"github.com/yagihash/cage/internal/dispatch"
	"github.com/yagihash/cage/internal/gate"
	"github.com/yagihash/cage/internal/github"
	"github.com/yagihash/cage/internal/state"
	"github.com/yagihash/cage/internal/testenv"
)

var ctx0 = context.Background()

// actorRig has an AgentActor whose cage is a script that writes what it was
// given to args.txt and then runs the script of the test.
type actorRig struct {
	a     *AgentActor
	store *state.Store
	dir   string
	logs  *bytes.Buffer
	w     *lockedWriter
}

// logged is what was logged so far, read under the writer's lock.
func (r *actorRig) logged() string {
	r.w.mu.Lock()
	defer r.w.mu.Unlock()
	return r.logs.String()
}

func newActorRig(t *testing.T, script string, busy bool) *actorRig {
	t.Helper()
	dir := agentFixture(t, "/nonexistent/claude")
	os.WriteFile(filepath.Join(dir, "developer.md"), []byte("You are the developer.\n"), 0o600)
	ac, err := agent.LoadConfig(filepath.Join(dir, "agent.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	store, err := openStore(ac)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	cage := filepath.Join(dir, "fake-cage")
	body := "#!/bin/sh\nfor a in \"$@\"; do printf '%s\\n' \"$a\"; done > " + filepath.Join(dir, "args.txt") + "\n" + script + "\n"
	if err := os.WriteFile(cage, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	logs := &bytes.Buffer{}
	w := &lockedWriter{w: logs}
	return &actorRig{store: store, dir: dir, logs: logs, w: w, a: &AgentActor{
		LogActor: dispatch.LogActor{Log: slog.New(slog.NewTextHandler(w, nil))},
		Store:    store, Agent: ac, AgentYAML: filepath.Join(dir, "agent.yaml"), Prompt: filepath.Join(dir, "developer.md"),
		Cage: cage, Stderr: w, Busy: func(string) (bool, error) { return busy, nil }, LockWait: 5 * time.Second,
	}}
}

// Start runs cage agent run for the task, with the prompt and the
// task's title and body, and keeps the result and the session.
func TestAgentActorStartsAndKeepsTheSession(t *testing.T) {
	r := newActorRig(t, `echo '{"type":"result","session_id":"sess-42","result":"done"}'`, true)
	tk, _ := r.store.Add(ctx0, "the title", "the body")
	if err := r.a.Start(ctx0, tk); err != nil {
		t.Fatal(err)
	}
	r.a.Wait()
	got, _ := r.store.Get(ctx0, tk.Name)
	if got.Session != "sess-42" {
		t.Errorf("session = %q\n%s", got.Session, r.logs)
	}
	args, _ := os.ReadFile(filepath.Join(r.dir, "args.txt"))
	lines := strings.Split(strings.TrimSuffix(string(args), "\n"), "\n")
	// The session's id is chosen by cage, before the start.
	i := slices.Index(lines, "--session-id")
	if i < 0 || i+1 >= len(lines) || !uuidPattern.MatchString(lines[i+1]) {
		t.Fatalf("no session id chosen: %q", lines)
	}
	want := []string{"agent", "run", "--config", filepath.Join(r.dir, "agent.yaml"), "--role", "dev", "--task", tk.Name, "--pausable", "--",
		"--append-system-prompt", "You are the developer.", "", "--output-format", "stream-json", "--verbose", "--json-schema", endSchema, "--session-id", lines[i+1], "-p", "--", "the title", "", "the body"}
	if string(args) != strings.Join(want, "\n")+"\n" {
		t.Errorf("args:\n%s\nwant\n%s", args, strings.Join(want, "\n"))
	}
	files, _ := filepath.Glob(filepath.Join(r.a.Agent.StateDir(), "sessions", tk.Name+"-*.jsonl"))
	if len(files) != 1 {
		t.Fatalf("results kept: %v", files)
	}
	if fi, _ := os.Stat(files[0]); fi.Mode().Perm() != 0o600 {
		t.Errorf("result mode %v", fi.Mode().Perm())
	}
	if fi, _ := os.Stat(filepath.Dir(files[0])); fi.Mode().Perm()&0o077 != 0 {
		t.Errorf("sessions directory mode %v", fi.Mode().Perm())
	}
}

// A developer that ends with no session id is logged, and the task keeps
// the session cage chose before it started.
func TestAgentActorWithoutASessionLeavesTheTask(t *testing.T) {
	r := newActorRig(t, `echo '{"type":"result","result":"no id"}'`, true)
	tk, _ := r.store.Add(ctx0, "t", "")
	if err := r.a.Start(ctx0, tk); err != nil {
		t.Fatal(err)
	}
	r.a.Wait()
	got, _ := r.store.Get(ctx0, tk.Name)
	if !uuidPattern.MatchString(got.Session) || got.State != state.Waiting || !strings.Contains(r.logs.String(), "no session id") {
		t.Errorf("task %+v\n%s", got, r.logs)
	}
}

var uuidPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

// At cage's stop, the actor says which developers it waits for; at the
// second stop, it stops them, and the session chosen before the start stays
// recorded.
func TestAgentActorWaitsAndStopsNow(t *testing.T) {
	defer func(g time.Duration) { stopGrace = g }(stopGrace)
	stopGrace = 2 * time.Second
	r := newActorRig(t, `trap 'exit 143' TERM; sleep 30 & wait`, true)
	tk, _ := r.store.Add(ctx0, "t", "")
	if err := r.a.Start(ctx0, tk); err != nil {
		t.Fatal(err)
	}
	now := make(chan struct{})
	done := make(chan struct{})
	stopped, stop := context.WithCancel(ctx0)
	stop() // cage is stopping
	go func() {
		r.a.WaitOrStop(stopped, now)
		close(done)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(r.logged(), "waiting for 1 developer(s) to pause at the end of their current tool ("+tk.Name+")") {
		if time.Now().After(deadline) {
			t.Fatalf("no word of the wait:\n%s", r.logged())
		}
		time.Sleep(20 * time.Millisecond)
	}
	close(now)
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the developer was not stopped")
	}
	got, _ := r.store.Get(ctx0, tk.Name)
	if !uuidPattern.MatchString(got.Session) {
		t.Errorf("session %q", got.Session)
	}
}

// A run cage stopped is not judged, and is kept as stopped, also when it
// went on after the stop and ended with a question or a wait; one that
// ended as ready, or with a question or a wait and no stop before it, as it
// was stopped is judged as any other.
func TestAgentActorKeepsAStoppedRun(t *testing.T) {
	defer func(g time.Duration) { stopGrace = g }(stopGrace)
	stopGrace = 2 * time.Second
	for _, tc := range []struct {
		name, onTerm string
		stopped      bool
	}{
		{"killed", `echo '{"type":"result","session_id":"s1","result":""}'; exit 143`, true},
		{"no result", `echo '{"type":"system","subtype":"init","session_id":"s1"}'; exit 143`, true},
		{"before claude", `exit 143`, false},
		{"question", `echo '{"type":"result","session_id":"s1","structured_output":{"status":"question","question":"A or B?"}}'; exit 0`, false},
		{"question after a stop", `echo '{"type":"result","session_id":"s1","result":""}'; echo '{"type":"result","session_id":"s1","structured_output":{"status":"question","question":"cage is stopping"}}'; exit 0`, true},
		{"wait", `echo '{"type":"result","session_id":"s1","structured_output":{"status":"wait","wait_reason":"cage is stopping","wait_minutes":5}}'; exit 0`, false},
		{"wait after a stop", `echo '{"type":"result","session_id":"s1","result":""}'; echo '{"type":"result","session_id":"s1","structured_output":{"status":"wait","wait_reason":"cage is stopping","wait_minutes":5}}'; exit 0`, true},
		{"ready", `echo '{"type":"result","session_id":"s1","structured_output":{"status":"ready","report":"r"}}'; exit 0`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newActorRig(t, `on_term() { `+tc.onTerm+`; }; trap on_term TERM; : > "$(dirname "$0")/trapped"; sleep 30 & wait`, true)
			var judged []dispatch.Outcome
			r.a.Ended = func(_ context.Context, _ string, o dispatch.Outcome) error {
				judged = append(judged, o)
				return nil
			}
			tk, _ := r.store.Add(ctx0, "t", "")
			if err := r.a.Start(ctx0, tk); err != nil {
				t.Fatal(err)
			}
			// Stopped once the developer would see it.
			for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
				if _, err := os.Stat(filepath.Join(r.dir, "trapped")); err == nil {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("the developer did not start")
				}
			}
			r.a.StopNow()
			r.a.Wait()
			w, _ := r.store.Wakes(ctx0, tk.Name)
			if w.Stopped != tc.stopped {
				t.Errorf("stopped = %v\n%s", w.Stopped, r.logged())
			}
			if tc.stopped && len(judged) != 0 {
				t.Errorf("a stopped run was judged: %v", judged)
			}
			if want := map[string]string{"ready": "ready", "question": "question", "wait": "wait"}[tc.name]; want != "" && (len(judged) != 1 || judged[0].Status != want) {
				t.Errorf("judged %v, want %s", judged, want)
			}
		})
	}
}

// A run that ends of itself is not kept as stopped.
func TestAgentActorARunNotStoppedIsJudged(t *testing.T) {
	r := newActorRig(t, `echo '{"type":"result","session_id":"s1","result":""}'`, true)
	judged := 0
	r.a.Ended = func(context.Context, string, dispatch.Outcome) error { judged++; return nil }
	tk, _ := r.store.Add(ctx0, "t", "")
	if err := r.a.Start(ctx0, tk); err != nil {
		t.Fatal(err)
	}
	r.a.Wait()
	if w, _ := r.store.Wakes(ctx0, tk.Name); w.Stopped || judged != 1 {
		t.Errorf("stopped = %v, judged %d times", w.Stopped, judged)
	}
}

// A developer that ends before it holds the lock is an error of Start.
func TestAgentActorEndedBeforeTheLock(t *testing.T) {
	r := newActorRig(t, "echo oops >&2; exit 3", false)
	tk, _ := r.store.Add(ctx0, "t", "")
	err := r.a.Start(ctx0, tk)
	r.a.Wait()
	if err == nil || !strings.Contains(err.Error(), "before it held the lock") {
		t.Errorf("err = %v", err)
	}
}

// Start does not wait for the developer to end.
func TestAgentActorDoesNotWaitForTheEnd(t *testing.T) {
	r := newActorRig(t, `sleep 3; echo '{"type":"result","session_id":"late"}'`, true)
	tk, _ := r.store.Add(ctx0, "t", "")
	t0 := time.Now()
	if err := r.a.Start(ctx0, tk); err != nil {
		t.Fatal(err)
	}
	if time.Since(t0) > 2*time.Second {
		t.Error("Start waited for the developer")
	}
	r.a.Wait()
	if got, _ := r.store.Get(ctx0, tk.Name); got.Session != "late" {
		t.Errorf("session = %q", got.Session)
	}
}

func wakeOf(tk state.Task, msg string) dispatch.Wake {
	return dispatch.Wake{Task: tk, Why: "a conflict", Message: msg}
}

// Wake resumes the recorded session with the wake message, and
// records the session the result says.
func TestAgentActorWakeResumes(t *testing.T) {
	r := newActorRig(t, `echo '{"type":"result","session_id":"sess-1"}'`, true)
	tk, _ := r.store.Add(ctx0, "t", "")
	r.store.SetSession(ctx0, tk.Name, "sess-1")
	tk, _ = r.store.Get(ctx0, tk.Name)
	w := wakeOf(tk, "it conflicts")
	if err := r.a.Wake(ctx0, w); err != nil {
		t.Fatal(err)
	}
	r.a.Wait()
	args, _ := os.ReadFile(filepath.Join(r.dir, "args.txt"))
	if !strings.Contains(string(args), "--resume\nsess-1\n-p\n--\n"+w.Message+"\n") || !strings.Contains(string(args), "--append-system-prompt") {
		t.Errorf("args:\n%s", args)
	}
	if got, _ := r.store.Get(ctx0, tk.Name); got.Session != "sess-1" {
		t.Errorf("session = %q", got.Session)
	}
}

// The runs that start while the task holds the extra place are on the model
// given with it, as the store has it then, not as the dispatcher read it.
func TestAgentActorRunsOnTheExtraPlacesModel(t *testing.T) {
	r := newActorRig(t, `case "$*" in *"--resume gone"*) echo 'No conversation found with session ID: gone' >&2; exit 1;; esac
echo '{"type":"result","session_id":"sess-1"}'`, true)
	tk, _ := r.store.Add(ctx0, "t", "")
	other, _ := r.store.Add(ctx0, "other", "")
	// ran checks the last run: the model of its --model, "" for none, before
	// the "--". cage.yaml names no model here, so a resume without the extra
	// place's is told "default": claude would stay on the session's last one.
	ran := func(what, model string, run func() error) {
		t.Helper()
		before := len(r.logged())
		if err := run(); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		r.a.Wait()
		b, _ := os.ReadFile(filepath.Join(r.dir, "args.txt"))
		own, _, _ := strings.Cut(string(b), "\n--\n")
		if got := strings.Contains(own, "\n--model\n"+model); strings.Contains(own, "--model") != (model != "") || model != "" && !got {
			t.Errorf("%s: want the model %q in:\n%s", what, model, own)
		}
		extra := model
		if model == "default" {
			extra = ""
		}
		if logs := r.logged()[before:]; strings.Contains(logs, " model=") != (extra != "") || !strings.Contains(logs, extra) {
			t.Errorf("%s: want the model %q in the log:\n%s", what, model, logs)
		}
		// Kept with the run's stream, for whose usage limit it speaks of.
		kept := ""
		streams, _ := filepath.Glob(filepath.Join(r.a.Agent.StateDir(), "sessions", tk.Name+"-*.jsonl"))
		if b, err := os.ReadFile(strings.TrimSuffix(streams[len(streams)-1], ".jsonl") + ".extra-model"); err == nil {
			kept = strings.TrimSpace(string(b))
		}
		if kept != extra {
			t.Errorf("%s: kept the model %q with the stream, want %q", what, kept, extra)
		}
	}
	give := func(name, model string) {
		t.Helper()
		if err := r.store.GiveExtra(ctx0, name, model); err != nil {
			t.Fatal(err)
		}
	}
	start := func() error { return r.a.Start(ctx0, tk) }
	wake := func() error {
		w := tk
		w.Session = "sess-1"
		return r.a.Wake(ctx0, wakeOf(w, "x"))
	}
	ran("no extra place", "", start)
	give(tk.Name, "fable")
	ran("the start", "fable", start)
	ran("the wake", "fable", wake)
	ran("a new session for one that is gone", "fable", func() error {
		w := tk
		w.Session = "gone"
		return r.a.Wake(ctx0, wakeOf(w, "x"))
	})
	give(tk.Name, "opus")
	ran("another model", "opus", wake)
	give(tk.Name, "")
	ran("given again without a model", "default", wake)
	give(tk.Name, "fable")
	if err := r.store.TakeExtra(ctx0, tk.Name); err != nil {
		t.Fatal(err)
	}
	ran("--off", "default", wake)
	give(other.Name, "fable")
	ran("the place is another task's", "default", wake)

	// With a model in cage.yaml, cage agent run gives that one.
	r.a.Agent.Model = "sonnet"
	ran("the setting's model", "", wake)
}

// When the session is not found, a new one is started with the task and the
// wake message, and it is recorded.
func TestAgentActorWakeStartsANewSession(t *testing.T) {
	// What claude does (checked by hand): nothing on stdout, the text on
	// stderr, exit 1.
	script := `case "$*" in *--resume*) echo 'No conversation found with session ID: old' >&2; exit 1;; esac
for a in "$@"; do printf '%s\n' "$a"; done > "$(dirname "$0")/args2.txt"
echo '{"type":"result","session_id":"new-1"}'`
	r := newActorRig(t, script, true)
	tk, _ := r.store.Add(ctx0, "the title", "the body")
	r.store.SetSession(ctx0, tk.Name, "old")
	tk, _ = r.store.Get(ctx0, tk.Name)
	w := wakeOf(tk, "it conflicts")
	if err := r.a.Wake(ctx0, w); err != nil {
		t.Fatal(err)
	}
	r.a.Wait()
	args, _ := os.ReadFile(filepath.Join(r.dir, "args2.txt"))
	if strings.Contains(string(args), "--resume") || !strings.Contains(string(args), "the title") || !strings.Contains(string(args), "the body") || !strings.Contains(string(args), "it conflicts") {
		t.Errorf("args:\n%s", args)
	}
	if got, _ := r.store.Get(ctx0, tk.Name); got.Session != "new-1" || !strings.Contains(r.logs.String(), "the session is gone") {
		t.Errorf("session = %q\n%s", got.Session, r.logs)
	}
}

// A task with no session gets a new one.
func TestAgentActorWakeWithoutASession(t *testing.T) {
	r := newActorRig(t, `echo '{"type":"result","session_id":"fresh"}'`, true)
	tk, _ := r.store.Add(ctx0, "t", "")
	if err := r.a.Wake(ctx0, wakeOf(tk, "x")); err != nil {
		t.Fatal(err)
	}
	r.a.Wait()
	args, _ := os.ReadFile(filepath.Join(r.dir, "args.txt"))
	if strings.Contains(string(args), "--resume") {
		t.Errorf("args:\n%s", args)
	}
	if got, _ := r.store.Get(ctx0, tk.Name); got.Session != "fresh" {
		t.Errorf("session = %q", got.Session)
	}
}

// A task that started before (it has a worktree) is not started
// from nothing: the recorded session is resumed with the revised task.
func TestAgentActorStartResumesARevisedTask(t *testing.T) {
	r := newActorRig(t, `echo '{"type":"result","session_id":"sess-1"}'`, true)
	tk, _ := r.store.Add(ctx0, "the new title", "the new body")
	r.store.SetSession(ctx0, tk.Name, "sess-1")
	tk, _ = r.store.Get(ctx0, tk.Name)
	if err := os.MkdirAll(r.a.Agent.TaskWorktree(tk.Name), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := r.a.Start(ctx0, tk); err != nil {
		t.Fatal(err)
	}
	r.a.Wait()
	args, _ := os.ReadFile(filepath.Join(r.dir, "args.txt"))
	for _, want := range []string{"--resume\nsess-1\n", "was revised", "the new title", "the new body"} {
		if !strings.Contains(string(args), want) {
			t.Errorf("args lack %q:\n%s", want, args)
		}
	}
}

// With no session, a new one starts in the same worktree, with the task.
func TestAgentActorStartRevisedTaskWithoutASession(t *testing.T) {
	r := newActorRig(t, `echo '{"type":"result","session_id":"fresh"}'`, true)
	tk, _ := r.store.Add(ctx0, "the new title", "the new body")
	os.MkdirAll(r.a.Agent.TaskWorktree(tk.Name), 0o700)
	if err := r.a.Start(ctx0, tk); err != nil {
		t.Fatal(err)
	}
	r.a.Wait()
	args, _ := os.ReadFile(filepath.Join(r.dir, "args.txt"))
	if strings.Contains(string(args), "--resume") || !strings.Contains(string(args), "the new title") || !strings.Contains(string(args), "was revised") {
		t.Errorf("args:\n%s", args)
	}
	if got, _ := r.store.Get(ctx0, tk.Name); got.Session != "fresh" {
		t.Errorf("session = %q", got.Session)
	}
}

// The developer's own reply may quote claude's error text: only the error
// fields decide, and the session is kept.
func TestAgentActorWakeKeepsTheSessionOnAReplyThatQuotesTheError(t *testing.T) {
	r := newActorRig(t, `echo '{"type":"result","is_error":false,"session_id":"sess-2","result":"No conversation found"}'`, true)
	tk, _ := r.store.Add(ctx0, "t", "")
	r.store.SetSession(ctx0, tk.Name, "sess-1")
	tk, _ = r.store.Get(ctx0, tk.Name)
	if err := r.a.Wake(ctx0, wakeOf(tk, "x")); err != nil {
		t.Fatal(err)
	}
	r.a.Wait()
	args, _ := os.ReadFile(filepath.Join(r.dir, "args.txt"))
	if !strings.Contains(string(args), "--resume") {
		t.Errorf("a new session was started:\n%s", args)
	}
	if got, _ := r.store.Get(ctx0, tk.Name); got.Session != "sess-2" {
		t.Errorf("session = %q", got.Session)
	}
}

// A resume that crashes is an error; no new session is started, and the
// recorded one stays.
func TestAgentActorWakeCrashedResumeKeepsTheSession(t *testing.T) {
	r := newActorRig(t, `echo oops >&2; exit 3`, false)
	tk, _ := r.store.Add(ctx0, "t", "")
	r.store.SetSession(ctx0, tk.Name, "sess-1")
	tk, _ = r.store.Get(ctx0, tk.Name)
	err := r.a.Wake(ctx0, wakeOf(tk, "x"))
	r.a.Wait()
	if err == nil {
		t.Error("no error")
	}
	if got, _ := r.store.Get(ctx0, tk.Name); got.Session != "sess-1" {
		t.Errorf("session = %q", got.Session)
	}
	if r.a.Running(tk.Name) {
		t.Error("still running after the end")
	}
}

// The task is busy for the dispatcher while the actor has a run for it,
// even with no lock held.
func TestAgentActorRunningWhileInFlight(t *testing.T) {
	r := newActorRig(t, `sleep 1; echo '{"type":"result","session_id":"s"}'`, true)
	tk, _ := r.store.Add(ctx0, "t", "")
	if err := r.a.Start(ctx0, tk); err != nil {
		t.Fatal(err)
	}
	if !r.a.Running(tk.Name) {
		t.Error("not running during the run")
	}
	r.a.Wait()
	if r.a.Running(tk.Name) {
		t.Error("running after the run")
	}
}

// A JSON result whose error field says the session is gone is taken too.
func TestAgentActorWakeStartsANewSessionOnAJSONError(t *testing.T) {
	script := `case "$*" in *--resume*) echo '{"type":"result","is_error":true,"session_id":"x","errors":["No conversation found with session ID: old"]}'; exit 1;; esac
echo '{"type":"result","session_id":"new-1"}'`
	r := newActorRig(t, script, true)
	tk, _ := r.store.Add(ctx0, "t", "")
	r.store.SetSession(ctx0, tk.Name, "old")
	tk, _ = r.store.Get(ctx0, tk.Name)
	if err := r.a.Wake(ctx0, wakeOf(tk, "x")); err != nil {
		t.Fatal(err)
	}
	r.a.Wait()
	if got, _ := r.store.Get(ctx0, tk.Name); got.Session != "new-1" {
		t.Errorf("session = %q\n%s", got.Session, r.logs)
	}
}

// Only claude's sentence about the resumed session counts: another line on
// stderr that says "no conversation found" is a crash, and keeps it.
func TestAgentActorWakeKeepsTheSessionOnOtherStderr(t *testing.T) {
	r := newActorRig(t, `echo 'no conversation found with session id: other' >&2; echo 'a test said: No conversation found with session ID: sess-1' >&2; exit 1`, false)
	tk, _ := r.store.Add(ctx0, "t", "")
	r.store.SetSession(ctx0, tk.Name, "sess-1")
	tk, _ = r.store.Get(ctx0, tk.Name)
	if err := r.a.Wake(ctx0, wakeOf(tk, "x")); err == nil {
		t.Fatal("a crashed resume was not an error")
	}
	r.a.Wait()
	if got, _ := r.store.Get(ctx0, tk.Name); got.Session != "sess-1" {
		t.Errorf("session = %q", got.Session)
	}
}

// A resume that went on but exited non-zero records its new session.
func TestAgentActorWakeKeepsANewSessionAfterANonZeroExit(t *testing.T) {
	r := newActorRig(t, `echo '{"type":"result","is_error":false,"session_id":"sess-2"}'; exit 1`, true)
	tk, _ := r.store.Add(ctx0, "t", "")
	r.store.SetSession(ctx0, tk.Name, "sess-1")
	tk, _ = r.store.Get(ctx0, tk.Name)
	r.a.Wake(ctx0, wakeOf(tk, "x"))
	r.a.Wait()
	if got, _ := r.store.Get(ctx0, tk.Name); got.Session != "sess-2" {
		t.Errorf("session = %q", got.Session)
	}
}

// Only a run known not to have worked is dispatch.ErrNotStarted, which the
// dispatcher counts: one that failed while the lock was looked at all
// along. One that ended well, or whose lock could not be looked at, may
// have held it unseen.
func TestEndedErrIsNotStartedOnlyWhenSure(t *testing.T) {
	failed := errors.New("claude not found")
	for _, c := range []struct {
		err   error
		blind bool
		want  bool
	}{
		{failed, false, true},
		{failed, true, false},
		{nil, false, false},
		{nil, true, false},
	} {
		got := endedErr("/r.json", c.err, c.blind)
		if errors.Is(got, dispatch.ErrNotStarted) != c.want || !strings.Contains(got.Error(), "/r.json") {
			t.Errorf("endedErr(%v, blind %v) = %v", c.err, c.blind, got)
		}
	}
}

// Once a run has ended and its session is
// kept, Ended is told what its structured output says; a result with none
// is an end that said nothing.
func TestAgentActorTellsHowTheRunEnded(t *testing.T) {
	for name, c := range map[string]struct {
		out  string
		want dispatch.Outcome
	}{
		"question":            {`{"type":"result","session_id":"s","structured_output":{"status":"question","question":"A or B?","report":"r"}}`, dispatch.Outcome{Status: "question", Question: "A or B?", Report: "r"}},
		"ready":               {`{"type":"result","session_id":"s","structured_output":{"status":"ready","report":"r"}}`, dispatch.Outcome{Status: "ready", Report: "r"}},
		"report not a string": {`{"type":"result","session_id":"s","structured_output":{"status":"question","question":"A or B?","report":{"x":1}}}`, dispatch.Outcome{Status: "question", Question: "A or B?"}},
		"nothing":             {`{"type":"result","session_id":"s","result":"done"}`, dispatch.Outcome{}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newActorRig(t, "echo '"+c.out+"'", true)
			var got []dispatch.Outcome
			var session string
			r.a.Ended = func(_ context.Context, n string, o dispatch.Outcome) error {
				tk, _ := r.store.Get(ctx0, n)
				session = tk.Session
				got = append(got, o)
				return nil
			}
			tk, _ := r.store.Add(ctx0, "the title", "")
			if err := r.a.Start(ctx0, tk); err != nil {
				t.Fatal(err)
			}
			r.a.Wait()
			if len(got) != 1 || got[0] != c.want || session != "s" {
				t.Errorf("Ended was told %v (session %q), want %v after the session was kept", got, session, c.want)
			}
		})
	}
}

// An end that cannot be applied (GitHub fails as it is read) is told again:
// the developer says it once, and the task stays the actor's until it is
// applied or given up.
func TestAgentActorTellsTheEndAgainAfterAFailure(t *testing.T) {
	for name, c := range map[string]struct {
		fails, tries int
	}{
		"a failure that passes": {2, 3},
		"one that does not":     {10, 3},
	} {
		t.Run(name, func(t *testing.T) {
			r := newActorRig(t, `echo '{"type":"result","session_id":"s","structured_output":{"status":"ready","report":"r"}}'`, true)
			r.a.EndedRetry = []time.Duration{time.Millisecond, time.Millisecond}
			tries, whileRunning := 0, true
			tk, _ := r.store.Add(ctx0, "the title", "")
			r.a.Ended = func(_ context.Context, n string, o dispatch.Outcome) error {
				tries++
				whileRunning = whileRunning && r.a.Running(n) && o.Status == "ready"
				if tries <= c.fails {
					return errors.New("502 Bad Gateway")
				}
				return nil
			}
			if err := r.a.Start(ctx0, tk); err != nil {
				t.Fatal(err)
			}
			r.a.Wait()
			if tries != c.tries || !whileRunning {
				t.Errorf("told %d times (the task the actor's each time: %v), want %d", tries, whileRunning, c.tries)
			}
		})
	}
}

// A run with no session did not run the developer: Ended is not told, so
// that it does not take the pull request as the developer left it.
func TestAgentActorDoesNotTellARunThatDidNotRun(t *testing.T) {
	r := newActorRig(t, `echo 'cage: claude not found' >&2; exit 1`, false)
	told := 0
	r.a.Ended = func(context.Context, string, dispatch.Outcome) error { told++; return nil }
	tk, _ := r.store.Add(ctx0, "the title", "")
	if err := r.a.Start(ctx0, tk); err == nil {
		t.Fatal("a run that did not start was not an error")
	}
	r.a.Wait()
	if told != 0 {
		t.Errorf("Ended was told %d times", told)
	}
}

// A new session is told every open pull request of the task's branches.
func TestFreshMessageListsTheStack(t *testing.T) {
	testenv.NeedsPorts(t)
	name := agent.TaskName(42)
	b1, b2 := agent.StackBranch(name, 1), agent.StackBranch(name, 2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("head") {
		case "":
			fmt.Fprintf(w, `[{"ref":"refs/heads/%s","object":{"sha":"a"}},{"ref":"refs/heads/%s","object":{"sha":"b"}}]`, b1, b2)
		case "o:" + b1:
			w.Write([]byte(`[{"number":7,"head":{"sha":"a"},"base":{"ref":"main"}}]`))
		default:
			fmt.Fprintf(w, `[{"number":8,"head":{"sha":"b"},"base":{"ref":"%s"}}]`, b1)
		}
	}))
	defer srv.Close()
	a := &AgentActor{LogActor: dispatch.LogActor{Log: slog.New(slog.DiscardHandler)}, Repo: "o/r",
		GitHub: github.New(&gate.GitHub{Base: srv.URL, HTTPClient: srv.Client(), Token: func(context.Context, string) (string, error) { return "t", nil }})}
	got := a.freshMessage(context.Background(), state.Task{Name: name, Title: "t"}, "wake")
	for _, want := range []string{"#7", "branch " + b1 + ", base main", "#8", "base " + b1, "Read them"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in %q", want, got)
		}
	}
}

// The stream's events before the result are not the result, and a stream
// with no result event has none.
func TestReadResultTakesTheLastResultEvent(t *testing.T) {
	dir := t.TempDir()
	for name, c := range map[string]struct {
		stream  string
		ok      bool
		session string
	}{
		"events then the result": {`{"type":"system","subtype":"init","session_id":"s1"}` + "\n" +
			`{"type":"assistant","message":{"content":[{"type":"text","text":"working"}]},"session_id":"s1"}` + "\n" +
			`{"type":"result","session_id":"s1","structured_output":{"status":"ready","report":"r"}}` + "\n", true, "s1"},
		"no newline at the end": {`{"type":"system","session_id":"s1"}` + "\n" + `{"type":"result","session_id":"s2"}`, true, "s2"},
		"cut before the result": {`{"type":"system","subtype":"init","session_id":"s1"}` + "\n" + `{"type":"assist`, false, ""},
		"empty":                 {"", false, ""},
	} {
		p := filepath.Join(dir, strings.ReplaceAll(name, " ", "-")+".jsonl")
		if err := os.WriteFile(p, []byte(c.stream), 0o600); err != nil {
			t.Fatal(err)
		}
		r, ok := readResult(p)
		if ok != c.ok || r.SessionID != c.session {
			t.Errorf("%s: %v %q, want %v %q", name, ok, r.SessionID, c.ok, c.session)
		}
	}
	if _, ok := readResult(filepath.Join(dir, "missing.jsonl")); ok {
		t.Error("a missing stream has a result")
	}
}

// cage agent check --pause-file stops the agent at the end of its tool when
// the file is there, and says nothing when it is not.
func TestAgentCheckPause(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "pause")
	for _, there := range []bool{false, true} {
		if there {
			os.WriteFile(file, nil, 0o600)
		}
		env, out, errb := testEnv(dir)
		if code := Main(ctx0, []string{"cage", "agent", "check", "--hook", "--pause-file", file}, env); code != 0 {
			t.Fatalf("code %d: %s", code, errb)
		}
		if got := strings.Contains(out.String(), `"continue":false`); got != there {
			t.Errorf("there %v: stdout %q", there, out)
		}
	}
	// Not after the structured output: the run ends with it.
	env, out, errb := testEnv(dir)
	env.Stdin = strings.NewReader(`{"tool_name":"StructuredOutput"}`)
	if code := Main(ctx0, []string{"cage", "agent", "check", "--hook", "--pause-file", file}, env); code != 0 || out.Len() != 0 {
		t.Errorf("after the structured output: code %d, stdout %q, stderr %q", code, out, errb)
	}
	for _, args := range [][]string{{"--pause-file", file}, {"--hook"}, {"--hook", "--pause-file", file, "--worktree", dir}} {
		env, _, _ := testEnv(dir)
		if code := Main(ctx0, append([]string{"cage", "agent", "check"}, args...), env); code == 0 {
			t.Errorf("%q passed", args)
		}
	}
}

// At cage's stop, the developers are paused: the pause file is put, a run
// that ends with no structured output is kept as stopped, and the file is
// gone once they have ended.
func TestAgentActorPauses(t *testing.T) {
	stoppedResult := `{"type":"result","session_id":"s1","result":""}`
	// The hook stopped the run, and claude went on (a background task's
	// end woke it): the developer said that cage is stopping, as a
	// question or as a wait.
	wokenAfter := stoppedResult + "'\necho '" + `{"type":"result","session_id":"s1","structured_output":{"status":"question","question":"cage is stopping"}}`
	waitAfter := stoppedResult + "'\necho '" + `{"type":"result","session_id":"s1","structured_output":{"status":"wait","wait_reason":"cage is stopping","wait_minutes":5}}`
	for name, results := range map[string]string{"stopped": stoppedResult, "woken after the stop": wokenAfter, "waits after the stop": waitAfter} {
		t.Run(name, func(t *testing.T) { testAgentActorPauses(t, results) })
	}
}

func testAgentActorPauses(t *testing.T, results string) {
	r := newActorRig(t, "", true)
	pause := r.a.Agent.PauseFile()
	script := "while [ ! -e '" + pause + "' ]; do sleep 0.05; done\necho '{\"type\":\"system\",\"subtype\":\"init\",\"session_id\":\"s1\"}'\necho '" + results + "'"
	body, _ := os.ReadFile(r.a.Cage)
	os.WriteFile(r.a.Cage, append(body, []byte(script+"\n")...), 0o700)
	judged := 0
	r.a.Ended = func(context.Context, string, dispatch.Outcome) error { judged++; return nil }
	tk, _ := r.store.Add(ctx0, "t", "")
	if err := r.a.Start(ctx0, tk); err != nil {
		t.Fatal(err)
	}
	stopped, stop := context.WithCancel(ctx0)
	stop()
	done := make(chan struct{})
	go func() {
		r.a.WaitOrStop(stopped, make(chan struct{}))
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatalf("the developer was not paused:\n%s", r.logged())
	}
	if w, _ := r.store.Wakes(ctx0, tk.Name); !w.Stopped || judged != 0 {
		t.Errorf("stopped = %v, judged %d times\n%s", w.Stopped, judged, r.logged())
	}
	if !strings.Contains(r.logged(), "pause at the end of their current tool") {
		t.Errorf("no word of the pause:\n%s", r.logged())
	}
	if _, err := os.Stat(pause); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the pause file is left: %v", err)
	}
}

// A run that took the lock and failed before claude said anything did not
// give the operator's note: it waits again. One that claude began did.
func TestAgentActorPutsBackANoteClaudeDidNotRead(t *testing.T) {
	for script, want := range map[string]string{
		"exit 3": "the note",
		`echo '{"type":"system","subtype":"init"}'; exit 3`: "",
	} {
		for _, session := range []string{"", "sess-1"} {
			r := newActorRig(t, script, true)
			tk, _ := r.store.Add(ctx0, "t", "")
			r.store.Start(ctx0, tk.Name)
			if session != "" {
				r.store.SetSession(ctx0, tk.Name, session)
			}
			tk, _ = r.store.Get(ctx0, tk.Name)
			tk.Note = "the note" // taken from the store by the dispatcher
			if err := r.a.Wake(ctx0, wakeOf(tk, "x")); err != nil {
				t.Fatal(err)
			}
			r.a.Wait()
			if got, err := r.store.NoteOf(ctx0, tk.Name); err != nil || got != want {
				t.Errorf("%q, session %q: note %q %v, want %q", script, session, got, err, want)
			}
		}
	}
}
