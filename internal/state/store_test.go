package state

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/yagihash/cage/internal/agent"
)

var ctx = context.Background()

func open(t *testing.T) (*Store, string, string) {
	t.Helper()
	root := t.TempDir()
	state, claims := filepath.Join(root, "state"), filepath.Join(root, "state", "tasks")
	s, err := Open(state, claims)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, state, claims
}

// The helper of TestTwoProcessesAdd: it adds tasks to the store it is told of
// and prints their names, as another cage task add would.
func TestMain(m *testing.M) {
	agent.PredictableTaskNamesForTests()
	if dir := os.Getenv("CAGE_TASK_TEST_HELPER"); dir != "" {
		s, err := Open(filepath.Join(dir, "state"), filepath.Join(dir, "state", "tasks"))
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		for range 25 {
			tk, err := s.Add(ctx, "from a process", "")
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			fmt.Println(tk.Name)
		}
		s.Close()
		os.Exit(0)
	}
	if dir := os.Getenv("CAGE_TASK_MOVE_HELPER"); dir != "" {
		moveHelper(dir)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// The store gives the number and the name, in the form
// 00001-word-word, and numbers run on from 1.
func TestAddGivesNumbersAndNames(t *testing.T) {
	s, _, _ := open(t)
	a, err := s.Add(ctx, "first", "text")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := s.Add(ctx, "second", "")
	if a.Number != 1 || b.Number != 2 || a.Name != agent.TaskName(1) || !agent.ValidTaskName(b.Name) || a.State != Waiting {
		t.Errorf("a %+v, b %+v", a, b)
	}
	got, err := s.Get(ctx, a.Name)
	if err != nil || got.Number != a.Number || got.Name != a.Name || got.Position != 1 || a.Position != 1 {
		t.Errorf("get: %+v, %v (added %+v)", got, err, a)
	}
	all, _ := s.List(ctx)
	if len(all) != 2 || all[0].Name != a.Name || all[1].Name != b.Name {
		t.Errorf("list %+v", all)
	}
	if _, err := s.Get(ctx, "00099-brave-otter"); !errors.Is(err, ErrNotFound) {
		t.Errorf("a task that is not there: %v", err)
	}
}

// The claims made before the store keep their numbers, and the
// store goes on above the highest one.
func TestOpenImportsTheClaims(t *testing.T) {
	root := t.TempDir()
	state, claims := filepath.Join(root, "state"), filepath.Join(root, "state", "tasks")
	for _, n := range []int{1, 2, 6} {
		if err := os.MkdirAll(filepath.Join(claims, agent.TaskName(n)), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	os.WriteFile(filepath.Join(claims, "stray-file"), nil, 0o600)
	os.MkdirAll(filepath.Join(claims, "not-a-task"), 0o700)
	s, err := Open(state, claims)
	if err != nil {
		t.Fatal(err)
	}
	all, _ := s.List(ctx)
	if len(all) != 3 || all[2].Name != agent.TaskName(6) || all[2].State != Running {
		t.Fatalf("imported %+v", all)
	}
	tk, _ := s.Add(ctx, "next", "")
	if tk.Number != 7 {
		t.Errorf("next number %d, want 7", tk.Number)
	}
	s.Close()
	// Opening again imports nothing again, and a claim made since is not a task.
	os.MkdirAll(filepath.Join(claims, agent.TaskName(40)), 0o700)
	s, err = Open(state, claims)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if all, _ := s.List(ctx); len(all) != 4 {
		t.Errorf("after a second open: %d tasks", len(all))
	}
}

// A number is not given again, also when its row is gone.
func TestANumberIsNeverGivenAgain(t *testing.T) {
	s, _, _ := open(t)
	s.Add(ctx, "a", "")
	b, _ := s.Add(ctx, "b", "")
	// The store has no delete; this is what a later one, or an edit by hand, would do.
	if _, err := s.db.Exec("DELETE FROM tasks WHERE number = ?", b.Number); err != nil {
		t.Fatal(err)
	}
	c, _ := s.Add(ctx, "c", "")
	if c.Number != 3 {
		t.Errorf("number %d after a deleted 2, want 3", c.Number)
	}
}

// The store's checks are in the write.
func TestAddChecksWhatGoesIn(t *testing.T) {
	s, _, _ := open(t)
	for name, tc := range map[string]struct{ title, body string }{
		"empty title":      {"", ""},
		"blank title":      {"  \t", ""},
		"long title":       {strings.Repeat("a", MaxTitle+1), ""},
		"control in title": {"a\x1b[2Jb", ""},
		"newline in title": {"a\nb", ""},
		"bad utf-8 title":  {"a\xffb", ""},
		"long body":        {"t", strings.Repeat("a", MaxBody+1)},
		"nul in body":      {"t", "a\x00b"},
		"bad utf-8 body":   {"t", "a\xffb"},
	} {
		if _, err := s.Add(ctx, tc.title, tc.body); err == nil {
			t.Errorf("%s was taken", name)
		}
	}
	if all, _ := s.List(ctx); len(all) != 0 {
		t.Errorf("a refused task was kept: %+v", all)
	}
	if _, err := s.Add(ctx, strings.Repeat("あ", MaxTitle), "日本語の本文\n"+strings.Repeat("a", 100)); err != nil {
		t.Errorf("a title of %d characters and a Japanese body: %v", MaxTitle, err)
	}
}

// The moves, and who may not.
func TestMoves(t *testing.T) {
	s, _, _ := open(t)
	mk := func() string { tk, _ := s.Add(ctx, "t", ""); return tk.Name }
	state := func(name string) State { tk, _ := s.Get(ctx, name); return tk.State }

	w := mk()
	if err := s.Start(ctx, w); err != nil || state(w) != Running {
		t.Fatalf("start: %v, %s", err, state(w))
	}
	if err := s.Start(ctx, w); err != nil {
		t.Errorf("a running task started again (the agent comes back): %v", err)
	}
	if err := s.Cancel(ctx, w); !errors.Is(err, ErrMove) || state(w) != Running {
		t.Errorf("a started task was cancelled: %v, %s", err, state(w))
	}
	if err := s.End(ctx, w, Merged); err != nil || state(w) != Merged {
		t.Fatalf("end: %v, %s", err, state(w))
	}
	for _, f := range []func() error{
		func() error { return s.Start(ctx, w) },
		func() error { return s.Cancel(ctx, w) },
		func() error { return s.End(ctx, w, Closed) },
	} {
		if err := f(); !errors.Is(err, ErrMove) {
			t.Errorf("a merged task moved: %v", err)
		}
	}

	c := mk()
	if err := s.Cancel(ctx, c); err != nil || state(c) != Cancelled {
		t.Fatalf("cancel: %v, %s", err, state(c))
	}
	if err := s.Start(ctx, c); !errors.Is(err, ErrMove) {
		t.Errorf("a cancelled task started: %v", err)
	}
	// A task that waits has no pull request, so it does not end.
	if err := s.End(ctx, mk(), Closed); !errors.Is(err, ErrMove) {
		t.Errorf("a waiting task ended: %v", err)
	}
	if err := s.End(ctx, w, Cancelled); err == nil {
		t.Error("End took cancelled")
	}
	if err := s.Cancel(ctx, "00099-brave-otter"); !errors.Is(err, ErrNotFound) {
		t.Errorf("cancel of a task that is not there: %v", err)
	}
	// The store keeps the state as text: a word that is not a state is
	// not taken.
	if State("on_hold").Valid() || !PROpen.Valid() || !DesignQuestion.Valid() {
		t.Error("Valid")
	}
	if err := s.move(ctx, mk(), "on_hold"); err == nil {
		t.Error("a state that is not one was taken")
	}
}

// Of a cancel and a start made at once, one wins, and the task
// ends in the state of the one that won.
func TestCancelAndStartRace(t *testing.T) {
	s, state, claims := open(t)
	for range 20 {
		tk, _ := s.Add(ctx, "t", "")
		other, err := Open(state, claims)
		if err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		var errStart, errCancel error
		wg.Add(2)
		go func() { defer wg.Done(); errStart = s.Start(ctx, tk.Name) }()
		go func() { defer wg.Done(); errCancel = other.Cancel(ctx, tk.Name) }()
		wg.Wait()
		other.Close()
		got, _ := s.Get(ctx, tk.Name)
		switch {
		case errStart == nil && errCancel == nil:
			t.Fatalf("both won; state %s", got.State)
		case errStart == nil && got.State != Running, errCancel == nil && got.State != Cancelled:
			t.Fatalf("start %v, cancel %v, state %s", errStart, errCancel, got.State)
		case errStart != nil && errCancel != nil:
			t.Fatalf("neither won: %v, %v", errStart, errCancel)
		}
	}
}

// Many adding at once (each with its own handle, as
// separate processes have) never get the same number.
func TestConcurrentAddsAreDistinct(t *testing.T) {
	_, state, claims := open(t)
	const workers, each = 8, 10
	var wg sync.WaitGroup
	names := make(chan string, workers*each)
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s, err := Open(state, claims)
			if err != nil {
				t.Error(err)
				return
			}
			defer s.Close()
			for range each {
				tk, err := s.Add(ctx, "t", "")
				if err != nil {
					t.Error(err)
					return
				}
				names <- tk.Name
			}
		}()
	}
	wg.Wait()
	close(names)
	seen := map[string]bool{}
	for n := range names {
		if seen[n] {
			t.Errorf("%s was given twice", n)
		}
		seen[n] = true
	}
	if len(seen) != workers*each {
		t.Errorf("%d names, want %d", len(seen), workers*each)
	}
}

// Two processes adding at once, each a process of its own.
func TestTwoProcessesAdd(t *testing.T) {
	root := t.TempDir()
	run := func() (*exec.Cmd, *strings.Builder) {
		cmd := exec.Command(os.Args[0])
		cmd.Env = append(os.Environ(), "CAGE_TASK_TEST_HELPER="+root)
		var out strings.Builder
		cmd.Stdout = &out
		cmd.Stderr = os.Stderr
		return cmd, &out
	}
	var cmds []*exec.Cmd
	var outs []*strings.Builder
	for range 4 {
		c, o := run()
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		cmds, outs = append(cmds, c), append(outs, o)
	}
	for i, c := range cmds {
		if err := c.Wait(); err != nil {
			t.Fatalf("process %d: %v", i, err)
		}
	}
	seen := map[string]bool{}
	for _, o := range outs {
		for _, n := range strings.Fields(o.String()) {
			if seen[n] {
				t.Errorf("%s was given to two processes", n)
			}
			seen[n] = true
		}
	}
	if len(seen) != 100 {
		t.Fatalf("%d names, want 100", len(seen))
	}
	s, err := Open(filepath.Join(root, "state"), filepath.Join(root, "state", "tasks"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	all, _ := s.List(ctx)
	for i, tk := range all {
		if tk.Number != i+1 {
			t.Fatalf("task %d has number %d: numbers must run on without a gap", i, tk.Number)
		}
	}
	if len(all) != 100 {
		t.Errorf("%d tasks, want 100", len(all))
	}
}

// The database is where agents cannot reach, and only its owner can.
func TestDatabaseIsPrivate(t *testing.T) {
	s, state, _ := open(t)
	s.Add(ctx, "t", "")
	for _, f := range []string{"", "-wal", "-shm"} {
		fi, err := os.Stat(filepath.Join(state, DBFile+f))
		if err != nil {
			continue
		}
		if fi.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s%s has mode %v", DBFile, f, fi.Mode().Perm())
		}
	}
	if DBFile == "tasks" {
		t.Error("the database must not take the claims' name")
	}
	if err := os.Chmod(state, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(state, filepath.Join(state, "tasks")); err == nil {
		t.Error("a state directory others can read was taken")
	}
}

// A database of a newer form is not written by this cage.
func TestNewerFormIsRefused(t *testing.T) {
	s, state, claims := open(t)
	if _, err := s.db.Exec("PRAGMA user_version = 99"); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if _, err := Open(state, claims); err == nil || !strings.Contains(err.Error(), "newer cage") {
		t.Errorf("err = %v", err)
	}
}

// A task that waits for a design decision is not worked on until
// the decision is made, and the counts of wakes live in the store.
func TestDesignQuestionAndWakes(t *testing.T) {
	s, state, claims := open(t)
	tk, _ := s.Add(ctx, "t", "")
	if err := s.AskDesign(ctx, tk.Name, "q"); !errors.Is(err, ErrMove) {
		t.Fatalf("a waiting task asked a design question: %v", err)
	}
	if err := s.Start(ctx, tk.Name); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordWake(ctx, tk.Name, "h1", true); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordWake(ctx, tk.Name, "h2", true); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Wakes(ctx, tk.Name); got != (WakeCount{N: 2, Head: "h2"}) {
		t.Errorf("wakes = %v", got)
	}
	// Forgetting the head keeps the count.
	if err := s.ForgetWakeHead(ctx, tk.Name); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Wakes(ctx, tk.Name); got != (WakeCount{N: 2, Head: ""}) {
		t.Errorf("wakes after ForgetWakeHead = %v", got)
	}
	if err := s.RecordWake(ctx, tk.Name, "h2", true); err != nil {
		t.Fatal(err)
	}
	// A wake in which the developer did not run is counted, and keeps the
	// head of the last one in which it ran.
	if err := s.RecordWakeNotStarted(ctx, tk.Name); err != nil {
		t.Fatal(err)
	}
	// The count survives the store being opened again.
	s.Close()
	s2, err := Open(state, claims)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if got, _ := s2.Wakes(ctx, tk.Name); got != (WakeCount{N: 4, Head: "h2"}) {
		t.Errorf("wakes after reopening = %v", got)
	}
	if err := s2.AskDesign(ctx, tk.Name, "q"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s2.Wakes(ctx, tk.Name); got != (WakeCount{}) {
		t.Errorf("a design question kept the wakes: %v", got)
	}
	// The way out is a revision (or a cancel, when it was split); the task
	// does not go straight back to running.
	if err := s2.Start(ctx, tk.Name); !errors.Is(err, ErrMove) {
		t.Errorf("a task that waits for a decision started: %v", err)
	}
	if err := s2.Cancel(ctx, tk.Name); err != nil {
		t.Errorf("a task that waits for a decision was not cancelled: %v", err)
	}
	if err := s2.RecordWake(ctx, "00099-brave-otter", "h", true); !errors.Is(err, ErrNotFound) {
		t.Errorf("a wake of no task: %v", err)
	}
	if err := s2.RecordWakeNotStarted(ctx, "00099-brave-otter"); !errors.Is(err, ErrNotFound) {
		t.Errorf("a wake of no task: %v", err)
	}
	if err := s2.RecordStopped(ctx, "00099-brave-otter"); !errors.Is(err, ErrNotFound) {
		t.Errorf("a stop of no task: %v", err)
	}
}

// A run cage stopped is kept, and the wake
// that goes on with it is not counted.
func TestRecordStopped(t *testing.T) {
	s, _, _ := open(t)
	tk, _ := s.Add(ctx, "t", "")
	// A run started with no wake (the first start) is stopped: the stop is
	// kept with no wake counted.
	if err := s.RecordStopped(ctx, tk.Name); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Wakes(ctx, tk.Name); got != (WakeCount{Stopped: true}) {
		t.Errorf("wakes after a stop of the first run = %v", got)
	}
	if err := s.RecordWake(ctx, tk.Name, "h1", true); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Wakes(ctx, tk.Name); got != (WakeCount{N: 0, Head: "h1"}) {
		t.Errorf("wakes after going on with the stopped run = %v", got)
	}
	if err := s.RecordWake(ctx, tk.Name, "h2", true); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordStopped(ctx, tk.Name); err != nil {
		t.Fatal(err)
	}
	// A wake in which the developer did not run keeps the stop: the stopped
	// run is still to go on with.
	if err := s.RecordWakeNotStarted(ctx, tk.Name); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Wakes(ctx, tk.Name); got != (WakeCount{N: 2, Head: "h2", Stopped: true}) {
		t.Errorf("wakes after a stop = %v", got)
	}
	if err := s.RecordWake(ctx, tk.Name, "h2", true); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Wakes(ctx, tk.Name); got != (WakeCount{N: 2, Head: "h2"}) {
		t.Errorf("wakes after going on with the stopped run = %v", got)
	}
	if err := s.RecordWake(ctx, tk.Name, "h3", true); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Wakes(ctx, tk.Name); got != (WakeCount{N: 3, Head: "h3"}) {
		t.Errorf("wakes after a new wake = %v", got)
	}
	// Someone else's turn forgets the stop with the head.
	if err := s.RecordStopped(ctx, tk.Name); err != nil {
		t.Fatal(err)
	}
	if err := s.ForgetWakeHead(ctx, tk.Name); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Wakes(ctx, tk.Name); got != (WakeCount{N: 3}) {
		t.Errorf("wakes after someone else's turn = %v", got)
	}
}

// The session of a developer is kept on the task, and only a task
// that is there takes one.
func TestSetSession(t *testing.T) {
	s, state, claims := open(t)
	tk, _ := s.Add(ctx, "t", "")
	if tk.Session != "" {
		t.Fatalf("a new task has session %q", tk.Session)
	}
	if err := s.SetSession(ctx, tk.Name, "abc-123"); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", "a\nb", strings.Repeat("x", MaxTitle+1)} {
		if err := s.SetSession(ctx, tk.Name, bad); err == nil {
			t.Errorf("session %q was taken", bad)
		}
	}
	if err := s.SetSession(ctx, "00099-brave-otter", "x"); !errors.Is(err, ErrNotFound) {
		t.Errorf("a session of no task: %v", err)
	}
	s.Close()
	s2, err := Open(state, claims)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if got, _ := s2.Get(ctx, tk.Name); got.Session != "abc-123" {
		t.Errorf("session after reopening = %q", got.Session)
	}
}

// A store of form 3 is taken to form 4: its tasks have no session, and one
// can be set.
func TestUpgradeFromForm3(t *testing.T) {
	state := filepath.Join(t.TempDir(), "state")
	if err := os.MkdirAll(state, 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+filepath.Join(state, DBFile))
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`CREATE TABLE tasks (number INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL UNIQUE, title TEXT NOT NULL, body TEXT NOT NULL,
			state TEXT NOT NULL, created_at TEXT NOT NULL, updated_at TEXT NOT NULL, rank TEXT NOT NULL DEFAULT '')`,
		"CREATE UNIQUE INDEX tasks_rank ON tasks (rank)",
		`CREATE TABLE wakes (task TEXT NOT NULL REFERENCES tasks(name), cause TEXT NOT NULL, n INTEGER NOT NULL, PRIMARY KEY (task, cause))`,
		`CREATE TABLE task_deps (task TEXT NOT NULL REFERENCES tasks(name), dep TEXT NOT NULL REFERENCES tasks(name), PRIMARY KEY (task, dep), CHECK (task <> dep))`,
		fmt.Sprintf("INSERT INTO tasks VALUES (1, '%s', 'old', 'b', 'running', '2026-11-29T00:00:00Z', '2026-11-29T00:00:00Z', 'a')", agent.TaskName(1)),
		"PRAGMA user_version = 3",
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
	s, err := Open(state, filepath.Join(state, "tasks"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	got, err := s.Get(ctx, agent.TaskName(1))
	if err != nil || got.Title != "old" || got.State != Running || got.Session != "" {
		t.Fatalf("after the upgrade: %+v, %v", got, err)
	}
	if err := s.SetSession(ctx, got.Name, "s1"); err != nil {
		t.Fatal(err)
	}
}

// A dry run reads the store and changes nothing: it makes none, and does not
// upgrade an older one.
func TestOpenReadOnly(t *testing.T) {
	root := t.TempDir()
	state := filepath.Join(root, "state")
	if _, err := OpenReadOnly(state); err == nil {
		t.Error("a store that is not there was opened")
	}
	if _, err := os.Stat(filepath.Join(state, DBFile)); err == nil {
		t.Fatal("OpenReadOnly made the store")
	}
	s, err := Open(state, filepath.Join(state, "tasks"))
	if err != nil {
		t.Fatal(err)
	}
	tk, _ := s.Add(ctx, "t", "")
	ro, err := OpenReadOnly(state)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := ro.Get(ctx, tk.Name); err != nil || got.Title != "t" {
		t.Errorf("read: %+v, %v", got, err)
	}
	if _, err := ro.Add(ctx, "x", ""); err == nil {
		t.Error("a read-only store took a task")
	}
	ro.Close()
	// An older form is refused, and stays as it is.
	if _, err := s.db.Exec("PRAGMA user_version = 3"); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if _, err := OpenReadOnly(state); err == nil || !strings.Contains(err.Error(), "form 3") {
		t.Errorf("err = %v", err)
	}
	db, _ := sql.Open("sqlite", "file:"+filepath.Join(state, DBFile))
	defer db.Close()
	var v int
	db.QueryRow("PRAGMA user_version").Scan(&v)
	if v != 3 {
		t.Errorf("the dry run's open changed the form to %d", v)
	}
}

// Form 6 counted the wakes per cause; form 7
// counts them per task. A task keeps the largest of its counts, so that the
// upgrade alone sends no task to the user, and the head is dropped, so that
// the first wake after the upgrade is not taken for a repeat.
func TestUpgradeFromForm6(t *testing.T) {
	state := filepath.Join(t.TempDir(), "state")
	s, err := Open(state, filepath.Join(state, "tasks"))
	if err != nil {
		t.Fatal(err)
	}
	a, _ := s.Add(ctx, "a", "")
	b, _ := s.Add(ctx, "b", "")
	// Make the store the form 6 left: a count per cause, with its head.
	for _, q := range []string{
		// Back to form 15: the ready head was the task's.
		// Back to form 16: no stop of a run was kept.
		"DROP TABLE promise_goals", "DROP TABLE promise_tasks", "DROP TABLE promises", "DROP TABLE goal_decisions", "DROP TABLE goals", "DROP TABLE task_goals", "DROP TABLE gate_passes",
		"ALTER TABLE gate_pulls DROP COLUMN base_moved",
		"ALTER TABLE gate_pulls DROP COLUMN base",
		"ALTER TABLE tasks DROP COLUMN ci_since",
		"DROP TABLE timers",
		"ALTER TABLE task_pulls DROP COLUMN ci_head",
		"ALTER TABLE wakes DROP COLUMN stopped",
		"DROP TABLE task_pulls",
		"ALTER TABLE tasks ADD COLUMN ready_head TEXT NOT NULL DEFAULT ''",
		"DROP TABLE wakes",
		`CREATE TABLE wakes (
			task  TEXT NOT NULL REFERENCES tasks(name),
			cause TEXT NOT NULL,
			n     INTEGER NOT NULL,
			head  TEXT NOT NULL DEFAULT '',
			PRIMARY KEY (task, cause)
		)`,
		"INSERT INTO wakes VALUES ('" + a.Name + "', 'ci', 2, 'h1'), ('" + a.Name + "', 'conflict', 3, 'h1')",
		"ALTER TABLE tasks DROP COLUMN ready_head",
		"ALTER TABLE tasks DROP COLUMN question",
		"ALTER TABLE tasks DROP COLUMN starts",
		"DROP INDEX tasks_rank",
		"ALTER TABLE tasks ADD COLUMN kind TEXT NOT NULL DEFAULT 'dev'",
		"CREATE UNIQUE INDEX tasks_rank ON tasks (rank) WHERE kind = 'dev'",
		"DROP TABLE planner",
		"DROP TABLE meta",
		"DROP TABLE gate_round",
		"DROP TABLE gate_pulls",
		"DROP TABLE gate_plus_ones",
		"DROP TABLE gate_stops",
		"DROP TABLE reviews",
		"PRAGMA user_version = 6",
	} {
		if _, err := s.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	s.Close()
	if _, err := OpenReadOnly(state); err == nil || !strings.Contains(err.Error(), "form 6") {
		t.Errorf("a dry run read a store of form 6: %v", err)
	}
	s, err = Open(state, filepath.Join(state, "tasks"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if got, _ := s.Wakes(ctx, a.Name); got != (WakeCount{N: 3, Head: ""}) {
		t.Errorf("wakes of a after the upgrade = %v", got)
	}
	if got, _ := s.Wakes(ctx, b.Name); got != (WakeCount{}) {
		t.Errorf("wakes of b after the upgrade = %v", got)
	}
	if err := s.RecordWake(ctx, a.Name, "h2", true); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Wakes(ctx, a.Name); got != (WakeCount{N: 4, Head: "h2"}) {
		t.Errorf("wakes = %v", got)
	}
}

// A design question is answered by revising the task: it is rewritten and
// waits again, at its place, with its wakes forgotten; a task that waits is
// only rewritten; any other state is refused.
func TestRevise(t *testing.T) {
	s, _, _ := open(t)
	a, _ := s.Add(ctx, "a", "")
	b, _ := s.Add(ctx, "b", "old body")
	c, _ := s.Add(ctx, "c", "")
	if err := s.Start(ctx, b.Name); err != nil {
		t.Fatal(err)
	}
	s.SetSession(ctx, b.Name, "sess-b")
	s.RecordWake(ctx, b.Name, "h", true)
	title, body := "b revised", "new body"
	if err := s.Revise(ctx, b.Name, &title, &body, Place{Top: true}); !errors.Is(err, ErrMove) {
		t.Fatalf("a running task was revised: %v", err)
	}
	if err := s.AskDesign(ctx, b.Name, "q"); err != nil {
		t.Fatal(err)
	}
	s.RecordWake(ctx, b.Name, "h", true)
	if err := s.Revise(ctx, b.Name, nil, nil, Place{}); err == nil {
		t.Error("a revision of nothing")
	}
	long := strings.Repeat("x", MaxTitle+1)
	if err := s.Revise(ctx, b.Name, &long, nil, Place{}); err == nil {
		t.Error("a long title")
	}
	if got, _ := s.Get(ctx, b.Name); got.State != DesignQuestion {
		t.Fatalf("a refused revision moved the task: %s", got.State)
	}
	// Only the body: the title stays, and the place is the one it had.
	if err := s.Revise(ctx, b.Name, nil, &body, Place{}); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Get(ctx, b.Name)
	if got.State != Waiting || got.Title != "b" || got.Body != body || got.Session != "sess-b" || got.Position != 2 {
		t.Errorf("revised task = %+v", got)
	}
	if w, _ := s.Wakes(ctx, b.Name); w != (WakeCount{}) {
		t.Errorf("wakes = %v", w)
	}
	// A task that waits is rewritten and stays; it is not placed.
	if err := s.Revise(ctx, b.Name, &title, nil, Place{}); err != nil {
		t.Fatal(err)
	}
	if err := s.Revise(ctx, b.Name, &title, nil, Place{Top: true}); err == nil {
		t.Error("a task that waits was placed by revise")
	}
	got, _ = s.Get(ctx, b.Name)
	if got.Title != title || got.Position != 2 {
		t.Errorf("rewritten task = %+v", got)
	}
	// With a place, the task goes there.
	s.Start(ctx, c.Name)
	s.AskDesign(ctx, c.Name, "q")
	if err := s.Revise(ctx, c.Name, nil, &body, Place{Top: true}); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(ctx, c.Name); got.Position != 1 {
		t.Errorf("position = %d", got.Position)
	}
	// Other states are refused.
	s.Cancel(ctx, a.Name)
	if err := s.Revise(ctx, a.Name, &title, nil, Place{}); !errors.Is(err, ErrMove) {
		t.Errorf("a cancelled task was revised: %v", err)
	}
	if err := s.Revise(ctx, "00099-no-task", &title, nil, Place{}); !errors.Is(err, ErrNotFound) {
		t.Errorf("err = %v", err)
	}
}

// The ready head is kept only for a started
// task, and is forgotten when the developer works again, asks a question,
// or the task is revised; the question is kept until the revision.
func TestReadyHeadAndQuestion(t *testing.T) {
	s, _, _ := open(t)
	tk, _ := s.Add(ctx, "t", "")
	if err := s.SetReadyHeads(ctx, tk.Name, []Pull{{Number: 7, Branch: agent.TaskBranch(tk.Name), Head: "h"}}, 0); !errors.Is(err, ErrMove) {
		t.Errorf("a waiting task got a ready head: %v", err)
	}
	if err := s.SetReadyHeads(ctx, "00099-brave-otter", []Pull{{Number: 7, Branch: agent.TaskBranch("00099-brave-otter"), Head: "h"}}, 0); !errors.Is(err, ErrNotFound) {
		t.Errorf("a ready head of no task: %v", err)
	}
	if err := s.Start(ctx, tk.Name); err != nil {
		t.Fatal(err)
	}
	// Only the run that ended may leave its head: one started since is at
	// work.
	if err := s.SetReadyHeads(ctx, tk.Name, []Pull{{Number: 7, Branch: agent.TaskBranch(tk.Name), Head: "h1"}}, 0); !errors.Is(err, ErrStale) {
		t.Errorf("a ready head of an earlier run: %v", err)
	}
	if err := s.SetReadyHeads(ctx, tk.Name, []Pull{{Number: 7, Branch: agent.TaskBranch(tk.Name), Head: "h1"}}, 1); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(ctx, tk.Name); got.ReadyHeads[7] != "h1" {
		t.Errorf("ready head = %q", got.ReadyHeads[7])
	}
	if err := s.AskDesign(ctx, tk.Name, "  A or B?\n"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(ctx, tk.Name); got.ReadyHeads[7] != "" || got.Question != "A or B?" {
		t.Errorf("after the question: %+v", got)
	}
	body := "A"
	if err := s.Revise(ctx, tk.Name, nil, &body, Place{}); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(ctx, tk.Name); got.Question != "" {
		t.Errorf("the revision kept the question %q", got.Question)
	}
	// A task started again has no ready head, whatever was left.
	s.db.Exec("UPDATE tasks SET ready_head = 'stale' WHERE name = ?", tk.Name)
	if err := s.Start(ctx, tk.Name); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(ctx, tk.Name); got.ReadyHeads[7] != "" || got.Starts != 2 {
		t.Errorf("a start kept the ready head %q (starts %d)", got.ReadyHeads[7], got.Starts)
	}
	if err := s.ForgetReadyHead(ctx, tk.Name); err != nil {
		t.Fatal(err)
	}
}

// A dev task in review_stuck is retried by
// its own name: the give-up on its ready head is forgotten, and it is
// pr_open again. A task that is not stuck is refused.
func TestRetryADevTask(t *testing.T) {
	s, _, _ := open(t)
	d, _ := s.Add(ctx, "a", "")
	if err := s.Start(ctx, d.Name); err != nil {
		t.Fatal(err)
	}
	if err := s.SetReadyHeads(ctx, d.Name, []Pull{{Number: 7, Branch: agent.TaskBranch(d.Name), Head: "h1"}}, 1); err != nil {
		t.Fatal(err)
	}
	r, _ := s.Reviews().Add(ctx, "o/r", 7)
	if err := s.Reviews().SetGaveUp(ctx, r.Name, "h1"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Retry(ctx, d.Name); !errors.Is(err, ErrNotGivenUp) {
		t.Errorf("a running task: %v", err)
	}
	if err := s.StuckOnReview(ctx, d.Name); err != nil {
		t.Fatal(err)
	}
	if head, forgot, err := s.Retry(ctx, d.Name); err != nil || len(head) != 1 || head[0] != "h1" || forgot != 1 {
		t.Fatalf("retry = %q, %v", head, err)
	}
	if got, _ := s.Get(ctx, d.Name); got.State != PROpen {
		t.Errorf("state %s", got.State)
	}
	if got, _ := s.Reviews().Get(ctx, r.Name); got.GaveUpHead != "" {
		t.Errorf("the review still gave up on %q", got.GaveUpHead)
	}
}

// A stack of pull requests has a ready head each, kept by number: an end
// as ready replaces them all, a start forgets them all, and a retry forgets
// the give-ups on every one.
func TestReadyHeadsOfAStack(t *testing.T) {
	s, _, _ := open(t)
	d, _ := s.Add(ctx, "a", "")
	if err := s.Start(ctx, d.Name); err != nil {
		t.Fatal(err)
	}
	b1, b2 := agent.TaskBranch(d.Name)+"/1", agent.TaskBranch(d.Name)+"/2"
	if err := s.SetReadyHeads(ctx, d.Name, []Pull{{7, b1, "h7"}, {8, b2, "h8"}}, 1); err != nil {
		t.Fatal(err)
	}
	if err := s.SetReadyHeads(ctx, d.Name, []Pull{{8, b2, "h8b"}, {9, b1, "h9"}}, 1); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(ctx, d.Name); !maps.Equal(got.ReadyHeads, map[int]string{8: "h8b", 9: "h9"}) {
		t.Errorf("ready heads = %v", got.ReadyHeads)
	}
	if err := s.SetReadyHeads(ctx, d.Name, []Pull{{0, b1, "h"}}, 1); err == nil {
		t.Error("a ready head with no pull request was kept")
	}
	for _, n := range []int{8, 9} {
		r, _ := s.Reviews().Add(ctx, "o/r", n)
		if err := s.Reviews().SetGaveUp(ctx, r.Name, map[int]string{8: "h8b", 9: "h9"}[n]); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.StuckOnReview(ctx, d.Name); err != nil {
		t.Fatal(err)
	}
	if heads, forgot, err := s.Retry(ctx, d.Name); err != nil || !slices.Equal(heads, []string{"h8b", "h9"}) || forgot != 2 {
		t.Errorf("retry = %q, %d, %v", heads, forgot, err)
	}
	if err := s.Start(ctx, d.Name); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(ctx, d.Name); len(got.ReadyHeads) != 0 {
		t.Errorf("a start kept %v", got.ReadyHeads)
	}
}

// The heads a developer waits for CI on are kept with when it ended, in
// place of the ready heads; a start, an end as ready, or a question
// forgets them.
func TestCIHeads(t *testing.T) {
	s, _, _ := open(t)
	d, _ := s.Add(ctx, "a", "")
	if err := s.Start(ctx, d.Name); err != nil {
		t.Fatal(err)
	}
	b1, b2 := agent.TaskBranch(d.Name)+"/1", agent.TaskBranch(d.Name)+"/2"
	at := time.Date(2026, 12, 6, 14, 0, 0, 0, time.UTC)
	if err := s.SetReadyHeads(ctx, d.Name, []Pull{{7, b1, "r7"}}, 1); err != nil {
		t.Fatal(err)
	}
	if err := s.SetCIHeads(ctx, d.Name, []Pull{{7, b1, "h7"}, {8, b2, "h8"}}, 1, at); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Get(ctx, d.Name)
	if !maps.Equal(got.CIHeads, map[int]string{7: "h7", 8: "h8"}) || !got.CISince.Equal(at) || len(got.ReadyHeads) != 0 {
		t.Errorf("CI heads = %v since %v, ready heads %v", got.CIHeads, got.CISince, got.ReadyHeads)
	}
	// A developer started since decides instead; none is no wait.
	if err := s.SetCIHeads(ctx, d.Name, []Pull{{7, b1, "x"}}, 0, at); !errors.Is(err, ErrStale) {
		t.Errorf("a stale end: %v", err)
	}
	if err := s.SetCIHeads(ctx, d.Name, nil, 1, at); err == nil {
		t.Error("a wait for CI with no pull request was kept")
	}
	// An end as ready replaces the wait.
	if err := s.SetReadyHeads(ctx, d.Name, []Pull{{7, b1, "h7"}}, 1); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(ctx, d.Name); len(got.CIHeads) != 0 || !got.CISince.IsZero() {
		t.Errorf("an end as ready kept %v since %v", got.CIHeads, got.CISince)
	}
	for _, forget := range []func() error{
		func() error { return s.Start(ctx, d.Name) },
		func() error { return s.AskDesign(ctx, d.Name, "q") },
	} {
		if err := s.SetCIHeads(ctx, d.Name, []Pull{{7, b1, "h7"}}, got.Starts, at); err != nil {
			t.Fatal(err)
		}
		if err := forget(); err != nil {
			t.Fatal(err)
		}
		if got, _ = s.Get(ctx, d.Name); len(got.CIHeads) != 0 || !got.CISince.IsZero() {
			t.Errorf("kept %v since %v", got.CIHeads, got.CISince)
		}
	}
}

// A wake that is not counted keeps the count, and still keeps its head.
func TestRecordWakeNotCounted(t *testing.T) {
	s, _, _ := open(t)
	tk, _ := s.Add(ctx, "t", "")
	if err := s.RecordWake(ctx, tk.Name, "h1", false); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Wakes(ctx, tk.Name); got != (WakeCount{N: 0, Head: "h1"}) {
		t.Errorf("wakes after a first wake not counted = %v", got)
	}
	s.RecordWake(ctx, tk.Name, "h2", true)
	s.RecordWake(ctx, tk.Name, "h3", false)
	if got, _ := s.Wakes(ctx, tk.Name); got != (WakeCount{N: 1, Head: "h3"}) {
		t.Errorf("wakes = %v", got)
	}
	// One that goes on with a stopped run forgets the stop, and is not
	// counted either.
	s.RecordStopped(ctx, tk.Name)
	s.RecordWake(ctx, tk.Name, "h4", false)
	if got, _ := s.Wakes(ctx, tk.Name); got != (WakeCount{N: 1, Head: "h4"}) {
		t.Errorf("wakes after a stop = %v", got)
	}
}

// A ready head of form 15 is kept on the upgrade, for the task's one pull
// request, whatever its number; a later end as ready replaces it, and a
// revise forgets it.
func TestUpgradeKeepsTheReadyHead(t *testing.T) {
	s, st, claims := open(t)
	d, _ := s.Add(ctx, "a", "")
	if err := s.Start(ctx, d.Name); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		// Back to form 16: no stop of a run was kept.
		"DROP TABLE promise_goals", "DROP TABLE promise_tasks", "DROP TABLE promises", "DROP TABLE goal_decisions", "DROP TABLE goals", "DROP TABLE task_goals", "DROP TABLE gate_passes",
		"ALTER TABLE gate_pulls DROP COLUMN base_moved",
		"ALTER TABLE gate_pulls DROP COLUMN base",
		"ALTER TABLE tasks DROP COLUMN ci_since",
		"DROP TABLE timers",
		"ALTER TABLE task_pulls DROP COLUMN ci_head",
		"ALTER TABLE wakes DROP COLUMN stopped",
		"DROP TABLE task_pulls",
		"ALTER TABLE tasks ADD COLUMN ready_head TEXT NOT NULL DEFAULT ''",
		"UPDATE tasks SET ready_head = 'h0'",
		"PRAGMA user_version = 15",
	} {
		if _, err := s.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	s.Close()
	s, err := Open(st, claims)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	got, _ := s.Get(ctx, d.Name)
	if got.ReadyHeadOf(12, agent.TaskBranch(d.Name)) != "h0" || got.ReadyHeadOf(12, agent.TaskBranch(d.Name)+"/1") != "" {
		t.Errorf("ready heads after the upgrade = %v", got.ReadyHeads)
	}
	if err := s.SetReadyHeads(ctx, d.Name, []Pull{{12, agent.TaskBranch(d.Name), "h1"}}, 1); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(ctx, d.Name); !maps.Equal(got.ReadyHeads, map[int]string{12: "h1"}) || got.ReadyHeadOf(13, agent.TaskBranch(d.Name)) != "" {
		t.Errorf("ready heads = %v", got.ReadyHeads)
	}
	if err := s.AskDesign(ctx, d.Name, "q"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec("UPDATE task_pulls SET ready_head = 'h2'"); err != nil {
		t.Fatal(err)
	}
	title := "a2"
	if err := s.Revise(ctx, d.Name, &title, nil, Place{}); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(ctx, d.Name); len(got.ReadyHeads) != 0 {
		t.Errorf("a revise kept %v", got.ReadyHeads)
	}
}

// The pull requests seen open are kept with those ended as ready on, and
// seeing one again keeps its ready head.
func TestSawPulls(t *testing.T) {
	s, _, _ := open(t)
	d, _ := s.Add(ctx, "a", "")
	if err := s.Start(ctx, d.Name); err != nil {
		t.Fatal(err)
	}
	b1, b2 := agent.StackBranch(d.Name, 1), agent.StackBranch(d.Name, 2)
	if err := s.SetReadyHeads(ctx, d.Name, []Pull{{8, b2, "h8"}}, 1); err != nil {
		t.Fatal(err)
	}
	if err := s.SawPulls(ctx, d.Name, []Pull{{7, b1, "ignored"}, {8, b2, ""}}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Pulls(ctx, d.Name); err != nil || !slices.Equal(got, []Pull{{7, b1, ""}, {8, b2, "h8"}}) {
		t.Errorf("pulls = %v, %v", got, err)
	}
	if err := s.SawPulls(ctx, "00099-brave-otter", []Pull{{7, b1, ""}}); !errors.Is(err, ErrNotFound) {
		t.Errorf("a pull of no task: %v", err)
	}
	if err := s.SawPulls(ctx, d.Name, []Pull{{0, b1, ""}}); err == nil {
		t.Error("a pull with no number was kept")
	}
	if err := s.SawPulls(ctx, d.Name, []Pull{{9, "feat/x", ""}}); err == nil {
		t.Error("a pull of another branch was kept")
	}
	if _, err := s.Pulls(ctx, "00099-brave-otter"); !errors.Is(err, ErrNotFound) {
		t.Errorf("the pulls of no task: %v", err)
	}
	// The ready head form 16 kept as number 0 becomes that of the pull
	// request of the branch of before stacks, once seen.
	old, _ := s.Add(ctx, "old", "")
	if _, err := s.db.Exec("INSERT INTO task_pulls (task, number, branch, ready_head) VALUES (?, 0, ?, 'h0')", old.Name, agent.TaskBranch(old.Name)); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Pulls(ctx, old.Name); err != nil || len(got) != 0 {
		t.Errorf("pulls with only number 0 = %v, %v", got, err)
	}
	if err := s.SawPulls(ctx, old.Name, []Pull{{5, agent.TaskBranch(old.Name), ""}}); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(ctx, old.Name); !maps.Equal(got.ReadyHeads, map[int]string{5: "h0"}) {
		t.Errorf("ready heads = %v", got.ReadyHeads)
	}
	if got, _ := s.Pulls(ctx, old.Name); !slices.Equal(got, []Pull{{5, agent.TaskBranch(old.Name), "h0"}}) {
		t.Errorf("pulls = %v", got)
	}
}

// oldStore makes a store at the old name (oldDBFile) holding one task,
// with the task still in the WAL, as a crashed cage leaves it: the files
// are copied while the store is open.
func oldStore(t *testing.T) (st, claims string) {
	t.Helper()
	dir := t.TempDir()
	src, st, claims := filepath.Join(dir, "src"), filepath.Join(dir, "state"), filepath.Join(dir, "claims")
	s, err := Open(src, claims)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.Add(ctx, "kept", ""); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(st, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"", "-wal"} {
		b, err := os.ReadFile(filepath.Join(src, DBFile+f))
		if err != nil {
			t.Fatal(err)
		}
		if f == "-wal" && len(b) == 0 {
			t.Fatal("nothing in the WAL: the test would not test it")
		}
		if err := os.WriteFile(filepath.Join(st, oldDBFile+f), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return st, claims
}

// Until cage up moves it, a store of an older cage is read and written
// where it is, and nothing makes a second one.
func TestTheOldStoreIsUsedWhereItIs(t *testing.T) {
	st, claims := oldStore(t)
	s, err := Open(st, claims)
	if err != nil {
		t.Fatal(err)
	}
	ts, err := s.List(ctx)
	s.Close()
	if err != nil || len(ts) != 1 {
		t.Errorf("tasks %v, %v", ts, err)
	}
	if _, err := os.Stat(filepath.Join(st, DBFile)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a second store was made: %v", err)
	}
	r, err := OpenReadOnly(st)
	if err != nil {
		t.Fatal(err)
	}
	r.Close()
}

// MoveOld moves the store with what its WAL holds, keeps a backup, and
// removes the old store.
func TestMoveOldMovesTheStore(t *testing.T) {
	st, claims := oldStore(t)
	moved, err := MoveOld(st)
	if err != nil || !moved {
		t.Fatalf("moved %v, %v", moved, err)
	}
	if moved, err := MoveOld(st); err != nil || moved {
		t.Errorf("moved again: %v, %v", moved, err)
	}
	for _, f := range []string{oldDBFile, oldDBFile + "-wal", oldDBFile + "-shm"} {
		if _, err := os.Stat(filepath.Join(st, f)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s is still there: %v", f, err)
		}
	}
	for _, f := range []string{backupFile, DBFile} {
		fi, err := os.Stat(filepath.Join(st, f))
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o600 {
			t.Errorf("%s has mode %v", f, fi.Mode().Perm())
		}
	}
	s, err := Open(st, claims)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ts, err := s.List(ctx)
	if err != nil || len(ts) != 1 || ts[0].Title != "kept" {
		t.Errorf("tasks %v, %v", ts, err)
	}
	// The backup is the old store, with the same tasks.
	b, err := sql.Open("sqlite", "file:"+filepath.Join(st, backupFile)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	var n int
	if err := b.QueryRow("SELECT count(*) FROM tasks").Scan(&n); err != nil || n != 1 {
		t.Errorf("the backup holds %d tasks, %v", n, err)
	}
}

// A store another process has open (a cage of any version) is not moved.
func TestMoveOldRefusesAStoreInUse(t *testing.T) {
	defer func(w time.Duration) { moveWait = w }(moveWait)
	moveWait = 100 * time.Millisecond
	st, _ := oldStore(t)
	db, err := sql.Open("sqlite", "file:"+filepath.Join(st, oldDBFile))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("SELECT count(*) FROM tasks"); err != nil {
		t.Fatal(err)
	}
	if moved, err := MoveOld(st); !errors.Is(err, ErrStoreInUse) || moved {
		t.Errorf("moved %v, %v", moved, err)
	}
	for _, f := range []string{DBFile, backupFile} {
		if _, err := os.Stat(filepath.Join(st, f)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s made anyway: %v", f, err)
		}
	}
}

// After the move, only the moved store is used, whatever an older cage
// makes at the old name.
func TestTheMovedStoreWins(t *testing.T) {
	st, claims := oldStore(t)
	if _, err := MoveOld(st); err != nil {
		t.Fatal(err)
	}
	// What an older cage does after the move: make a store at the old name.
	db, err := sql.Open("sqlite", "file:"+filepath.Join(st, oldDBFile))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("CREATE TABLE tasks (id INTEGER)"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if moved, err := MoveOld(st); err != nil || moved {
		t.Errorf("moved %v, %v", moved, err)
	}
	s, err := Open(st, claims)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if ts, err := s.List(ctx); err != nil || len(ts) != 1 {
		t.Errorf("tasks %v, %v", ts, err)
	}
	r, err := OpenReadOnly(st)
	if err != nil {
		t.Fatal(err)
	}
	r.Close()
}

// A stray -wal at the new name is not applied to the moved store.
func TestMoveOldDropsStrayFiles(t *testing.T) {
	st, claims := oldStore(t)
	if err := os.WriteFile(filepath.Join(st, DBFile+"-wal"), []byte("not a wal"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := MoveOld(st); err != nil {
		t.Fatal(err)
	}
	s, err := Open(st, claims)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if ts, err := s.List(ctx); err != nil || len(ts) != 1 {
		t.Errorf("tasks %v, %v", ts, err)
	}
}

// Two cage ups at once move the store once, and lose nothing.
func TestMoveOldTwiceAtOnce(t *testing.T) {
	st, claims := oldStore(t)
	var wg sync.WaitGroup
	moves := make(chan bool, 2)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			moved, err := MoveOld(st)
			if err != nil {
				t.Error(err)
			}
			moves <- moved
		}()
	}
	wg.Wait()
	close(moves)
	n := 0
	for m := range moves {
		if m {
			n++
		}
	}
	if n != 1 {
		t.Errorf("moved %d times", n)
	}
	s, err := Open(st, claims)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if ts, err := s.List(ctx); err != nil || len(ts) != 1 {
		t.Errorf("tasks %v, %v", ts, err)
	}
}

// The store keeps the version of the cage that last upgraded its form,
// and a cage too old for the form names it when it is a release.
func TestTheStoreKeepsTheCageVersion(t *testing.T) {
	defer func(v string) { CageVersion = v }(CageVersion)
	dir := t.TempDir()
	st, claims := filepath.Join(dir, "state"), filepath.Join(dir, "claims")
	open := func(v string) *Store {
		t.Helper()
		CageVersion = v
		s, err := Open(st, claims)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := open("1.2.3")
	if v := upgradedBy(ctx, s.db); v != "1.2.3" {
		t.Errorf("made by %q", v)
	}
	s.Close()
	// Opened at its form: who upgraded it stays.
	s = open("1.2.4")
	if v := upgradedBy(ctx, s.db); v != "1.2.3" {
		t.Errorf("rewritten to %q on an open", v)
	}
	// Upgraded from form 10: the upgrader is kept.
	for _, q := range append([]string{
		// The tasks of forms 9 to 14: with kinds and give-ups.
		// Back to form 15: the ready head was the task's.
		// Back to form 16: no stop of a run was kept.
		"DROP TABLE promise_goals", "DROP TABLE promise_tasks", "DROP TABLE promises", "DROP TABLE goal_decisions", "DROP TABLE goals", "DROP TABLE task_goals", "DROP TABLE gate_passes",
		"ALTER TABLE gate_pulls DROP COLUMN base_moved",
		"ALTER TABLE gate_pulls DROP COLUMN base",
		"ALTER TABLE tasks DROP COLUMN ci_since",
		"DROP TABLE timers",
		"ALTER TABLE task_pulls DROP COLUMN ci_head",
		"ALTER TABLE wakes DROP COLUMN stopped",
		"DROP TABLE task_pulls",
		"ALTER TABLE tasks ADD COLUMN ready_head TEXT NOT NULL DEFAULT ''",
		"DROP INDEX tasks_rank",
		"ALTER TABLE tasks ADD COLUMN kind TEXT NOT NULL DEFAULT 'dev'",
		"ALTER TABLE tasks ADD COLUMN gave_up_head TEXT NOT NULL DEFAULT ''",
		"CREATE UNIQUE INDEX tasks_rank ON tasks (rank) WHERE kind = 'dev'",
	}, "DROP TABLE meta", "DROP TABLE gate_round", "DROP TABLE gate_pulls", "DROP TABLE gate_plus_ones", "DROP TABLE gate_stops", "DROP TABLE reviews", "PRAGMA user_version = 10") {
		if _, err := s.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	s.Close()
	s = open("1.3.0")
	if v := upgradedBy(ctx, s.db); v != "1.3.0" {
		t.Errorf("upgraded by %q", v)
	}
	if _, err := s.db.Exec("PRAGMA user_version = 99"); err != nil {
		t.Fatal(err)
	}
	s.Close()
	CageVersion = "1.0.0"
	for _, open := range []func() error{
		func() error { _, err := Open(st, claims); return err },
		func() error { _, err := OpenReadOnly(st); return err },
	} {
		if err := open(); err == nil || !strings.Contains(err.Error(), "use cage 1.3.0 or newer") {
			t.Errorf("err %v", err)
		}
	}
}

// A version that is not a release is not named as the cage to use.
func TestANonReleaseVersionIsNotNamed(t *testing.T) {
	defer func(v string) { CageVersion = v }(CageVersion)
	CageVersion = "0.0.0-check\x1b[31m"
	dir := t.TempDir()
	st := filepath.Join(dir, "state")
	s, err := Open(st, filepath.Join(dir, "claims"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec("PRAGMA user_version = 99"); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if _, err := OpenReadOnly(st); err == nil || !strings.Contains(err.Error(), "use a newer cage") {
		t.Errorf("err %v", err)
	}
}

// OpenCurrentReadOnly reads the store under its current name only: a store
// still under its old name is left for cage up to move.
func TestOpenCurrentReadOnly(t *testing.T) {
	st, _ := oldStore(t)
	if _, err := OpenCurrentReadOnly(st); err == nil {
		t.Error("the old store was opened")
	}
	if _, err := os.Stat(filepath.Join(st, DBFile)); err == nil {
		t.Error("a store was made")
	}
	moved, err := MoveOld(st)
	if err != nil || !moved {
		t.Fatalf("move: %v %v", moved, err)
	}
	ro, err := OpenCurrentReadOnly(st)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	if ts, err := ro.List(ctx); err != nil || len(ts) != 1 || ts[0].Title != "kept" {
		t.Errorf("list: %+v, %v", ts, err)
	}
}

// ForceCancel cancels a task in any state that has not ended, drops its
// timers and ready heads, and leaves a cancelled task as it is.
func TestForceCancel(t *testing.T) {
	s, _, _ := open(t)
	tk, _ := s.Add(ctx, "t", "")
	if err := s.Start(ctx, tk.Name); err != nil {
		t.Fatal(err)
	}
	if err := s.SetReadyHeads(ctx, tk.Name, []Pull{{Number: 7, Branch: agent.TaskBranch(tk.Name), Head: "h"}}, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetTimer(ctx, Timer{Kind: "wake", Task: tk.Name, Due: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	from, err := s.ForceCancel(ctx, tk.Name)
	if err != nil || from != Running {
		t.Fatalf("force cancel: %s, %v", from, err)
	}
	got, _ := s.Get(ctx, tk.Name)
	if got.State != Cancelled || got.ReadyHeads[7] != "" {
		t.Errorf("after the force cancel: %+v", got)
	}
	if _, ok, err := s.TimerOf(ctx, "wake", tk.Name); ok || err != nil {
		t.Errorf("the timer stayed: %v", err)
	}
	// Run again (cut short the first time): nothing changes.
	if from, err := s.ForceCancel(ctx, tk.Name); err != nil || from != Cancelled {
		t.Errorf("again: %s, %v", from, err)
	}
	// Every state that has not ended may be cancelled so.
	w, _ := s.Add(ctx, "w", "")
	q, _ := s.Add(ctx, "q", "")
	s.Start(ctx, q.Name)
	s.AskDesign(ctx, q.Name, "?")
	for _, name := range []string{w.Name, q.Name} {
		if _, err := s.ForceCancel(ctx, name); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	m, _ := s.Add(ctx, "m", "")
	s.Start(ctx, m.Name)
	s.End(ctx, m.Name, Merged)
	if _, err := s.ForceCancel(ctx, m.Name); !errors.Is(err, ErrMove) {
		t.Errorf("a merged task was cancelled: %v", err)
	}
	if _, err := s.ForceCancel(ctx, "00099-brave-otter"); !errors.Is(err, ErrNotFound) {
		t.Errorf("a task that is not there: %v", err)
	}
}

// SetCISince counts for heads the developer ended as ready on, and leaves a
// developer that ended to wait for CI, or one started since, alone.
func TestSetCISince(t *testing.T) {
	s, _, _ := open(t)
	d, _ := s.Add(ctx, "a", "")
	if err := s.Start(ctx, d.Name); err != nil {
		t.Fatal(err)
	}
	b := agent.TaskBranch(d.Name) + "/1"
	at := time.Date(2026, 12, 6, 14, 0, 0, 0, time.UTC)
	since := func(starts int, at, want time.Time) {
		t.Helper()
		if err := s.SetCISince(ctx, d.Name, starts, at); err != nil {
			t.Fatal(err)
		}
		if got, _ := s.Get(ctx, d.Name); !got.CISince.Equal(want) {
			t.Errorf("since %v, want %v", got.CISince, want)
		}
	}
	if err := s.SetReadyHeads(ctx, d.Name, []Pull{{7, b, "h7"}}, 1); err != nil {
		t.Fatal(err)
	}
	since(0, at, time.Time{})
	since(1, at, at)
	since(1, time.Time{}, time.Time{})
	if err := s.SetCIHeads(ctx, d.Name, []Pull{{7, b, "h7"}}, 1, at); err != nil {
		t.Fatal(err)
	}
	since(1, at.Add(time.Hour), at)
	since(1, time.Time{}, at)
}

// A task added while cage up moves the store is in the moved store: the
// opener waits for the move, and does not write to the store about to go.
func TestAnAddDuringTheMoveIsKept(t *testing.T) {
	st, claims := oldStore(t)
	old, bak := filepath.Join(st, oldDBFile), filepath.Join(st, backupFile)
	// The steps of MoveOld, with the add between the copy and the removal.
	lock, err := openMoveLock(st)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := flock(lock, syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	if err := backUp(old, bak); err != nil {
		t.Fatal(err)
	}
	added := make(chan error, 1)
	go func() {
		s, err := Open(st, claims)
		if err == nil {
			_, err = s.Add(ctx, "during the move", "")
			s.Close()
		}
		added <- err
	}()
	early := false
	select {
	case err := <-added:
		early = true
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(500 * time.Millisecond):
	}
	if err := copyFile(bak, filepath.Join(st, DBFile)); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"", "-wal", "-shm"} {
		if err := os.Remove(old + f); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
	}
	lock.Close()
	if !early {
		if err := <-added; err != nil {
			t.Fatal(err)
		}
	}
	s, err := Open(st, claims)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if ts, err := s.List(ctx); err != nil || len(ts) != 2 {
		t.Errorf("tasks %v, %v; the one added during the move is lost", ts, err)
	}
}

// Whoever has the old store open keeps cage up from moving it, until it
// closes the store.
func TestAnOpenOldStoreHoldsTheMove(t *testing.T) {
	defer func(w time.Duration) { moveWait = w }(moveWait)
	moveWait = 100 * time.Millisecond
	st, claims := oldStore(t)
	a, err := Open(st, claims)
	if err != nil {
		t.Fatal(err)
	}
	b, err := Open(st, claims)
	if err != nil {
		t.Fatalf("a second opener: %v", err)
	}
	a.Close()
	lock, err := openMoveLock(st)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := flock(lock, syscall.LOCK_EX|syscall.LOCK_NB); !errors.Is(err, syscall.EWOULDBLOCK) {
		t.Errorf("the move's lock is free beside an open store: %v", err)
	}
	if moved, err := MoveOld(st); !errors.Is(err, ErrStoreInUse) || moved {
		t.Errorf("moved %v, %v", moved, err)
	}
	b.Close()
	if moved, err := MoveOld(st); err != nil || !moved {
		t.Errorf("after the close: moved %v, %v", moved, err)
	}
}
