package gate

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yagihash/cage/internal/state"
)

type memRecords struct {
	mu   sync.Mutex
	kept map[string]state.StopResult
}

func (m *memRecords) GateStopResults(context.Context) ([]state.StopResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []state.StopResult
	for _, r := range m.kept {
		out = append(out, r)
	}
	return out, nil
}

func (m *memRecords) GateRecordStop(_ context.Context, r state.StopResult) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.kept[r.Name] = r
	return nil
}

func (m *memRecords) GateForgetStops(_ context.Context, keep []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for n := range m.kept {
		found := false
		for _, k := range keep {
			found = found || k == n
		}
		if !found {
			delete(m.kept, n)
		}
	}
	return nil
}

type stopRig struct {
	c       *CommandStops
	head    string
	mu      sync.Mutex
	records *memRecords
}

func newStopRig(t *testing.T, records *memRecords, cmds ...StopCommand) *stopRig {
	t.Helper()
	r := &stopRig{head: "a", records: records}
	r.c = &CommandStops{
		Commands: cmds, Repo: "o/r", Records: records, Log: discard(),
		MainHead: func(context.Context) (string, error) {
			r.mu.Lock()
			defer r.mu.Unlock()
			return r.head, nil
		},
		Checkout: func(context.Context, string, string) (string, func(), error) {
			return t.TempDir(), func() {}, nil
		},
	}
	return r
}

