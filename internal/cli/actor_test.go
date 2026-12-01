package cli

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yagihash/cage/internal/agent"
	"github.com/yagihash/cage/internal/dispatch"
	"github.com/yagihash/cage/internal/task"
)

var ctx0 = context.Background()

// actorRig has an AgentActor whose cage is a script that writes what it was
// given to args.txt and then runs the script of the test.
type actorRig struct {
	a     *AgentActor
	store *task.Store
	dir   string
	logs  *bytes.Buffer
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
	return &actorRig{store: store, dir: dir, logs: logs, a: &AgentActor{
		LogActor: dispatch.LogActor{Log: slog.New(slog.NewTextHandler(w, nil))},
		Store:    store, Agent: ac, AgentYAML: filepath.Join(dir, "agent.yaml"), Prompt: filepath.Join(dir, "developer.md"),
		Cage: cage, Stderr: w, Busy: func(string) (bool, error) { return busy, nil }, LockWait: 5 * time.Second,
	}}
}

// ADR-037: Start runs cage agent run for the task, with the prompt and the
// task's title and body, and keeps the result and the session.
func TestAgentActorStartsAndKeepsTheSession(t *testing.T) {
	r := newActorRig(t, `echo '{"session_id":"sess-42","result":"done"}'`, true)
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
	want := []string{"agent", "run", "--config", filepath.Join(r.dir, "agent.yaml"), "--role", "dev", "--task", tk.Name, "--",
		"--append-system-prompt", "You are the developer.", "", "--output-format", "json", "--json-schema", endSchema, "-p", "the title", "", "the body"}
	if string(args) != strings.Join(want, "\n")+"\n" {
		t.Errorf("args:\n%s\nwant\n%s", args, strings.Join(want, "\n"))
	}
	files, _ := filepath.Glob(filepath.Join(r.a.Agent.StateDir(), "sessions", tk.Name+"-*.json"))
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

// A developer that ends with no session id is logged, and the task is left.
func TestAgentActorWithoutASessionLeavesTheTask(t *testing.T) {
	r := newActorRig(t, `echo '{"result":"no id"}'`, true)
	tk, _ := r.store.Add(ctx0, "t", "")
	if err := r.a.Start(ctx0, tk); err != nil {
		t.Fatal(err)
	}
	r.a.Wait()
	got, _ := r.store.Get(ctx0, tk.Name)
	if got.Session != "" || got.State != task.Waiting || !strings.Contains(r.logs.String(), "no session id") {
		t.Errorf("task %+v\n%s", got, r.logs)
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
	r := newActorRig(t, `sleep 3; echo '{"session_id":"late"}'`, true)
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

func wakeOf(tk task.Task, msg string) dispatch.Wake {
	return dispatch.Wake{Task: tk, Findings: []dispatch.Finding{{Reason: "conflict", Kind: dispatch.Fix, Message: msg}}}
}

// ADR-037: Wake resumes the recorded session with the wake message, and
// records the session the result says.
func TestAgentActorWakeResumes(t *testing.T) {
	r := newActorRig(t, `echo '{"session_id":"sess-1"}'`, true)
	tk, _ := r.store.Add(ctx0, "t", "")
	r.store.SetSession(ctx0, tk.Name, "sess-1")
	tk, _ = r.store.Get(ctx0, tk.Name)
	w := wakeOf(tk, "it conflicts")
	if err := r.a.Wake(ctx0, w); err != nil {
		t.Fatal(err)
	}
	r.a.Wait()
	args, _ := os.ReadFile(filepath.Join(r.dir, "args.txt"))
	if !strings.Contains(string(args), "--resume\nsess-1\n-p\n"+w.Message()+"\n") || !strings.Contains(string(args), "--append-system-prompt") {
		t.Errorf("args:\n%s", args)
	}
	if got, _ := r.store.Get(ctx0, tk.Name); got.Session != "sess-1" {
		t.Errorf("session = %q", got.Session)
	}
}

// When the session is not found, a new one is started with the task and the
// wake message, and it is recorded.
func TestAgentActorWakeStartsANewSession(t *testing.T) {
	// What claude does (checked by hand): nothing on stdout, the text on
	// stderr, exit 1.
	script := `case "$*" in *--resume*) echo 'No conversation found with session ID: old' >&2; exit 1;; esac
for a in "$@"; do printf '%s\n' "$a"; done > "$(dirname "$0")/args2.txt"
echo '{"session_id":"new-1"}'`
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
	r := newActorRig(t, `echo '{"session_id":"fresh"}'`, true)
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

// ADR-048: a task that started before (it has a worktree) is not started
// from nothing: the recorded session is resumed with the revised task.
func TestAgentActorStartResumesARevisedTask(t *testing.T) {
	r := newActorRig(t, `echo '{"session_id":"sess-1"}'`, true)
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
	r := newActorRig(t, `echo '{"session_id":"fresh"}'`, true)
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
	r := newActorRig(t, `echo '{"is_error":false,"session_id":"sess-2","result":"No conversation found"}'`, true)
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
	r := newActorRig(t, `sleep 1; echo '{"session_id":"s"}'`, true)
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
echo '{"session_id":"new-1"}'`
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
	r := newActorRig(t, `echo '{"is_error":false,"session_id":"sess-2"}'; exit 1`, true)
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

// ADR-20261201T004307Z-c7a5e86a: once a run has ended and its session is
// kept, Ended is told what its structured output says; a result with none
// is an end that said nothing.
func TestAgentActorTellsHowTheRunEnded(t *testing.T) {
	for name, c := range map[string]struct {
		out  string
		want dispatch.Outcome
	}{
		"question": {`{"session_id":"s","structured_output":{"status":"question","question":"A or B?","report":"r"}}`, dispatch.Outcome{Status: "question", Question: "A or B?"}},
		"ready":    {`{"session_id":"s","structured_output":{"status":"ready","report":"r"}}`, dispatch.Outcome{Status: "ready"}},
		"nothing":  {`{"session_id":"s","result":"done"}`, dispatch.Outcome{}},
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
