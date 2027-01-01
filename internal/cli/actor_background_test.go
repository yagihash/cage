package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yagihash/cage/internal/dispatch"
)

// The lines of a made-up stream of a developer that starts a command in the
// background, ends its turn, and is stopped.
const (
	bgInit    = `{"type":"system","subtype":"init","session_id":"s1"}`
	bgWork    = `{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Bash"}]},"parent_tool_use_id":null,"session_id":"s1"}`
	bgRuns    = `{"type":"system","subtype":"background_tasks_changed","tasks":[{"task_id":"b1","task_type":"local_bash","description":"x"}],"session_id":"s1"}`
	bgAgent   = `{"type":"system","subtype":"background_tasks_changed","tasks":[{"task_id":"a1","task_type":"local_agent","description":"x"}],"session_id":"s1"}`
	bgNone    = `{"type":"system","subtype":"background_tasks_changed","tasks":[],"session_id":"s1"}`
	bgStopped = `{"type":"system","subtype":"task_notification","task_id":"b1","status":"stopped","session_id":"s1"}`
	bgKilled  = `{"type":"system","subtype":"task_updated","task_id":"b1","patch":{"status":"killed"},"session_id":"s1"}`
	bgDone    = `{"type":"system","subtype":"task_notification","task_id":"b1","status":"completed","session_id":"s1"}`
	bgSub     = `{"type":"assistant","message":{"content":[{"type":"text","text":"x"}]},"parent_tool_use_id":"toolu_1","session_id":"s1"}`

	bgWait     = `{"type":"result","session_id":"s1","structured_output":{"status":"wait","wait_reason":"r","wait_minutes":60,"report":"r"}}`
	bgReady    = `{"type":"result","session_id":"s1","structured_output":{"status":"ready","report":"r"}}`
	bgCI       = `{"type":"result","session_id":"s1","structured_output":{"status":"ci","report":"r"}}`
	bgQuestion = `{"type":"result","session_id":"s1","structured_output":{"status":"question","question":"A or B?","report":"r"}}`
	bgPaused   = `{"type":"result","session_id":"s1","result":""}`
)

// say is the shell that writes the lines to the run's stream.
func say(lines ...string) string {
	var b strings.Builder
	for _, l := range lines {
		b.WriteString("echo '" + l + "'\n")
	}
	return b.String()
}

// onTerm is the shell that writes the lines at SIGTERM, and ends as cage
// agent run does then.
func onTerm(lines ...string) string {
	return "on_term() {\n: > \"$(dirname \"$0\")/termed\"\n" + say(lines...) + "exit 143\n}\ntrap on_term TERM\n"
}

// bgHang is the shell of a run that does not end of itself; ready says so to
// the test.
const bgHang = "\n: > \"$(dirname \"$0\")/ready\"\nsleep 30 & wait\n"

// untilPause is the shell that goes on once cage has asked to pause.
const untilPause = "while [ ! -e \"$PAUSE\" ]; do sleep 0.05; done\n"

// bgRig is a rig whose developer runs script, with $PAUSE the pause file.
func bgRig(t *testing.T, script string) (*actorRig, string, *[]dispatch.Outcome) {
	t.Helper()
	old := waitingPoll
	waitingPoll = 50 * time.Millisecond
	t.Cleanup(func() { waitingPoll = old })
	r := newActorRig(t, "", true)
	body, _ := os.ReadFile(r.a.Cage)
	if err := os.WriteFile(r.a.Cage, append(body, []byte("PAUSE='"+r.a.Agent.PauseFile()+"'\n"+script)...), 0o700); err != nil {
		t.Fatal(err)
	}
	judged := &[]dispatch.Outcome{}
	r.a.Ended = func(_ context.Context, _ string, o dispatch.Outcome) error {
		*judged = append(*judged, o)
		return nil
	}
	tk, _ := r.store.Add(ctx0, "t", "")
	if err := r.a.Start(ctx0, tk); err != nil {
		t.Fatal(err)
	}
	return r, tk.Name, judged
}

func waitFile(t *testing.T, path string) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("no %s", filepath.Base(path))
		}
	}
}

// firstStop is the first stop of cage up; done is closed once it is over,
// and now is the second stop.
func firstStop(r *actorRig) (done, now chan struct{}) {
	ctx, stop := context.WithCancel(ctx0)
	stop()
	done, now = make(chan struct{}), make(chan struct{})
	go func() {
		r.a.WaitOrStop(ctx, now)
		close(done)
	}()
	return done, now
}

