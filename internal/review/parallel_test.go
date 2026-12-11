package review

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/yagihash/cage/internal/gate"
)

// gateLaunch is a Launch that holds each review until released, and counts
// how many run at once.
type gateLaunch struct {
	mu      sync.Mutex
	now     int
	peak    int
	started chan string
	release chan struct{}
	perPR   map[int]int
	samePR  bool // two reviewers ran on one pull request at once
}

func newGate() *gateLaunch {
	return &gateLaunch{started: make(chan string, 50), release: make(chan struct{}), perPR: map[int]int{}}
}

func (g *gateLaunch) launch(_ context.Context, t Target) (bool, error) {
	g.mu.Lock()
	g.now++
	g.peak = max(g.peak, g.now)
	g.perPR[t.N]++
	if g.perPR[t.N] > 1 {
		g.samePR = true
	}
	g.mu.Unlock()
	g.started <- t.String()
	<-g.release
	g.mu.Lock()
	g.now--
	g.perPR[t.N]--
	g.mu.Unlock()
	return true, nil
}

func waitStarted(t *testing.T, g *gateLaunch, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		select {
		case <-g.started:
		case <-time.After(5 * time.Second):
			t.Fatalf("only %d reviewers started, want %d", i, n)
		}
	}
}

func readyPulls(ns ...int) *fakeReader {
	f := &fakeReader{pulls: map[int]gate.PullRequest{}}
	for _, n := range ns {
		f.pulls[n] = gate.PullRequest{HeadSHA: "h", CIOK: true}
	}
	return f
}

// roundInBackground runs a round, which waits for a free reviewer when all
// are busy.
func roundInBackground(w *Watcher, ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	go func() { w.round(ctx); close(done) }()
	return done
}

// Decision 1: as many reviewers run at once as the setting says, and the
// default is one.
func TestParallelReviewersRunAtOnce(t *testing.T) {
	g := newGate()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w := &Watcher{GitHub: readyPulls(1, 2, 3), Repositories: []string{"o/r"}, Reviewer: reviewer, Log: quiet(),
		Parallel: func() int { return 2 }, Launch: g.launch}
	done := roundInBackground(w, ctx)
	waitStarted(t, g, 2)
	// A third waits for a free reviewer.
	select {
	case s := <-g.started:
		t.Fatalf("%s started beyond the limit", s)
	case <-time.After(100 * time.Millisecond):
	}
	g.release <- struct{}{}
	waitStarted(t, g, 1)
	close(g.release)
	<-done
	w.Wait()
	if g.peak != 2 {
		t.Errorf("peak %d reviewers at once, want 2", g.peak)
	}
}

func TestOneReviewerAtATimeByDefault(t *testing.T) {
	g := newGate()
	close(g.release)
	w := &Watcher{GitHub: readyPulls(1, 2, 3), Repositories: []string{"o/r"}, Reviewer: reviewer, Log: quiet(), Launch: g.launch, Attempts: 1}
	w.Round(context.Background())
	if g.peak != 1 || len(g.started) != 3 {
		t.Errorf("peak %d, %d reviews; want 1 at a time and all 3", g.peak, len(g.started))
	}
}

// The setting is asked for at every round, so a change needs no restart.
func TestParallelIsReadAtEveryRound(t *testing.T) {
	g := newGate()
	n := 1
	f := readyPulls(1)
	w := &Watcher{GitHub: f, Repositories: []string{"o/r"}, Reviewer: reviewer, Log: quiet(),
		Parallel: func() int { return n }, Launch: g.launch}
	w.round(context.Background())
	waitStarted(t, g, 1)
	n = 3
	f.pulls[2], f.pulls[3] = gate.PullRequest{HeadSHA: "h", CIOK: true}, gate.PullRequest{HeadSHA: "h", CIOK: true}
	w.round(context.Background())
	waitStarted(t, g, 2)
	close(g.release)
	w.Wait()
	if g.peak != 3 {
		t.Errorf("peak %d after the setting went to 3", g.peak)
	}
}

