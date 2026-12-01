package state

import "testing"

// ADR-20261201T141137Z-d5d381f0: the store keeps the planner's last answer
// and its failures in a row; an answer ends them, and failures on other
// goals count anew.
func TestPlannerState(t *testing.T) {
	s, _, _ := open(t)
	if p, err := s.PlannerState(ctx); err != nil || p.Answer != "" || p.Failures != 0 {
		t.Fatalf("before any run: %+v, %v", p, err)
	}
	for i := 1; i <= MaxPlanFailures; i++ {
		if n, err := s.RecordPlanFailure(ctx, "g1", "0/0", "no answer"); err != nil || n != i {
			t.Fatalf("failure %d: %d, %v", i, n, err)
		}
	}
	p, _ := s.PlannerState(ctx)
	if !p.Stopped("g1") || p.Stopped("g2") {
		t.Errorf("stopped on g1 %v, on g2 %v", p.Stopped("g1"), p.Stopped("g2"))
	}
	if err := s.RecordPlanAnswer(ctx, "reached", "g1", "0/0", ""); err != nil {
		t.Fatal(err)
	}
	if n, _ := s.RecordPlanFailure(ctx, "g2", "0/1", "no answer"); n != 1 {
		t.Errorf("a failure on new goals counted %d", n)
	}
	// The answer was on other goals: it is not kept with these.
	if p, _ := s.PlannerState(ctx); p.Answer != "" || p.Goals != "g2" || p.Seen != "0/1" {
		t.Errorf("after a failure: %+v", p)
	}
	if err := s.RecordPlanAnswer(ctx, "wait", "g2", "0/1", "PR #3 first"); err != nil {
		t.Fatal(err)
	}
	if p, _ := s.PlannerState(ctx); p.Answer != "wait" || p.Failures != 0 || p.Seen != "0/1" || p.Report != "PR #3 first" || p.At.IsZero() {
		t.Errorf("after an answer: %+v", p)
	}
}

// What the planner's start depends on changes when a task is added or ends.
func TestSeen(t *testing.T) {
	s, _, _ := open(t)
	a, _ := s.Add(ctx, "a", "")
	s.AddReview(ctx, ReviewTitle("o/r", 1), "")
	if got, _ := s.Seen(ctx); got != "0/1" {
		t.Errorf("seen %q", got)
	}
	s.Cancel(ctx, a.Name)
	if got, _ := s.Seen(ctx); got != "1/1" {
		t.Errorf("seen %q", got)
	}
}
