package state

import (
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

// A store of form 18 has no timers; the upgrade makes the table, keeps what
// was there, and the timers work.
func TestUpgradeFromForm18MakesTheTimers(t *testing.T) {
	s, st, claims := open(t)
	d, _ := s.Add(ctx, "a", "")
	for _, q := range []string{
		"DROP TABLE promise_goals", "DROP TABLE promise_tasks", "DROP TABLE promises", "DROP TABLE goal_decisions", "DROP TABLE goals", "DROP TABLE task_goals", "DROP TABLE gate_passes", "ALTER TABLE gate_pulls DROP COLUMN base_moved", "ALTER TABLE gate_pulls DROP COLUMN base",
		"DROP TABLE timers", "PRAGMA user_version = 18",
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
	var v int
	s.db.QueryRow("PRAGMA user_version").Scan(&v)
	if v != schemaVersion {
		t.Errorf("form %d, want %d", v, schemaVersion)
	}
	if _, err := s.Get(ctx, d.Name); err != nil {
		t.Errorf("the task is gone: %v", err)
	}
	if got, err := s.DueTimers(ctx, t0); err != nil || len(got) != 0 {
		t.Errorf("timers after the upgrade: %v, %v", got, err)
	}
	if _, err := s.SetTimer(ctx, Timer{Kind: "k", Task: d.Name, Due: t0}); err != nil {
		t.Errorf("a timer after the upgrade: %v", err)
	}
}

func TestSetTimerMovesTheTimerOfAKindAndTask(t *testing.T) {
	s, _, _ := open(t)
	a, err := s.SetTimer(ctx, Timer{Kind: "k", Task: "x", Due: t0})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SpendTimer(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	b, err := s.SetTimer(ctx, Timer{Kind: "k", Task: "x", Due: t0.Add(time.Hour), Every: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	if b.ID != a.ID || b.N != 1 || !b.Due.Equal(t0.Add(time.Hour)) || b.Every != time.Minute {
		t.Errorf("timer %+v", b)
	}
	if _, err := s.SetTimer(ctx, Timer{Kind: "k", Task: "y", Due: t0}); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.TaskTimers(ctx, "x"); len(got) != 1 {
		t.Errorf("x has %v", got)
	}
	if _, err := s.SetTimer(ctx, Timer{Task: "x"}); err == nil {
		t.Error("a timer with no kind was made")
	}
}

func TestDueTimersAndNextDue(t *testing.T) {
	s, _, _ := open(t)
	if _, ok, _ := s.NextDue(ctx, time.Time{}); ok {
		t.Error("a next time of no timers")
	}
	s.SetTimer(ctx, Timer{Kind: "late", Due: t0.Add(2 * time.Hour)})
	s.SetTimer(ctx, Timer{Kind: "soon", Due: t0.Add(time.Hour)})
	idle, _ := s.SetTimer(ctx, Timer{Kind: "idle", Task: "x", Due: t0})
	s.DisarmTimer(ctx, idle.ID) // no time: never due
	if got, _ := s.DueTimers(ctx, t0.Add(time.Hour-time.Second)); len(got) != 0 {
		t.Errorf("due too soon: %v", got)
	}
	got, _ := s.DueTimers(ctx, t0.Add(3*time.Hour))
	if len(got) != 2 || got[0].Kind != "soon" || got[1].Kind != "late" {
		t.Errorf("due: %+v", got)
	}
	if d, ok, err := s.NextDue(ctx, time.Time{}); err != nil || !ok || !d.Equal(t0.Add(time.Hour)) {
		t.Errorf("next due %v %v %v", d, ok, err)
	}
	// After a time: the timers due by then are passed over.
	if d, ok, err := s.NextDue(ctx, t0.Add(time.Hour)); err != nil || !ok || !d.Equal(t0.Add(2*time.Hour)) {
		t.Errorf("next due after the soon one %v %v %v", d, ok, err)
	}
	if _, ok, _ := s.NextDue(ctx, t0.Add(2*time.Hour)); ok {
		t.Error("a next time after the last timer")
	}
}

// A timer that repeats goes to its next time after now, once however many
// times passed; one that does not is done. Spending keeps the count.
func TestFinishTimer(t *testing.T) {
	s, _, _ := open(t)
	once, _ := s.SetTimer(ctx, Timer{Kind: "once", Due: t0})
	rep, _ := s.SetTimer(ctx, Timer{Kind: "rep", Due: t0, Every: 10 * time.Minute})
	now := t0.Add(35 * time.Minute)
	for _, id := range []int64{once.ID, rep.ID} {
		if err := s.FinishTimer(ctx, id, now); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok, _ := s.TimerOf(ctx, "once", ""); ok {
		t.Error("a timer that does not repeat stayed")
	}
	got, _, _ := s.TimerOf(ctx, "rep", "")
	if !got.Due.Equal(t0.Add(40*time.Minute)) || got.N != 1 {
		t.Errorf("repeating timer %+v", got)
	}
	// Finished at exactly its time: the next is a whole interval on.
	if err := s.FinishTimer(ctx, rep.ID, t0.Add(40*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.TimerOf(ctx, "rep", ""); !got.Due.Equal(t0.Add(50 * time.Minute)) {
		t.Errorf("repeating timer %+v", got)
	}
	if err := s.FinishTimer(ctx, once.ID, now); err != nil {
		t.Errorf("a timer dropped meanwhile: %v", err)
	}
}

func TestDropTimersAndTheUsersRetry(t *testing.T) {
	s, _, _ := open(t)
	s.SetTimer(ctx, Timer{Kind: "a", Task: "x", Due: t0})
	s.SetTimer(ctx, Timer{Kind: "b", Task: "x", Due: t0})
	s.SetTimer(ctx, Timer{Kind: "a", Task: "y", Due: t0})
	s.DropTimers(ctx, "x", "a")
	if got, _ := s.TaskTimers(ctx, "x"); len(got) != 1 || got[0].Kind != "b" {
		t.Errorf("x has %v", got)
	}
	s.DropTimers(ctx, "x")
	if got, _ := s.TaskTimers(ctx, "x"); len(got) != 0 {
		t.Errorf("x has %v", got)
	}
	if got, _ := s.TaskTimers(ctx, "y"); len(got) != 1 {
		t.Errorf("y has %v", got)
	}
}