func (r *stopRig) stops(t *testing.T) []Stop {
	t.Helper()
	st, err := r.c.Stops(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// A command with no result yet stops; one that passes does not, one that
// fails does, with the last line it printed.
func TestStopCommands(t *testing.T) {
	r := newStopRig(t, &memRecords{kept: map[string]state.StopResult{}},
		StopCommand{Name: "ok", Command: []string{"sh", "-c", "exit 0"}, OnMain: true},
		StopCommand{Name: "bad", Command: []string{"sh", "-c", `echo one; echo "main's ci-ok failed"; echo; exit 3`}, OnMain: true},
		StopCommand{Name: "quiet", Command: []string{"sh", "-c", "exit 4"}, OnMain: true},
		StopCommand{Name: "env", Command: []string{"sh", "-c", `test "$CAGE_MAIN_SHA" = a && test "$CAGE_REPOSITORY" = o/r`}, OnMain: true},
		StopCommand{Name: "slow", Command: []string{"sleep", "5"}, OnMain: true, Timeout: time.Second},
	)
	if st := r.stops(t); len(st) != 5 || !strings.Contains(st[0].Reason, "no result yet") {
		t.Fatalf("before the first results: %v", st)
	}
	r.c.Wait()
	got := map[string]string{}
	for _, s := range r.stops(t) {
		got[s.Source] = s.Reason
	}
	want := map[string]string{
		"stop command bad":   "main's ci-ok failed",
		"stop command quiet": "exit status 4",
		"stop command slow":  "took longer than 1s",
	}
	if len(got) != len(want) {
		t.Errorf("stops %v", got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s: %q, want %q", k, got[k], v)
		}
	}
	r.c.Wait()
}

// An on-main command runs again when main moves, not before; its result
// is kept, and reused after a restart unless its definition changed.
func TestStopCommandsRunWhenMainMoves(t *testing.T) {
	records := &memRecords{kept: map[string]state.StopResult{}}
	cmd := StopCommand{Name: "flip", Command: []string{"sh", "-c", `test "$CAGE_MAIN_SHA" != b`}, OnMain: true}
	r := newStopRig(t, records, cmd)
	r.stops(t)
	r.c.Wait()
	if st := r.stops(t); len(st) != 0 {
		t.Fatalf("on a: %v", st)
	}
	r.c.Wait()
	r.mu.Lock()
	r.head = "b"
	r.mu.Unlock()
	r.stops(t)
	r.c.Wait()
	if st := r.stops(t); len(st) != 1 {
		t.Fatalf("on b: %v", st)
	}
	r.c.Wait()
	// A restart on the same main keeps the failure without running.
	again := newStopRig(t, records, cmd)
	again.head = "b"
	if st := again.stops(t); len(st) != 1 || strings.Contains(st[0].Reason, "no result yet") {
		t.Errorf("after a restart: %v", st)
	}
	again.c.Wait()
	// A changed definition runs again.
	cmd.Command = []string{"true"}
	changed := newStopRig(t, records, cmd)
	changed.head = "b"
	if st := changed.stops(t); len(st) != 1 || !strings.Contains(st[0].Reason, "no result yet") {
		t.Errorf("a changed definition reused the result: %v", st)
	}
	changed.c.Wait()
	if st := changed.stops(t); len(st) != 0 {
		t.Errorf("after its run: %v", st)
	}
	changed.c.Wait()
}

// A run of a command is not started while one runs.
func TestStopCommandsRunOneAtATime(t *testing.T) {
	r := newStopRig(t, &memRecords{kept: map[string]state.StopResult{}},
		StopCommand{Name: "every", Command: []string{"sh", "-c", "sleep 0.3"}, Every: time.Minute})
	for range 5 {
		r.stops(t)
	}
	r.c.mu.Lock()
	running := r.c.running["every"]
	r.c.mu.Unlock()
	if !running {
		t.Error("not running")
	}
	r.c.Wait()
}

// A command that exits 0 but leaves a child holding its output passes, and
// the child is ended; a command killed by a signal says so; Close ends a
// run and keeps no result.
func TestStopCommandsEnd(t *testing.T) {
	r := newStopRig(t, &memRecords{kept: map[string]state.StopResult{}},
		StopCommand{Name: "leaves", Command: []string{"sh", "-c", "sleep 30 & exit 0"}, OnMain: true},
		StopCommand{Name: "signal", Command: []string{"sh", "-c", "kill -KILL $$"}, OnMain: true},
	)
	start := time.Now()
	r.stops(t)
	r.c.Wait()
	got := map[string]string{}
	for _, s := range r.stops(t) {
		got[s.Source] = s.Reason
	}
	if _, ok := got["stop command leaves"]; ok || got["stop command signal"] != "killed by signal: killed" {
		t.Errorf("stops %v", got)
	}
	if time.Since(start) > 20*time.Second {
		t.Errorf("took %s", time.Since(start))
	}
	r.c.Wait()

	records := &memRecords{kept: map[string]state.StopResult{}}
	slow := newStopRig(t, records, StopCommand{Name: "slow", Command: []string{"sleep", "30"}, OnMain: true})
	slow.stops(t)
	time.Sleep(100 * time.Millisecond)
	start = time.Now()
	slow.c.Close()
	if time.Since(start) > 5*time.Second || len(records.kept) != 0 {
		t.Errorf("close took %s, kept %v", time.Since(start), records.kept)
	}
	if _, err := slow.c.Stops(context.Background()); err != nil {
		t.Fatal(err)
	}
	slow.c.mu.Lock()
	running := slow.c.running["slow"]
	slow.c.mu.Unlock()
	if running {
		t.Error("a run started after Close")
	}
}

func TestValidateStops(t *testing.T) {
	ok := StopCommand{Name: "a", Command: []string{"true"}, OnMain: true}
	for _, bad := range [][]StopCommand{
		{{Name: "a", Command: []string{"true"}}},
		{{Name: "a", Command: []string{"true"}, OnMain: true, Every: time.Minute}},
		{{Name: "a", OnMain: true}},
		{{Command: []string{"true"}, OnMain: true}},
		{ok, ok},
		{{Name: "main/ci", Command: []string{"true"}, OnMain: true}},
		{{Name: "a\nb", Command: []string{"true"}, OnMain: true}},
		{{Name: "a", Command: []string{"true"}, Every: 10}},
		{{Name: "a", Command: []string{"true"}, OnMain: true, Timeout: 30}},
	} {
		if ValidateStops(bad) == nil {
			t.Errorf("%+v passed", bad)
		}
	}
	if err := ValidateStops([]StopCommand{ok, {Name: "b", Command: []string{"x"}, Every: time.Minute}}); err != nil {
		t.Error(err)
	}
	if clipReason("a\u202eb\u200bc") != "a b c" {
		t.Errorf("%q", clipReason("a\u202eb\u200bc"))
	}
}

// A checkout that failed is not the command's result on main's commit: an
// on-main command stops every pull request, and runs again the next round
// without main having to move.
func TestAnOnMainStopCommandRunsAgainAfterAFailedCheckout(t *testing.T) {
	records := &memRecords{kept: map[string]state.StopResult{}}
	r := newStopRig(t, records, StopCommand{Name: "tests", Command: []string{"true"}, OnMain: true})
	var mu sync.Mutex
	broken := true
	r.c.Checkout = func(context.Context, string, string) (string, func(), error) {
		mu.Lock()
		defer mu.Unlock()
		if broken {
			return "", nil, fmt.Errorf("fatal: unable to access /Users/someone/base.git")
		}
		return t.TempDir(), func() {}, nil
	}
	r.stops(t)
	r.c.Wait()
	st := r.stops(t) // starts the run again: the checkout still fails
	if len(st) != 1 || st[0].Reason != "cannot check main out" {
		t.Fatalf("after a failed checkout: %v", st)
	}
	r.c.Wait()
	mu.Lock()
	broken = false
	mu.Unlock()
	r.stops(t)
	r.c.Wait()
	if st := r.stops(t); len(st) != 0 {
		t.Errorf("after the checkout works again, on the same main: %v", st)
	}
	r.c.Wait()
}

// A stop command gets what programs need to run, and nothing else of the
// user's environment.
func TestStopCommandsDoNotGetTheUsersEnvironment(t *testing.T) {
	t.Setenv("GH_TOKEN", "from-the-users-shell")
	t.Setenv("SSH_AUTH_SOCK", "/tmp/agent.sock")
	t.Setenv("HOME", "/home/alice")
	t.Setenv("LC_ALL", "C")
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	r := newStopRig(t, &memRecords{kept: map[string]state.StopResult{}},
		StopCommand{Name: "s", Command: []string{"sh", "-c", `echo "$GH_TOKEN|$SSH_AUTH_SOCK|$HOME|$LC_ALL|$TMPDIR|$CAGE_MAIN_SHA|$CAGE_REPOSITORY|${PATH:+path}"; exit 1`}, OnMain: true})
	r.stops(t)
	r.c.Wait()
	st := r.stops(t)
	r.c.Wait()
	if want := "||/home/alice|C|" + tmp + "|a|o/r|path"; len(st) != 1 || st[0].Reason != want {
		t.Errorf("a stop command sees %v, want %q", st, want)
	}
}
