package gate

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yagihash/cage/internal/events"
)

// eventSource is an events.Source whose events the test sends.
type eventSource struct {
	mu   sync.Mutex
	subs []int
	send chan struct{}
}

func (s *eventSource) Subscribe(_ context.Context, _ string, n int) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.subs = append(s.subs, n)
	return "id", nil
}

func (s *eventSource) Listen(ctx context.Context, _ string, fn func()) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-s.send:
			fn()
		}
	}
}

func (s *eventSource) Unsubscribe(context.Context, string) error { return nil }

func (s *eventSource) subscribed() []int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.subs)
}

// A round that an event starts decides and reports as any, and records
// neither the head nor the user's +1s, by which a +1 is bound.
func TestAnEventsRoundRecordsNoHead(t *testing.T) {
	ctx := context.Background()
	f, g := newFake(t, head)
	g.Reactions = true
	rec := &fakeRecords{stands: true}
	r := &Runner{Gate: newGate(t, project), GitHub: g, Repositories: []string{repo}, Log: discard(), Records: rec}
	if err := r.round(ctx, false); err != nil {
		t.Fatal(err)
	}
	if rec.round != 0 || len(rec.seen) != 0 || rec.looks != 1 {
		t.Errorf("rounds %d, seen %v, looks %d", rec.round, rec.seen, rec.looks)
	}
	if len(f.runs) != 1 || f.runs[0]["conclusion"] != "success" {
		t.Errorf("runs %v", f.runs)
	}
	if err := r.round(ctx, true); err != nil {
		t.Fatal(err)
	}
	if rec.round != 1 || len(rec.seen) != 1 || rec.looks != 1 {
		t.Errorf("the interval's: rounds %d, seen %v, looks %d", rec.round, rec.seen, rec.looks)
	}
}

// A +1 that no recording round has seen yet is not told to be given again,
// nor is the operator told that the pull request waits for the user.
func TestAnEventsRoundLeavesANewPlusOne(t *testing.T) {
	ctx := context.Background()
	for _, pending := range []bool{true, false} {
		f, g := newFake(t, head)
		g.Reactions = true
		told := 0
		r := &Runner{Gate: newGate(t, project), GitHub: g, Repositories: []string{repo}, Log: discard(), Records: &fakeRecords{pending: pending},
			Notify: func(context.Context, string, PullRequest, Decision) { told++ }}
		if err := r.round(ctx, false); err != nil {
			t.Fatal(err)
		}
		out, _ := f.runs[0]["output"].(map[string]any)
		s, _ := out["summary"].(string)
		if again := strings.Contains(s, "add it again"); again == pending || (told == 0) != pending || f.runs[0]["conclusion"] == "success" {
			t.Errorf("pending %v: told %d times, summary %q", pending, told, s)
		}
	}
}

// The gate asks for the events of the pull requests of the repository
// itself; anyone may open one from another repository.
func TestTheGateAsksForItsOwnPullRequests(t *testing.T) {
	for headRepo, want := range map[string][]int{"o/r": {7}, "fork/r": nil} {
		ctx, cancel := context.WithCancel(context.Background())
		g := with(t, &ciFake{headRepo: headRepo, headRef: "topic"}, map[string]any{"/repos/o/r/pulls": []map[string]any{{"number": 7}}})
		src := &eventSource{send: make(chan struct{})}
		hub := &events.Hub{Source: src, Repo: repo, Log: discard()}
		r := &Runner{Gate: newGate(t, project), GitHub: g, Repositories: []string{repo}, Log: discard(), Events: hub.Part(true), EventsRepo: repo}
		_ = r.Round(ctx) // the fake takes no report
		if _, read := r.inside[7]; !read {
			t.Errorf("%s: the pull request was not read", headRepo)
		}
		time.Sleep(50 * time.Millisecond)
		if got := src.subscribed(); !slices.Equal(got, want) {
			t.Errorf("%s: subscribed to %v, want %v", headRepo, got, want)
		}
		cancel()
		r.Events.Close()
	}
}

// Of many pull requests, the gate asks for the latest: the subscriptions
// are left to the tasks'.
func TestTheGateAsksForSoManyOnly(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var pulls []map[string]any
	over := map[string]any{}
	for n := 1; n <= maxEvents+2; n++ {
		pulls = append(pulls, map[string]any{"number": n})
		over[fmt.Sprintf("/repos/o/r/pulls/%d", n)] = map[string]any{
			"number": n, "state": "open", "user": map[string]any{"login": "bot"},
			"base": map[string]any{"ref": "main", "repo": map[string]any{"full_name": "o/r", "default_branch": "main"}},
			"head": map[string]any{"sha": head, "ref": "topic", "repo": map[string]any{"full_name": "o/r"}},
		}
	}
	over["/repos/o/r/pulls"] = pulls
	src := &eventSource{send: make(chan struct{})}
	hub := &events.Hub{Source: src, Repo: repo, Log: discard()}
	r := &Runner{Gate: newGate(t, project), GitHub: with(t, &ciFake{}, over), Repositories: []string{repo}, Log: discard(), Events: hub.Part(true), EventsRepo: repo}
	_ = r.Round(ctx) // the fake takes no report
	time.Sleep(50 * time.Millisecond)
	got := src.subscribed()
	slices.Sort(got)
	if len(got) != maxEvents || got[0] != 3 {
		t.Errorf("subscribed to %v, want the latest %d", got, maxEvents)
	}
	cancel()
	r.Events.Close()
}