func stopIsOver(t *testing.T, r *actorRig, done chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(8 * time.Second):
		r.a.StopNow()
		<-done
		t.Fatalf("the first stop did not end the run:\n%s", r.logged())
	}
}

// At the first stop, a run that has ended its turn and only waits for its
// background commands is stopped: the pause hook never comes to it. Its end
// is judged as at the second stop: a wait is lost with the commands, and the
// next start goes on with the session; the others stand.
func TestFirstStopEndsARunThatOnlyWaitsForItsBackground(t *testing.T) {
	gone := []string{bgStopped, bgKilled, bgNone}
	for name, c := range map[string]struct {
		script  string
		stopped bool
		status  string // what is judged, when it is not kept as stopped
	}{
		"wait": {onTerm(gone...) + say(bgInit, bgWork, bgRuns, bgWait) + bgHang, true, ""},
		// The list of what runs comes after the result.
		"wait, then the list": {onTerm(gone...) + say(bgInit, bgWork, bgWait, bgRuns) + bgHang, true, ""},
		"ready":               {onTerm(gone...) + say(bgInit, bgWork, bgRuns, bgReady) + bgHang, false, "ready"},
		"ci":                  {onTerm(gone...) + say(bgInit, bgWork, bgRuns, bgCI) + bgHang, false, "ci"},
		"question":            {onTerm(gone...) + say(bgInit, bgWork, bgRuns, bgQuestion) + bgHang, false, "question"},
		// The turn ends after the pause file is put.
		"ends its turn later": {onTerm(gone...) + say(bgInit, bgWork, bgRuns) + ": > \"$(dirname \"$0\")/ready\"\n" + untilPause + "sleep 0.2\n" + say(bgWait) + bgHang, true, ""},
		// The hook ends the turn, and the command it left keeps claude.
		"paused with a command left": {onTerm(gone...) + say(bgInit, bgWork, bgRuns) + ": > \"$(dirname \"$0\")/ready\"\n" + untilPause + say(bgPaused) + bgHang, true, ""},
		// A second turn, which another command's end began, has ended too.
		"second turn": {onTerm(gone...) + say(bgInit, bgWork, bgRuns, bgWait, bgDone, bgInit, bgWork, bgRuns, bgWait) + bgHang, true, ""},
	} {
		t.Run(name, func(t *testing.T) {
			r, task, judged := bgRig(t, c.script)
			waitFile(t, filepath.Join(r.dir, "ready"))
			done, _ := firstStop(r)
			stopIsOver(t, r, done)
			if w, _ := r.store.Wakes(ctx0, task); w.Stopped != c.stopped || w.N != 0 {
				t.Errorf("wakes %+v, want stopped %v and none counted\n%s", w, c.stopped, r.logged())
			}
			if c.stopped && len(*judged) != 0 || !c.stopped && (len(*judged) != 1 || (*judged)[0].Status != c.status) {
				t.Errorf("judged %+v, want %q", *judged, c.status)
			}
			if strings.Contains(r.logged(), "ended with an error") {
				t.Errorf("the end cage made is a warning:\n%s", r.logged())
			}
		})
	}
}

// At the first stop, a run at work is not stopped: it is left to the pause
// hook, or to its own end.
func TestFirstStopLeavesARunAtWork(t *testing.T) {
	for name, lines := range map[string][]string{
		"in its first turn": {bgInit, bgWork, bgRuns},
		// A command's end began a new turn, and another still runs.
		"in a new turn":                 {bgInit, bgWork, bgRuns, bgWait, bgDone, bgInit, bgRuns},
		"in a new turn, with no init":   {bgInit, bgWork, bgRuns, bgWait, bgWork},
		"ended, with nothing behind it": {bgInit, bgWork, bgRuns, bgNone, bgReady},
		// The hook stops a subagent at the end of its tool, as it does
		// the developer.
		"a subagent at work": {bgInit, bgWork, bgAgent, bgWait, bgSub},
	} {
		t.Run(name, func(t *testing.T) {
			r, _, _ := bgRig(t, onTerm()+say(lines...)+": > \"$(dirname \"$0\")/ready\"\n"+untilPause+"sleep 0.5\n"+say(bgReady))
			waitFile(t, filepath.Join(r.dir, "ready"))
			done, _ := firstStop(r)
			stopIsOver(t, r, done)
			if _, err := os.Stat(filepath.Join(r.dir, "termed")); err == nil {
				t.Errorf("the run was stopped:\n%s", r.logged())
			}
		})
	}
}

