package state

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

// goalsOf are the goals of the promise, as "name state".
func goalsOf(p Promise) []string {
	out := []string{}
	for _, g := range p.Goals {
		out = append(out, g.Name+" "+string(g.State))
	}
	return out
}

// tasksOf are the tasks of the promise, as "name title state".
func tasksOf(p Promise) []string {
	out := []string{}
	for _, t := range p.Tasks {
		out = append(out, t.Name+" "+t.Title+" "+string(t.State))
	}
	return out
}

func TestAddPromise(t *testing.T) {
	s, _, _ := open(t)
	for _, g := range []string{"G1", "G2"} {
		if err := s.AddGoal(ctx, g); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.EndGoal(ctx, "G2"); err != nil {
		t.Fatal(err)
	}
	tomorrow := time.Now().AddDate(0, 0, 1).Format(time.DateOnly)
	for _, c := range []struct {
		kind       PromiseKind
		text, on   string
		goals      []string
		is         error
		wantInText string
	}{
		{"rule", "x", "", nil, nil, "no kind of promise"},
		{PromiseLater, " \n", "", nil, nil, "is empty"},
		{PromiseLater, strings.Repeat("x", MaxBody+1), "", nil, nil, "the most is"},
		{PromiseLater, "\n" + strings.Repeat("x", MaxBody), "", nil, nil, "the most is"}, // cut by the reader of a longer file
		{PromiseLater, "x", "12-28", nil, nil, "not a day"},
		{PromiseLater, "x", tomorrow, nil, nil, "after today"},
		{PromiseLater, "x", "", []string{"a b"}, nil, "cannot be a goal's name"},
		{PromiseLater, "x", "", []string{"G1", GoalNone}, nil, "cannot be a goal's name"},
		{PromiseLater, "x", "", []string{"G1", "G2"}, ErrGoalEnded, ""},
	} {
		_, err := s.AddPromise(ctx, c.kind, c.text, c.on, c.goals)
		if err == nil || c.is != nil && !errors.Is(err, c.is) || !strings.Contains(err.Error(), c.wantInText) {
			t.Errorf("%.20q %s %v: %v", c.text, c.on, c.goals, err)
		}
	}
	if ps, err := s.Promises(ctx, true); err != nil || len(ps) != 0 {
		t.Fatalf("a refused one was kept: %+v, %v", ps, err)
	}
	p, err := s.AddPromise(ctx, PromiseLater, "line one\nline two\n", "2026-12-20", []string{"G9", "G1", "G1"})
	if err != nil {
		t.Fatal(err)
	}
	if p.Text != "line one\nline two" || p.DecidedOn != "2026-12-20" || !slices.Equal(goalsOf(p), []string{"G1 open", "G9 not_made"}) || p.Goals[1].At.IsZero() || p.Closed != nil {
		t.Errorf("%+v", p)
	}
	q, err := s.AddPromise(ctx, PromisePolicy, "x", "", nil)
	if err != nil || q.Number <= p.Number || q.DecidedOn != time.Now().Format(time.DateOnly) || len(q.Goals) != 0 {
		t.Errorf("%+v, %v", q, err)
	}
}

func TestMovePromise(t *testing.T) {
	s, _, _ := open(t)
	for _, g := range []string{"G1", "G2", "old"} {
		if err := s.AddGoal(ctx, g); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.EndGoal(ctx, "old"); err != nil {
		t.Fatal(err)
	}
	p, err := s.AddPromise(ctx, PromiseLater, "x", "", []string{"G1", "G31"})
	if err != nil {
		t.Fatal(err)
	}
	const given = "2026-12-01T00:00:00Z"
	if _, err := s.db.Exec("UPDATE promise_goals SET at = ?", given); err != nil {
		t.Fatal(err)
	}
	// A refused move changes nothing.
	if _, err := s.MovePromise(ctx, p.Number, []string{"G2", "old"}); !errors.Is(err, ErrGoalEnded) {
		t.Errorf("to an ended goal: %v", err)
	}
	if got, _ := s.Promise(ctx, p.Number); !slices.Equal(goalsOf(got), []string{"G1 open", "G31 not_made"}) {
		t.Errorf("a refused move changed it: %v", goalsOf(got))
	}
	// A goal it had keeps its day; a new one has its own.
	got, err := s.MovePromise(ctx, p.Number, []string{"G31", "G2"})
	if err != nil || !slices.Equal(goalsOf(got), []string{"G2 open", "G31 not_made"}) {
		t.Fatalf("%v, %v", goalsOf(got), err)
	}
	if stamp(got.Goals[1].At) != given || stamp(got.Goals[0].At) == given {
		t.Errorf("given at %v and %v", got.Goals[0].At, got.Goals[1].At)
	}
	if got, err := s.MovePromise(ctx, p.Number, nil); err != nil || len(got.Goals) != 0 {
		t.Errorf("to no goal: %v, %v", goalsOf(got), err)
	}
	if _, err := s.MovePromise(ctx, 99, nil); !errors.Is(err, ErrNoPromise) {
		t.Errorf("no promise: %v", err)
	}
}

// A promise and its links outlive the tasks: a cancelled task takes neither
// away.
func TestPromiseTasks(t *testing.T) {
	s, _, _ := open(t)
	a, _ := s.Add(ctx, "a", "")
	b, _ := s.Add(ctx, "b", "")
	p, _ := s.AddPromise(ctx, PromiseLater, "x", "", nil)
	q, _ := s.AddPromise(ctx, PromiseLater, "y", "", nil)
	if _, err := s.LinkPromise(ctx, p.Number, a.Name, "nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("no such task: %v", err)
	}
	if got, _ := s.Promise(ctx, p.Number); len(got.Tasks) != 0 {
		t.Errorf("a refused link was kept: %+v", got.Tasks)
	}
	for range 2 { // again is no error
		if got, err := s.LinkPromise(ctx, p.Number, b.Name, a.Name); err != nil || len(got.Tasks) != 2 {
			t.Fatalf("%+v, %v", got.Tasks, err)
		}
	}
	if _, err := s.LinkPromise(ctx, q.Number, a.Name); err != nil { // one task, two promises
		t.Fatal(err)
	}
	if err := s.Cancel(ctx, a.Name); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ForceCancel(ctx, b.Name); err != nil {
		t.Fatal(err)
	}
	got, err := s.Promise(ctx, p.Number)
	if err != nil || got.Closed != nil || !slices.Equal(tasksOf(got), []string{a.Name + " a cancelled", b.Name + " b cancelled"}) {
		t.Errorf("after the cancel: %+v, %v", got, err)
	}
	if got, err := s.UnlinkPromise(ctx, p.Number, a.Name); err != nil || len(got.Tasks) != 1 {
		t.Errorf("unlink: %+v, %v", got.Tasks, err)
	}
	if _, err := s.UnlinkPromise(ctx, p.Number, b.Name, a.Name); err == nil {
		t.Error("a task not linked was unlinked")
	}
	if got, _ := s.Promise(ctx, p.Number); len(got.Tasks) != 1 {
		t.Errorf("a refused unlink changed it: %+v", got.Tasks)
	}
}

// A closed promise stays as a record, which nothing changes.
func TestClosePromise(t *testing.T) {
	s, _, _ := open(t)
	a, _ := s.Add(ctx, "a", "")
	p, _ := s.AddPromise(ctx, PromisePolicy, "x", "", []string{"G1"})
	for _, c := range [][2]string{{"", "yes"}, {"done", " "}} {
		if _, err := s.ClosePromise(ctx, p.Number, c[0], c[1]); err == nil {
			t.Errorf("%q was taken", c)
		}
	}
	got, err := s.ClosePromise(ctx, p.Number, "done", "that is enough")
	if err != nil || got.Closed == nil || got.Closed.Reason != "done" || got.Closed.User != "that is enough" || got.Closed.At.IsZero() || len(got.Goals) != 1 {
		t.Fatalf("%+v, %v", got, err)
	}
	_, move := s.MovePromise(ctx, p.Number, nil)
	_, link := s.LinkPromise(ctx, p.Number, a.Name)
	_, unlink := s.UnlinkPromise(ctx, p.Number, a.Name)
	_, again := s.ClosePromise(ctx, p.Number, "x", "y")
	for _, err := range []error{move, link, unlink, again} {
		if !errors.Is(err, ErrPromiseClosed) {
			t.Errorf("a closed one was changed: %v", err)
		}
	}
	if ps, _ := s.Promises(ctx, false); len(ps) != 0 {
		t.Errorf("open: %+v", ps)
	}
	if ps, _ := s.Promises(ctx, true); len(ps) != 1 || ps[0].Closed == nil {
		t.Errorf("all: %+v", ps)
	}
}

// A goal is not ended while an open promise goes to it, also when the
// promise goes to another open goal.
func TestEndGoalWithPromises(t *testing.T) {
	s, _, _ := open(t)
	for _, g := range []string{"G1", "G2"} {
		if err := s.AddGoal(ctx, g); err != nil {
			t.Fatal(err)
		}
	}
	a, _ := s.AddPromise(ctx, PromiseLater, "a", "", []string{"G1", "G2"})
	b, _ := s.AddPromise(ctx, PromisePolicy, "b", "", []string{"G1"})
	c, _ := s.AddPromise(ctx, PromisePolicy, "c", "", []string{"G2", "G9"})
	held := func(goal string, want ...int64) {
		t.Helper()
		var e *GoalHeldError
		if err := s.EndGoal(ctx, goal); !errors.As(err, &e) {
			t.Fatalf("%s: %v", goal, err)
		}
		var got []int64
		for _, p := range e.Promises {
			got = append(got, p.Number)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s is held by %v, want %v", goal, got, want)
		}
		if gs, _ := s.Goals(ctx); !slices.Contains(OpenGoals(gs), goal) {
			t.Errorf("%s ended all the same", goal)
		}
	}
	held("G1", a.Number, b.Number)
	if _, err := s.MovePromise(ctx, a.Number, []string{"G2"}); err != nil {
		t.Fatal(err)
	}
	held("G1", b.Number)
	if _, err := s.ClosePromise(ctx, b.Number, "r", "u"); err != nil {
		t.Fatal(err)
	}
	if err := s.EndGoal(ctx, "G1"); err != nil {
		t.Errorf("after a move and a close: %v", err)
	}
	held("G2", a.Number, c.Number)
	// One that is not made is no goal to end, promises or not.
	if err := s.EndGoal(ctx, "G9"); !errors.Is(err, ErrNoGoal) {
		t.Errorf("G9: %v", err)
	}
	if got, _ := s.Promise(ctx, b.Number); !slices.Equal(goalsOf(got), []string{"G1 ended"}) {
		t.Errorf("the closed one: %v", goalsOf(got))
	}
}

// A store of form 23 has no promises: the upgrade makes the tables, and
// keeps the goals and the tasks.
func TestUpgradeFromForm23MakesThePromises(t *testing.T) {
	s, st, claims := open(t)
	d, _ := s.Add(ctx, "a", "")
	if err := s.AddGoal(ctx, "G1"); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"DROP TABLE promise_goals", "DROP TABLE promise_tasks", "DROP TABLE promises", "PRAGMA user_version = 23"} {
		if _, err := s.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	s.Close()
	if _, err := OpenReadOnly(st); err == nil || !strings.Contains(err.Error(), "form 23") {
		t.Errorf("read before the upgrade: %v", err)
	}
	s, err := Open(st, claims)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	p, err := s.AddPromise(ctx, PromiseLater, "x", "", []string{"G1"})
	if err != nil || !slices.Equal(goalsOf(p), []string{"G1 open"}) {
		t.Fatalf("%+v, %v", p, err)
	}
	if _, err := s.LinkPromise(ctx, p.Number, d.Name); err != nil {
		t.Error(err)
	}
	// A reader reads them from the same store.
	r, err := OpenReadOnly(st)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if ps, err := r.Promises(ctx, false); err != nil || len(ps) != 1 || len(ps[0].Tasks) != 1 {
		t.Errorf("read only: %+v, %v", ps, err)
	}
}

// A store of form 24 keeps its promises, of which nothing was told and which
// nobody changed since they were made.
func TestUpgradeFromForm24KeepsThePromises(t *testing.T) {
	s, st, claims := open(t)
	p, err := s.AddPromise(ctx, PromiseLater, "x", "", []string{"G1"})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []string{"changed_at", "told_no_goal", "told_tasks", "told_at"} {
		if _, err := s.db.Exec("ALTER TABLE promises DROP COLUMN " + c); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.Exec("PRAGMA user_version = 24"); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s, err = Open(st, claims)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	got, err := s.Promise(ctx, p.Number)
	if err != nil || got.Text != "x" || len(got.Goals) != 1 || !got.ChangedAt.Equal(p.CreatedAt) || got.Told.NoGoal || len(got.Told.Tasks) != 0 || !got.Told.At.IsZero() {
		t.Fatalf("%+v, %v", got, err)
	}
	// What is told is kept, and read back as it was.
	told := PromiseTold{NoGoal: true, Tasks: []string{"00001-a", "00002-b"}, At: time.Unix(1800000000, 0)}
	if err := s.PromiseTold(ctx, p.Number, told); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Promise(ctx, p.Number); err != nil || !got.Told.NoGoal || !slices.Equal(got.Told.Tasks, told.Tasks) || !got.Told.At.Equal(told.At) {
		t.Errorf("%+v, %v", got.Told, err)
	}
}