// Decision 3: one pull request is never reviewed by two reviewers at once,
// whatever the limit, even when its head moves while it is reviewed.
func TestOnePullRequestIsNotReviewedTwiceAtOnce(t *testing.T) {
	g := newGate()
	f := readyPulls(1)
	w := &Watcher{GitHub: f, Repositories: []string{"o/r"}, Reviewer: reviewer, Log: quiet(),
		Parallel: func() int { return 4 }, Launch: g.launch}
	w.round(context.Background())
	waitStarted(t, g, 1)
	f.pulls[1] = gate.PullRequest{HeadSHA: "h2", CIOK: true}
	w.round(context.Background())
	w.round(context.Background())
	select {
	case s := <-g.started:
		t.Fatalf("%s started while pull request 1 was being reviewed", s)
	case <-time.After(100 * time.Millisecond):
	}
	close(g.release)
	w.Wait()
	// Once it has finished, the new head is reviewed.
	w.Round(context.Background())
	if g.samePR || len(g.started) != 1 {
		t.Errorf("same pull request twice at once: %v; reviews after the first: %d, want 1", g.samePR, len(g.started))
	}
}

// What ADR-029 and ADR-031 keep: the tries per head hold with parallel
// reviewers.
func TestTriesPerHeadHoldInParallel(t *testing.T) {
	var mu sync.Mutex
	calls := map[int]int{}
	w := &Watcher{GitHub: readyPulls(1, 2), Repositories: []string{"o/r"}, Reviewer: reviewer, Log: quiet(),
		Parallel: func() int { return 2 },
		Launch: func(_ context.Context, t Target) (bool, error) {
			mu.Lock()
			calls[t.N]++
			mu.Unlock()
			return true, nil
		}}
	for i := 0; i < 5; i++ {
		w.Round(context.Background())
	}
	if calls[1] != 2 || calls[2] != 2 {
		t.Errorf("tries %v, want 2 on each head", calls)
	}
}

// Decision 2: what an ended pull request left is cleaned, and not what is
// open or being reviewed.
func TestCleanupSparesOpenAndRunningPullRequests(t *testing.T) {
	g := newGate()
	f := readyPulls(1, 2)
	var kept map[int]bool
	w := &Watcher{GitHub: f, Repositories: []string{"o/r"}, Reviewer: reviewer, Log: quiet(), Launch: g.launch, Parallel: func() int { return 4 },
		Cleanup: func(_ context.Context, repo string, keep func(int) bool) {
			kept = map[int]bool{}
			for n := 1; n <= 4; n++ {
				kept[n] = keep(n)
			}
		}}
	w.round(context.Background())
	waitStarted(t, g, 2)
	delete(f.pulls, 2) // 2 is not open any more
	w.round(context.Background())
	// 1 and 2 are running (2 is not open), 3 was never there; 4 too., 3 was never there.
	if !kept[1] || !kept[2] || kept[3] {
		t.Errorf("keep = %v", kept)
	}
	close(g.release)
	w.Wait()
	// A dry run removes nothing.
	kept = nil
	dry := &Watcher{GitHub: f, Repositories: []string{"o/r"}, Reviewer: reviewer, Log: quiet(), DryRun: true, Out: &discard{},
		Cleanup: func(context.Context, string, func(int) bool) { t.Error("cleaned in a dry run") }}
	dry.Round(context.Background())
}

type discard struct{}

func (*discard) Write(p []byte) (int, error) { return len(p), nil }

// ADR-20261211T174456Z-c472cbee: while every agent is held for the Claude
// account's usage, no reviewer starts, and the pull request still waits:
// once the hold ends, it is reviewed.
func TestHeldForTheUsageStartsNoReviewer(t *testing.T) {
	var launched []string
	held := true
	w := &Watcher{GitHub: readyPulls(1), Repositories: []string{"o/r"}, Reviewer: reviewer, Log: quiet(),
		Held: func() (string, bool) { return "the 7d window is at 99%", held },
		Launch: func(_ context.Context, t Target) (bool, error) {
			launched = append(launched, t.String())
			return true, nil
		}}
	if err := w.Round(context.Background()); err != nil || len(launched) != 0 {
		t.Fatalf("held, yet launched %v, %v", launched, err)
	}
	held = false
	if err := w.Round(context.Background()); err != nil || len(launched) != 1 {
		t.Errorf("after the hold, launched %v, %v", launched, err)
	}
}
