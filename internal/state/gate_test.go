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
	ok, _, err := s.GateSee(ctx, "o/R", 7, head, "main", plusOnes, r)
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
	if ok, _, err := s.GateSee(ctx, "o/r", 8, "c", "main", []int64{3}, round(t, s)); err != nil || ok {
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
	if ok, _, err := g.GateSee(ctx, "O/r", 7, "a", "main", []int64{1}, round(t, g)); err != nil || !ok {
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
		if _, _, err := s.GateSee(ctx, "o/r", 7, "a", "main", nil, bad); err == nil {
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
		if _, _, err := s.GateSee(ctx, "o/r", n, "a", "main", []int64{int64(n)}, r); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := s.GateSeen(ctx, "O/R"); err != nil || len(got) != 2 || got[0] != 7 || got[1] != 8 {
		t.Errorf("seen %v, %v", got, err)
	}
	if err := s.GateForget(ctx, "O/R", []int{8}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.GateSeen(ctx, "o/r"); err != nil || len(got) != 1 || got[0] != 8 {
		t.Errorf("seen after %v, %v", got, err)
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
		if _, _, err := s.GateSee(ctx, repo, 1, "h", "main", []int64{1}, r); err != nil {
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

// A +1 is of what the pull request would merge into the base it had: a
// new base unbinds it as a new head does, and one first seen in the round
// of the change is bound to nothing. The gate is told of the change from
// then on.
func TestANewBaseUnbindsThePlusOne(t *testing.T) {
	s, _ := gateStore(t)
	see := func(base string, ids []int64) (bool, int) {
		t.Helper()
		ok, moved, err := s.GateSee(ctx, "o/r", 7, "a", base, ids, round(t, s))
		if err != nil {
			t.Fatal(err)
		}
		return ok, moved
	}
	see("stack", nil)
	if ok, moved := see("stack", []int64{1}); !ok || moved != 0 {
		t.Fatalf("before the change: stands %v, moved %d", ok, moved)
	}
	// The base changes, and a second +1 is first seen with it.
	if ok, moved := see("main", []int64{1, 2}); ok || moved != 1 {
		t.Errorf("at the change: stands %v, moved %d", ok, moved)
	}
	if ok, moved := see("main", []int64{1, 2}); ok || moved != 1 {
		t.Errorf("after the change: stands %v, moved %d", ok, moved)
	}
	// A +1 given once the gate has seen the head with its new base stands.
	if ok, moved := see("main", []int64{1, 2, 3}); !ok || moved != 1 {
		t.Errorf("a later +1: stands %v, moved %d", ok, moved)
	}
	// Each change that is seen counts, a change back too.
	see("stack", nil)
	if _, moved := see("main", nil); moved != 3 {
		t.Errorf("after two more changes: moved %d", moved)
	}
}

// A record of an earlier form has no base: the first base it is given is
// no change.
func TestARecordWithoutABaseTakesTheFirst(t *testing.T) {
	s, _ := gateStore(t)
	if _, _, err := s.GateSee(ctx, "o/r", 7, "a", "", nil, round(t, s)); err != nil {
		t.Fatal(err)
	}
	if ok, moved, err := s.GateSee(ctx, "o/r", 7, "a", "main", []int64{1}, round(t, s)); err != nil || !ok || moved != 0 {
		t.Errorf("the first base: stands %v, moved %d, err %v", ok, moved, err)
	}
	if _, moved, err := s.GateSee(ctx, "o/r", 7, "a", "other", nil, round(t, s)); err != nil || moved != 1 {
		t.Errorf("another base: moved %d, err %v", moved, err)
	}
}

// The passes outlive the pull request's other records, until they are
// forgotten one by one or the repository is no longer watched.
func TestGatePassesAreKeptUntilForgotten(t *testing.T) {
	s, _ := gateStore(t)
	for _, p := range []struct {
		n   int
		sha string
	}{{7, "a"}, {7, "b"}, {7, "a"}, {8, "c"}} {
		if err := s.GatePassed(ctx, "O/r", p.n, p.sha, true); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.GatePassed(ctx, "x/y", 1, "z", true); err != nil {
		t.Fatal(err)
	}
	if err := s.GateForget(ctx, "o/r", nil); err != nil {
		t.Fatal(err)
	}
	got, err := s.GatePasses(ctx, "o/R")
	if err != nil || len(got) != 2 || len(got[7]) != 2 || got[7][0] != "a" || got[7][1] != "b" || got[8][0] != "c" {
		t.Fatalf("passes = %v, err %v", got, err)
	}
	if err := s.GatePassed(ctx, "o/r", 7, "a", false); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GatePasses(ctx, "o/r"); len(got[7]) != 1 || got[7][0] != "b" {
		t.Errorf("after one is forgotten: %v", got)
	}
	if err := s.GateForgetRepos(ctx, []string{"o/r"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GatePasses(ctx, "x/y"); len(got) != 0 {
		t.Errorf("a repository no longer watched keeps %v", got)
	}
	if got, _ := s.GatePasses(ctx, "o/r"); len(got) != 2 {
		t.Errorf("the watched repository lost its passes: %v", got)
	}
	if err := s.GatePassed(ctx, "o/r", 7, "", true); err == nil {
		t.Error("a pass of no commit was taken")
	}
}

// A look goes by what the rounds recorded and records nothing: a head or a
// +1 it is the first to read is as new to the next round as without it.
func TestGateLookRecordsNothing(t *testing.T) {
	s, _ := gateStore(t)
	var pending bool
	look := func(head, base string, plusOnes ...int64) (bool, int) {
		t.Helper()
		var ok bool
		var moved int
		var err error
		ok, pending, moved, err = s.GateLook(ctx, "o/R", 7, head, base, plusOnes)
		if err != nil {
			t.Fatal(err)
		}
		return ok, moved
	}
	if ok, moved := look("a", "main", 1); ok || moved != 0 {
		t.Errorf("of nothing recorded: %v, %d", ok, moved)
	}
	see(t, s, "a", nil, round(t, s))
	if ok, _ := look("a", "main", 1); ok || !pending {
		t.Errorf("a +1 no round has seen: stands %v, pending %v", ok, pending)
	}
	if !see(t, s, "a", []int64{1}, round(t, s)) {
		t.Fatal("the look kept the round from binding the +1")
	}
	if ok, _ := look("a", "main", 1, 9); !ok || pending {
		t.Errorf("a +1 that a round bound: stands %v, pending %v", ok, pending)
	}
	if ok, moved := look("a", "dev", 1); ok || moved != 1 {
		t.Errorf("on another base: %v, %d", ok, moved)
	}
	// The case it is for: a push, a look at once, and then a +1 the user
	// gave to the head before. The round that sees both binds it to none.
	if ok, _ := look("b", "main", 1); ok || pending {
		t.Errorf("a new head: stands %v, pending %v", ok, pending)
	}
	if see(t, s, "b", []int64{1, 2}, round(t, s)) {
		t.Error("the look made the new head one seen before the +1")
	}
	if _, _, _, err := s.GateLook(ctx, "o/r", 7, "", "main", nil); err == nil {
		t.Error("no head was taken")
	}
}