// How the end of a run is taken that the second stop ended: a wait whose
// background commands went with it, or that a new turn had followed, is not
// one to sit out; a wait for something else is.
func TestSecondStopAndTheWait(t *testing.T) {
	for name, c := range map[string]struct {
		before, atTerm []string
		stopped        bool
		status         string
	}{
		"its command was stopped":             {[]string{bgInit, bgRuns, bgWait}, []string{bgStopped, bgKilled, bgNone}, true, ""},
		"its command went with no word":       {[]string{bgInit, bgRuns, bgWait}, nil, true, ""},
		"its command ended, and it was ahead": {[]string{bgInit, bgRuns, bgWait, bgDone, bgNone}, nil, true, ""},
		"a new turn was cut":                  {[]string{bgInit, bgRuns, bgWait, bgDone, bgNone, bgInit, bgWork}, nil, true, ""},
		"nothing in the background":           {[]string{bgInit, bgWork, bgWait}, nil, false, "wait"},
		"its command had ended before":        {[]string{bgInit, bgRuns, bgDone, bgNone, bgWait}, nil, false, "wait"},
		"a question":                          {[]string{bgInit, bgRuns, bgQuestion}, []string{bgStopped, bgKilled, bgNone}, false, "question"},
		"ready, and a new turn was cut":       {[]string{bgInit, bgRuns, bgReady, bgDone, bgNone, bgInit}, nil, false, "ready"},
	} {
		t.Run(name, func(t *testing.T) {
			r, task, judged := bgRig(t, onTerm(c.atTerm...)+say(c.before...)+bgHang)
			waitFile(t, filepath.Join(r.dir, "ready"))
			r.a.StopNow()
			r.a.Wait()
			if w, _ := r.store.Wakes(ctx0, task); w.Stopped != c.stopped {
				t.Errorf("stopped = %v, want %v\n%s", w.Stopped, c.stopped, r.logged())
			}
			if c.stopped && len(*judged) != 0 || !c.stopped && (len(*judged) != 1 || (*judged)[0].Status != c.status) {
				t.Errorf("judged %+v, want %q", *judged, c.status)
			}
			if strings.Contains(r.logged(), "ended with an error") {
				t.Errorf("the end cage made is a warning:\n%s", r.logged())
			}
		})
	}
}

// A run that fails otherwise is still a warning: one cage did not stop,
// whatever its exit code, and one that ends with another code as it stops.
func TestOtherFailuresAreStillWarned(t *testing.T) {
	t.Run("not stopped", func(t *testing.T) {
		r, _, _ := bgRig(t, say(bgInit, bgWait)+"exit 143\n")
		r.a.Wait()
		if !strings.Contains(r.logged(), "ended with an error") {
			t.Errorf("no warning:\n%s", r.logged())
		}
	})
	t.Run("another code", func(t *testing.T) {
		r, _, _ := bgRig(t, "trap 'exit 3' TERM\n"+say(bgInit, bgRuns, bgWait)+bgHang)
		waitFile(t, filepath.Join(r.dir, "ready"))
		r.a.StopNow()
		r.a.Wait()
		if !strings.Contains(r.logged(), "ended with an error") {
			t.Errorf("no warning:\n%s", r.logged())
		}
	})
}

// A stream is read as it grows: a line half written is taken once, whole.
func TestDevStreamTail(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var tail devStreamTail
	for i, c := range []struct {
		text  string
		waits bool
	}{
		{bgInit + "\n" + bgRuns + "\n" + bgWait[:40], false},
		{bgWait[40:] + "\n", true},
		{bgDone + "\n", true}, // another command may still run
		{bgNone + "\n", false},
		{bgRuns + "\n" + bgInit + "\n", false},
		{bgWait + "\n", true},
		{bgSub + "\n", true}, // a subagent's message is no turn
		{bgWork + "\n", false},
	} {
		f.WriteString(c.text)
		if err := tail.read(path); err != nil {
			t.Fatal(err)
		}
		if got := tail.onlyWaits(); got != c.waits {
			t.Errorf("step %d: waits %v, want %v", i, got, c.waits)
		}
	}
}
