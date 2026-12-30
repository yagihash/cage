package dispatch

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/yagihash/cage/internal/agent"
	"github.com/yagihash/cage/internal/gate"
	"github.com/yagihash/cage/internal/github"
	"github.com/yagihash/cage/internal/state"
)

// movingGitHub answers as GitHub does of tasks with one branch and one pull
// request each. It is an http.RoundTripper, with no network, so that it
// works under synctest's clock.
type movingGitHub struct {
	pulls []*movingPull
}

type movingPull struct {
	task   string
	number int
	head   int  // of the branch, which a push changes
	gone   bool // the branch was removed
	merged bool
	fail   func(http.ResponseWriter) // answers every read of the task, when set
	// during runs in the middle of a read of the task: when what became of
	// its merged pull request is read (TaskEnd), or the timeline of its open
	// one (the snapshot).
	during func(*movingPull)
}

func (g *movingGitHub) RoundTrip(req *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	g.serve(w, req)
	return w.Result(), nil
}

func (g *movingGitHub) serve(w http.ResponseWriter, req *http.Request) {
	for _, p := range g.pulls {
		branch := agent.StackBranch(p.task, 1)
		path, q := req.URL.Path, req.URL.Query()
		refs := path == "/repos/o/r/git/matching-refs/heads/"+agent.TaskBranch(p.task)
		list := path == "/repos/o/r/pulls" && (q.Get("head") == "o:"+branch || q.Get("head") == "o:"+agent.TaskBranch(p.task))
		one := path == fmt.Sprintf("/repos/o/r/pulls/%d", p.number)
		timeline := path == fmt.Sprintf("/repos/o/r/issues/%d/timeline", p.number)
		checks := path == fmt.Sprintf("/repos/o/r/commits/%s/check-runs", p.sha())
		if !refs && !list && !one && !timeline && !checks {
			continue
		}
		first := q.Get("head") == "o:"+branch
		switch {
		case p.fail != nil:
			p.fail(w)
		case refs && p.gone:
			w.Write([]byte(`[]`))
		case refs:
			fmt.Fprintf(w, `[{"ref":"refs/heads/%s","object":{"sha":"%s"}}]`, branch, p.sha())
		case list && first && q.Get("state") == "all" && p.merged:
			w.Write([]byte(`[{"state":"closed","merged_at":"2026-01-01T00:00:00Z","base":{"ref":"main","repo":{"default_branch":"main"}}}]`))
			p.moves()
		case list && first && !p.merged:
			fmt.Fprintf(w, `[{"number":%d,"state":"open","head":{"sha":"%s"},"base":{"ref":"main"}}]`, p.number, p.sha())
		case list:
			w.Write([]byte(`[]`))
		case one:
			fmt.Fprintf(w, `{"number":%d,"mergeable":true,"base":{"ref":"main"}}`, p.number)
		case timeline:
			w.Write([]byte(`[]`))
			p.moves()
		case checks:
			w.Write([]byte(`{"check_runs":[]}`))
		}
		return
	}
	http.NotFound(w, req)
}

func (p *movingPull) sha() string { return fmt.Sprintf("h%d-%d", p.number, p.head) }

func (p *movingPull) moves() {
	if p.during != nil {
		p.during(p)
	}
}

// mergeOnce merges the pull request and removes its branch, as a merge does.
func mergeOnce(p *movingPull) { p.merged, p.gone, p.during = true, true, nil }

// push moves the branch at every read.
func push(p *movingPull) { p.head++ }

// movedRig is a dispatcher with an interval of an hour over a movingGitHub
// with n tasks. rounds gets the time since the start of each round.
type movedRig struct {
	*rig
	gh     *movingGitHub
	rounds []time.Duration
}

func newMovedRig(t *testing.T, n int) *movedRig {
	t.Helper()
	r := &movedRig{rig: newRig(t, 2), gh: &movingGitHub{}}
	c := github.New(&gate.GitHub{
		Base: "http://github.invalid", Token: func(context.Context, string) (string, error) { return "t", nil },
		HTTPClient: &http.Client{Transport: r.gh}, CIApp: "github-actions", CICheck: "ci-ok",
	})
	r.d.Look, r.d.GitHub, r.d.Pulls = nil, c, c
	r.d.Cleaner = endingCleaner{r.store, &fakeCleaner{}}
	r.cfg.interval = time.Hour
	start := time.Now()
	r.d.Config = func() (Config, error) {
		r.rounds = append(r.rounds, time.Since(start))
		return r.cfg, nil
	}
	for i := range n {
		r.gh.pulls = append(r.gh.pulls, &movingPull{task: r.add(t, state.PROpen), number: 7 + i})
	}
	return r
}

