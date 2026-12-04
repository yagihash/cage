package state

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func gateStore(t *testing.T) (*Store, string) {
	t.Helper()
	dir := t.TempDir()
	st := filepath.Join(dir, "state")
	s, err := Open(st, filepath.Join(dir, "claims"))
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	g, err := OpenForGate(st)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { g.Close() })
	return g, st
}

func round(t *testing.T, s *Store) int64 {
	t.Helper()
	n, err := s.GateRound(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func see(t *testing.T, s *Store, head string, plusOnes []int64, r int64) bool {
	t.Helper()
	ok, err := s.GateSee(ctx, "o/R", 7, head, plusOnes, r)
	if err != nil {
		t.Fatal(err)
	}
	return ok
}

// A +1 stands for the head the gate had seen before it: until a new head.
func TestAPlusOneStandsForTheHeadSeenBefore(t *testing.T) {
	s, _ := gateStore(t)
	r1 := round(t, s)
	if see(t, s, "a", nil, r1) {
		t.Error("stands with no +1")
	}
	r2 := round(t, s)
	if r2 <= r1 {
		t.Fatalf("rounds %d, %d", r1, r2)
	}
	if !see(t, s, "a", []int64{1}, r2) {
		t.Error("a +1 on a head seen before does not stand")
	}
	if !see(t, s, "a", []int64{1}, round(t, s)) {
		t.Error("it stops standing on the same head")
	}
	if see(t, s, "b", []int64{1}, round(t, s)) {
		t.Error("it stands for a head pushed after it")
	}
	// The user takes it back and adds it again: a new +1.
	if !see(t, s, "b", []int64{2}, round(t, s)) {
		t.Error("a new +1 on the new head does not stand")
	}
}

// A +1 first seen in the round a new head is first seen stands for
// neither, for good: what the user saw cannot be told.
func TestAPlusOneWithANewHeadStandsForNone(t *testing.T) {
	s, _ := gateStore(t)
	see(t, s, "a", nil, round(t, s))
	if see(t, s, "b", []int64{1}, round(t, s)) {
		t.Error("stands for a head seen in the same round")
	}
	if see(t, s, "b", []int64{1}, round(t, s)) {
		t.Error("bound later")
	}
	// A pull request first seen with a +1 already on it.
	if ok, err := s.GateSee(ctx, "o/r", 8, "c", []int64{3}, round(t, s)); err != nil || ok {
		t.Errorf("stands %v, %v", ok, err)
	}
}

// Rounds go on across a reopen; the repository's case does not matter.
func TestGateRecordsLast(t *testing.T) {
	s, st := gateStore(t)
	see(t, s, "a", nil, round(t, s))
	s.Close()
	g, err := OpenForGate(st)
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	if ok, err := g.GateSee(ctx, "O/r", 7, "a", []int64{1}, round(t, g)); err != nil || !ok {
		t.Errorf("stands %v, %v", ok, err)
	}
}

// The gate opens only a store at its new name, of this cage's form; it
// never makes one.
func TestOpenForGateRefuses(t *testing.T) {
	dir := t.TempDir()
	if _, err := OpenForGate(dir); err == nil {
		t.Error("opened no store")
	}
	if _, err := os.Stat(filepath.Join(dir, DBFile)); err == nil {
		t.Error("made a store")
	}
	st, _ := oldStore(t)
	if _, err := OpenForGate(st); err == nil || !strings.Contains(err.Error(), "old name") {
		t.Errorf("err %v", err)
	}
	_, st = gateStore(t)
	s, err := Open(st, filepath.Join(st, "claims"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec("PRAGMA user_version = 11"); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if _, err := OpenForGate(st); err == nil || !strings.Contains(err.Error(), "does not upgrade") {
		t.Errorf("err %v", err)
	}
}

// A head that comes back does not bring back the +1 bound to it.
func TestAPlusOneDoesNotComeBackWithItsHead(t *testing.T) {
	s, _ := gateStore(t)
	see(t, s, "a", nil, round(t, s))
	if !see(t, s, "a", []int64{1}, round(t, s)) {
		t.Fatal("does not stand")
	}
	see(t, s, "b", []int64{1}, round(t, s))
	if see(t, s, "a", []int64{1}, round(t, s)) {
		t.Error("stands again for the head it was bound to")
	}
}

// Only a round GateRound gave is taken.
func TestGateSeeTakesStartedRoundsOnly(t *testing.T) {
	s, _ := gateStore(t)
	r := round(t, s)
	for _, bad := range []int64{0, r + 1} {
		if _, err := s.GateSee(ctx, "o/r", 7, "a", nil, bad); err == nil {
			t.Errorf("round %d taken", bad)
		}
	}
}

// A gate left running does not write into a store a newer cage upgraded.
func TestTheGateStopsWritingAnUpgradedStore(t *testing.T) {
	s, st := gateStore(t)
	o, err := Open(st, filepath.Join(st, "claims"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.db.Exec("PRAGMA user_version = 99"); err != nil {
		t.Fatal(err)
	}
	o.Close()
	if _, err := s.GateRound(ctx); err == nil || !strings.Contains(err.Error(), "form 99") {
		t.Errorf("err %v", err)
	}
}

// The records of pull requests no longer open are removed.
func TestGateForget(t *testing.T) {
	s, _ := gateStore(t)
	r := round(t, s)
	for _, n := range []int{7, 8} {
		if _, err := s.GateSee(ctx, "o/r", n, "a", []int64{int64(n)}, r); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.GateForget(ctx, "O/R", []int{8}); err != nil {
		t.Fatal(err)
	}
	var n int
	s.db.QueryRow("SELECT count(*) FROM gate_pulls").Scan(&n)
	var m int
	s.db.QueryRow("SELECT count(*) FROM gate_plus_ones WHERE number = 7").Scan(&m)
	if n != 1 || m != 0 {
		t.Errorf("%d pulls, %d +1s of #7 left", n, m)
	}
}

// The records of a repository no longer watched are removed.
func TestGateForgetRepos(t *testing.T) {
	s, _ := gateStore(t)
	r := round(t, s)
	for _, repo := range []string{"o/a", "o/b"} {
		if _, err := s.GateSee(ctx, repo, 1, "h", []int64{1}, r); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.GateForgetRepos(ctx, []string{"O/A"}); err != nil {
		t.Fatal(err)
	}
	var n int
	s.db.QueryRow("SELECT count(*) FROM gate_pulls WHERE repo = 'o/b'").Scan(&n)
	var m int
	s.db.QueryRow("SELECT count(*) FROM gate_pulls WHERE repo = 'o/a'").Scan(&m)
	if n != 0 || m != 1 {
		t.Errorf("o/b %d, o/a %d", n, m)
	}
}

// The stop commands' results are kept by name, replaced by the next, and
// forgotten when the command is gone.
func TestGateStopResults(t *testing.T) {
	s, st := gateStore(t)
	at := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	for _, r := range []StopResult{
		{Name: "ci", DefHash: "h1", MainSHA: "a", OK: false, Reason: "main's ci-ok failed", At: at},
		{Name: "ci", DefHash: "h1", MainSHA: "b", OK: true, At: at.Add(time.Minute)},
		{Name: "regress", DefHash: "h2", MainSHA: "b", OK: false, Reason: "exit 1", At: at},
	} {
		if err := s.GateRecordStop(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	// Anyone reads them: a store opened as cage task list does.
	r, err := OpenReadOnly(st)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	got, err := r.GateStopResults(ctx)
	if err != nil || len(got) != 2 || got[0].Name != "ci" || !got[0].OK || got[0].MainSHA != "b" || !got[0].At.Equal(at.Add(time.Minute)) || got[1].Reason != "exit 1" {
		t.Fatalf("results %+v, %v", got, err)
	}
	if err := s.GateForgetStops(ctx, []string{"regress"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := r.GateStopResults(ctx); len(got) != 1 || got[0].Name != "regress" {
		t.Errorf("after forgetting: %+v", got)
	}
	if err := s.GateRecordStop(ctx, StopResult{}); err == nil {
		t.Error("a result with no name was kept")
	}
}

// The gate's decision is kept with the head and the base it was made on,
// and counts only in the round it was made in: a pull request the gate has
// not decided on in its latest round has none, and a new head forgets it.
func TestTheGatesLastDecision(t *testing.T) {
	s, _ := gateStore(t)
	last := func() (GateDecision, bool) {
		t.Helper()
		d, ok, err := s.GateLastDecision(ctx, "o/R", 7)
		if err != nil {
			t.Fatal(err)
		}
		return d, ok
	}
	if _, ok := last(); ok {
		t.Fatal("a decision before any")
	}
	r := round(t, s)
	see(t, s, "a", nil, r)
	if err := s.GateDecided(ctx, "o/r", 7, "b", "main", false, r); err == nil {
		t.Error("decided on a head the gate did not see")
	}
	if err := s.GateDecided(ctx, "o/r", 7, "a", "main", true, r+1); err == nil {
		t.Error("decided in a round not started")
	}
	if err := s.GateDecided(ctx, "o/r", 7, "a", "", true, r); err == nil {
		t.Error("passed with no base")
	}
	if err := s.GateDecided(ctx, "O/r", 7, "a", "main", true, r); err != nil {
		t.Fatal(err)
	}
	if d, ok := last(); !ok || d != (GateDecision{"a", "main", true}) {
		t.Errorf("after a pass: %+v, %v", d, ok)
	}
	// A round under way has not decided on it yet.
	r = round(t, s)
	if d, ok := last(); ok {
		t.Errorf("in a new round: %+v", d)
	}
	see(t, s, "a", nil, r)
	if err := s.GateDecided(ctx, "o/r", 7, "a", "", false, r); err != nil {
		t.Fatal(err)
	}
	if d, ok := last(); !ok || d != (GateDecision{"a", "", false}) {
		t.Errorf("after a decision not to pass: %+v, %v", d, ok)
	}
	// A new head forgets the decision, also when the old head comes back.
	if err := s.GateDecided(ctx, "o/r", 7, "a", "main", true, r); err != nil {
		t.Fatal(err)
	}
	see(t, s, "b", nil, r)
	see(t, s, "a", nil, r)
	if d, ok := last(); ok {
		t.Errorf("after a new head: %+v", d)
	}
	if err := s.GateForget(ctx, "o/r", nil); err != nil {
		t.Fatal(err)
	}
	if _, ok := last(); ok {
		t.Error("a decision after the pull request closed")
	}
}