// runFor runs the dispatcher for d of synctest's clock.
func (r *movedRig) runFor(t *testing.T, d time.Duration) {
	t.Helper()
	c, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	if err := r.d.Run(c); err != nil {
		t.Fatal(err)
	}
}

// lines are the log's lines at the level that contain s.
func (r *movedRig) lines(level, s string) []string {
	var out []string
	for l := range strings.Lines(r.logs.String()) {
		if strings.Contains(l, "level="+level+" ") && strings.Contains(l, s) {
			out = append(out, l)
		}
	}
	return out
}

func (r *movedRig) wantRounds(t *testing.T, want ...time.Duration) {
	t.Helper()
	if !slices.Equal(r.rounds, want) {
		t.Errorf("rounds at %v, want %v\n%s", r.rounds, want, r.logs)
	}
}

const movedText = "moved while they were read"

// movedPaths are the two reads a move may fall into: the end of the task,
// whose pull request is merged already, and the snapshot of an open one.
var movedPaths = map[string]struct {
	merged bool
	warn   string // what is logged of a task that keeps moving
}{
	"the end":      {true, "cannot read the pull requests of the task"},
	"the snapshot": {false, "a round failed"},
}

func eachMovedPath(t *testing.T, f func(t *testing.T, merged bool, warn string)) {
	for name, p := range movedPaths {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) { f(t, p.merged, p.warn) })
		})
	}
}

// A pull request that merges while its task is read is no warning, and the
// task ends seconds later, not an interval later.
func TestATaskThatMovedIsReadAgainSoon(t *testing.T) {
	eachMovedPath(t, func(t *testing.T, merged bool, _ string) {
		r := newMovedRig(t, 1)
		p := r.gh.pulls[0]
		p.merged, p.during = merged, mergeOnce
		r.runFor(t, time.Minute)
		if got := r.state(t, p.task); got != state.Merged {
			t.Errorf("the task is %s a minute later, want merged", got)
		}
		r.wantRounds(t, 0, 5*time.Second)
		if w := r.lines("WARN", ""); len(w) != 0 {
			t.Errorf("warned: %v", w)
		}
		if l := r.lines("INFO", movedText); len(l) != 1 || !strings.Contains(l[0], "task="+p.task) {
			t.Errorf("told of the move: %v, want one line with the task", l)
		}
	})
}

// A task that keeps moving is read soon once; then the interval and the
// warnings are back. Once it was read well, a move is a new one.
func TestATaskThatKeepsMovingGoesBackToTheInterval(t *testing.T) {
	eachMovedPath(t, func(t *testing.T, merged bool, warn string) {
		r := newMovedRig(t, 1)
		p := r.gh.pulls[0]
		p.merged, p.during = merged, push
		r.runFor(t, 2*time.Hour+time.Minute)
		const s = 5 * time.Second
		r.wantRounds(t, 0, s, time.Hour+s, 2*time.Hour+s)
		if l := r.lines("INFO", movedText); len(l) != 1 {
			t.Errorf("%d lines at INFO, want the first alone: %v", len(l), l)
		}
		if l := r.lines("WARN", movedText); len(l) != 3 || !strings.Contains(l[0], warn) || !strings.Contains(l[0], p.task) {
			t.Errorf("warnings of the move: %v, want 3 of %q", l, warn)
		}
		if merged {
			return // a good read ends the task
		}
		p.during = nil
		if err := r.d.Round(ctx); err != nil {
			t.Fatal(err)
		}
		r.logs.Reset()
		p.during = mergeOnce
		r.runFor(t, time.Minute)
		if l := r.lines("WARN", ""); len(l) != 0 || r.state(t, p.task) != state.Merged {
			t.Errorf("a move after a good read: the task is %s, warnings %v", r.state(t, p.task), l)
		}
	})
}

// Tasks that move in turn do not keep the rounds seconds apart.
func TestTasksThatMoveInTurnDoNotKeepTheRoundsShort(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newMovedRig(t, 2)
		for i, p := range r.gh.pulls {
			p.during = func(p *movingPull) {
				if len(r.rounds)%2 == i {
					push(p)
				}
			}
		}
		r.runFor(t, time.Hour+time.Minute)
		const s = 5 * time.Second
		r.wantRounds(t, 0, s, time.Hour+s, time.Hour+2*s)
		if l := r.lines("WARN", ""); len(l) != 0 {
			t.Errorf("warned of tasks that did not move twice in a row: %v", l)
		}
	})
}

// The failure of another task in the same round is warned of as ever.
func TestAMoveHidesNoOtherFailure(t *testing.T) {
	eachMovedPath(t, func(t *testing.T, merged bool, _ string) {
		r := newMovedRig(t, 2)
		p, bad := r.gh.pulls[0], r.gh.pulls[1]
		p.merged, p.during = merged, mergeOnce
		bad.fail = func(w http.ResponseWriter) { http.Error(w, "boom", http.StatusNotFound) }
		r.runFor(t, time.Second)
		for _, want := range []string{"cannot read the pull requests of the task;", "a round failed"} {
			if l := r.lines("WARN", want); len(l) != 1 || !strings.Contains(l[0], bad.task) {
				t.Errorf("%q of %s: %v", want, bad.task, l)
			}
		}
		if l := r.lines("WARN", movedText); len(l) != 0 {
			t.Errorf("warned of the move: %v", l)
		}
		if l := r.lines("INFO", movedText); len(l) != 1 {
			t.Errorf("told of the move: %v", l)
		}
	})
}

// GitHub's rate limit is waited for in full, whatever moved before it.
func TestAMoveDoesNotShortenTheRateLimit(t *testing.T) {
	eachMovedPath(t, func(t *testing.T, merged bool, _ string) {
		r := newMovedRig(t, 2)
		p, next := r.gh.pulls[0], r.gh.pulls[1]
		reset := time.Now().Add(10 * time.Minute)
		p.merged = merged
		p.during = func(p *movingPull) {
			mergeOnce(p)
			next.fail = func(w http.ResponseWriter) {
				if !time.Now().Before(reset) {
					w.Write([]byte(`[]`))
					return
				}
				w.Header().Set("X-RateLimit-Remaining", "0")
				w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
				http.Error(w, "API rate limit exceeded", http.StatusForbidden)
			}
		}
		r.runFor(t, 30*time.Minute)
		if len(r.rounds) != 2 || r.rounds[1] < 10*time.Minute {
			t.Errorf("rounds at %v, want the second after the limit's reset (10m)\n%s", r.rounds, r.logs)
		}
		if l := r.lines("INFO", movedText); len(l) != 1 {
			t.Errorf("told of the move: %v", l)
		}
	})
}

// A dry run reads again soon too, and says what it would do.
func TestADryRunReadsATaskThatMovedAgain(t *testing.T) {
	eachMovedPath(t, func(t *testing.T, merged bool, _ string) {
		r := newMovedRig(t, 1)
		r.d.DryRun = true
		p := r.gh.pulls[0]
		p.merged, p.during = merged, mergeOnce
		before := r.state(t, p.task)
		r.runFor(t, time.Minute)
		r.wantRounds(t, 0, 5*time.Second)
		if l := r.lines("INFO", "to=merged"); len(l) != 1 || !strings.Contains(l[0], "would move the task") {
			t.Errorf("would move: %v", l)
		}
		if w := r.lines("WARN", ""); len(w) != 0 || r.state(t, p.task) != before {
			t.Errorf("the task is %s, warnings %v", r.state(t, p.task), w)
		}
	})
}

// One round alone (cage dispatch --once) has no next one to leave the task
// to: a snapshot that moved still fails it.
func TestOneRoundFailsOnASnapshotThatMoved(t *testing.T) {
	r := newMovedRig(t, 1)
	r.gh.pulls[0].during = mergeOnce
	if err := r.d.Round(ctx); err == nil || !strings.Contains(err.Error(), movedText) {
		t.Errorf("Round = %v, want the move", err)
	}
}
