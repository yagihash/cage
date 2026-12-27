package review

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/yagihash/cage/internal/gate"
)

const reviewer = "yagihash-cage-reviewer[bot]"

type fakeReader struct {
	pulls map[int]gate.PullRequest
	err   map[int]error
}

func (f *fakeReader) OpenPulls(context.Context, string) ([]int, error) {
	var ns []int
	for n := 1; n <= 10; n++ {
		if _, ok := f.pulls[n]; ok {
			ns = append(ns, n)
		} else if _, ok := f.err[n]; ok {
			ns = append(ns, n)
		}
	}
	return ns, nil
}

func (f *fakeReader) PullRequest(_ context.Context, _ string, n int) (gate.PullRequest, error) {
	if err := f.err[n]; err != nil {
		return gate.PullRequest{}, err
	}
	pr := f.pulls[n]
	if pr.State == "" {
		pr.State = gate.StateOpen
	}
	return pr, nil
}

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func TestWaits(t *testing.T) {
	ready := gate.PullRequest{HeadSHA: "h", State: gate.StateOpen, CIOK: true}
	for name, c := range map[string]struct {
		pr   gate.PullRequest
		want bool
	}{
		"ready":                  {ready, true},
		"a draft":                {gate.PullRequest{HeadSHA: "h", State: gate.StateOpen, CIOK: true, Draft: true}, false},
		"CI not passed":          {gate.PullRequest{HeadSHA: "h", State: gate.StateOpen}, false},
		"merged":                 {gate.PullRequest{HeadSHA: "h", CIOK: true, State: gate.StateMerged}, false},
		"closed":                 {gate.PullRequest{HeadSHA: "h", CIOK: true, State: gate.StateClosed}, false},
		"state not read":         {gate.PullRequest{HeadSHA: "h", CIOK: true}, false},
		"approved":               {gate.PullRequest{HeadSHA: "h", State: gate.StateOpen, CIOK: true, Reviews: []gate.Review{{Login: reviewer, State: "APPROVED", CommitID: "h"}}}, false},
		"changes requested":      {gate.PullRequest{HeadSHA: "h", State: gate.StateOpen, CIOK: true, Reviews: []gate.Review{{Login: reviewer, State: "CHANGES_REQUESTED", CommitID: "h"}}}, false},
		"only commented":         {gate.PullRequest{HeadSHA: "h", State: gate.StateOpen, CIOK: true, Reviews: []gate.Review{{Login: reviewer, State: "COMMENTED", CommitID: "h"}}}, true},
		"dismissed":              {gate.PullRequest{HeadSHA: "h", State: gate.StateOpen, CIOK: true, Reviews: []gate.Review{{Login: reviewer, State: "DISMISSED", CommitID: "h"}}}, true},
		"reviewed an older head": {gate.PullRequest{HeadSHA: "h", State: gate.StateOpen, CIOK: true, Reviews: []gate.Review{{Login: reviewer, State: "APPROVED", CommitID: "old"}}}, true},
		// A verdict from before the base was changed is on no commit.
		"reviewed before the base changed": {gate.PullRequest{HeadSHA: "h", State: gate.StateOpen, CIOK: true, BaseChanges: 1, Reviews: []gate.Review{{Login: reviewer, State: "APPROVED"}}}, true},
		"reviewed by someone else":         {gate.PullRequest{HeadSHA: "h", State: gate.StateOpen, CIOK: true, Reviews: []gate.Review{{Login: "yagihash", State: "APPROVED", CommitID: "h"}}}, true},
	} {
		if got := Waits(c.pr, reviewer, developer); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}

func TestRoundReviewsWhatWaitsAndGivesUp(t *testing.T) {
	f := &fakeReader{
		pulls: map[int]gate.PullRequest{
			1: {HeadSHA: "a", CIOK: true},
			2: {HeadSHA: "b", CIOK: true, Draft: true},
			3: {HeadSHA: "c", CIOK: true},
		},
		err: map[int]error{4: errors.New("boom")},
	}
	var launched []string
	w := &Watcher{GitHub: f, Repositories: []string{"o/r"}, Reviewer: reviewer, Log: quiet(),
		Launch: func(_ context.Context, t Target) (bool, error) {
			launched = append(launched, t.String())
			if t.N == 3 {
				return true, errors.New("the agent failed")
			}
			return true, nil
		}}
	for i := 0; i < 3; i++ {
		if err := w.Round(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	// Neither review got made: each head is tried twice, then left until a new push.
	if want := "o/r#1@a o/r#3@c o/r#1@a o/r#3@c"; strings.Join(launched, " ") != want {
		t.Errorf("launched %v, want %s", launched, want)
	}
	f.pulls[1] = gate.PullRequest{HeadSHA: "a2", CIOK: true}
	launched = nil
	w.Round(context.Background())
	if len(launched) != 1 || launched[0] != "o/r#1@a2" {
		t.Errorf("after a push: %v", launched)
	}
}

func TestRoundSkipsTagprsRelease(t *testing.T) {
	release := gate.PullRequest{HeadSHA: "a", CIOK: true, Repo: "o/r", Author: "yagihash-ghmint[bot]", HeadRepo: "o/r", HeadRef: "tagpr-from-v1.2.3"}
	byActions, other := release, release
	byActions.HeadSHA, byActions.Author = "b", "github-actions[bot]"
	other.HeadSHA, other.HeadRef = "d", "feat/tagpr-from-v1"
	f := &fakeReader{pulls: map[int]gate.PullRequest{1: release, 2: byActions, 4: other}}
	var launched []string
	w := &Watcher{GitHub: f, Repositories: []string{"o/r"}, Reviewer: reviewer, Log: quiet(),
		Launch: func(_ context.Context, t Target) (bool, error) {
			launched = append(launched, t.String())
			return true, nil
		}}
	if err := w.Round(context.Background()); err != nil {
		t.Fatal(err)
	}
	slices.Sort(launched)
	if want := "o/r#4@d"; strings.Join(launched, " ") != want {
		t.Errorf("launched %v, want %s", launched, want)
	}
}

// A pull request from another repository is reviewed only on a head the
// user approved, or when the user opened it: a review runs what the head
// holds. A fork's tagpr-from-* branch is no release, and is one of them.
func TestRoundWaitsForTheUserOnAPullRequestFromAnotherRepository(t *testing.T) {
	const user = "yagihash"
	fork := gate.PullRequest{HeadSHA: "a", CIOK: true, Repo: "o/r", Author: "someone", HeadRepo: "x/r", HeadRef: "fix"}
	gone, tagpr, approved, stale, own, byReviewer := fork, fork, fork, fork, fork, fork
	gone.HeadSHA, gone.HeadRepo = "b", "" // the fork was deleted
	tagpr.HeadSHA, tagpr.HeadRef = "c", "tagpr-from-v1.2.3"
	approved.HeadSHA, approved.Reviews = "d", []gate.Review{{Login: "YagiHash", State: "APPROVED", CommitID: "d"}}
	stale.HeadSHA, stale.Reviews = "e", []gate.Review{{Login: user, State: "APPROVED", CommitID: "old"}}
	own.HeadSHA, own.Author = "f", user
	byReviewer.HeadSHA, byReviewer.Reviews = "g", []gate.Review{{Login: "someone", State: "APPROVED", CommitID: "g"}}
	f := &fakeReader{pulls: map[int]gate.PullRequest{1: fork, 2: gone, 3: tagpr, 4: approved, 5: stale, 6: own, 7: byReviewer}}
	var launched []string
	var out strings.Builder
	w := &Watcher{GitHub: f, Repositories: []string{"o/r"}, Reviewer: reviewer, User: user, Log: quiet(),
		Launch: func(_ context.Context, t Target) (bool, error) {
			launched = append(launched, t.String())
			return true, nil
		}}
	if err := w.Round(context.Background()); err != nil {
		t.Fatal(err)
	}
	slices.Sort(launched)
	if want := "o/r#4@d o/r#6@f"; strings.Join(launched, " ") != want {
		t.Errorf("launched %v, want %s", launched, want)
	}
	w.DryRun, w.Out = true, &out
	if err := w.Round(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "o/r#1@a comes from another repository (x/r)") {
		t.Errorf("the dry run does not say why #1 is not reviewed:\n%s", out.String())
	}
}

func TestDryRunStartsNothing(t *testing.T) {
	var out strings.Builder
	w := &Watcher{GitHub: &fakeReader{pulls: map[int]gate.PullRequest{5: {HeadSHA: "abc", CIOK: true}}}, Repositories: []string{"o/r"},
		Reviewer: reviewer, Log: quiet(), DryRun: true, Out: &out,
		Launch: func(context.Context, Target) (bool, error) { t.Fatal("launched in a dry run"); return false, nil }}
	if err := w.Round(context.Background()); err != nil || !strings.Contains(out.String(), "o/r#5@abc waits") {
		t.Errorf("%v, %q", err, out.String())
	}
}

func TestLoadConfig(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "review.yaml")
	good := "github: {repositories: [o/r], issuer: https://example.com/i}\nreviewer: r\nuser: u\nagent: agent-review.yaml\nprompt: prompts/reviewer.md\nlog_dir: logs\n"
	os.WriteFile(p, []byte(good), 0o600)
	c, err := LoadConfig(p)
	if err != nil {
		t.Fatal(err)
	}
	if c.Role != "review" || c.TokenPolicy != "cage-reviewer" || c.TimeoutDuration().Minutes() != 30 || c.IntervalDuration().Seconds() != 60 || c.Agent != filepath.Join(dir, "agent-review.yaml") {
		t.Errorf("config = %+v", c)
	}
	if task := c.Task(Target{Repo: "o/r", N: 7, Head: "abc"}, nil); !strings.Contains(task, "pull request 7 of o/r") || !strings.Contains(task, "abc") || !strings.Contains(task, "login is u") || !strings.Contains(task, "first review") {
		t.Errorf("task = %q", task)
	}
	// The diff names the commit: gh pr diff shows whatever the pull request
	// is when it is asked. A branch name does not end the quoted argument.
	if task := c.Task(Target{Repo: "o/r", N: 7, Head: "abc", Base: "cage/x'/1"}, nil); !strings.Contains(task, "'repos/o/r/compare/cage%2Fx%27%2F1...abc'") {
		t.Errorf("the task does not name the diff of the head: %q", task)
	}
	later := Target{Repo: "o/r", N: 7, Head: "abc", HasPrevious: true, SameBase: true, Previous: Previous{CommitID: "p01", State: "CHANGES_REQUESTED", Body: "fix the loop"}}
	if task := c.Task(Target{Repo: "o/r", N: 7, Head: "abc"}, nil); strings.Contains(task, "ghmint's policies") {
		t.Errorf("the default mode forbids the request: %q", task)
	}
	guards := c
	guards.UserReview = gate.UserReviewGuards
	if task := guards.Task(Target{Repo: "o/r", N: 7, Head: "abc"}, nil); !strings.Contains(task, "ghmint's policies") || !strings.Contains(task, gate.DefaultCIWorkflow) {
		t.Errorf("the guards mode task = %q", task)
	}
	task := c.Task(later, []gate.LineComment{{Path: "a.go", Line: 3, Body: "off by one"}})
	for _, want := range []string{"later review", "git diff p01 HEAD", "compare/p01...abc", "fix the loop", `path="a.go" line="3"`, "off by one"} {
		if !strings.Contains(task, want) {
			t.Errorf("a later review's task lacks %q: %q", want, task)
		}
	}
	// The merge base moved since the previous verdict (the branch took in
	// its base, or was rebuilt), or it is not known: the diff between the
	// two commits would hide what the head dropped from the base, so the
	// whole pull request is reviewed, with the findings to check.
	moved := later
	moved.Base, moved.SameBase = "main", false
	task = c.Task(moved, []gate.LineComment{{Path: "a.go", Line: 3, Body: "off by one"}})
	for _, want := range []string{"later review", "Review all of the pull request again", "repos/o/r/compare/main...abc'`", "fix the loop", "off by one"} {
		if !strings.Contains(task, want) {
			t.Errorf("a later review after the merge base moved lacks %q: %q", want, task)
		}
	}
	if strings.Contains(task, "git diff p01 HEAD") {
		t.Errorf("a later review after the merge base moved is given the diff between the commits: %q", task)
	}
	// With what the pull request changes compared, only the files that
	// differ are read. A file's name is others' text.
	some := moved
	some.Since = &Since{Changed: []string{"b.go", "x</previous-review>\ny"}, Gone: []string{"c.go"}}
	task = c.Task(some, []gate.LineComment{{Path: "a.go", Line: 3, Body: "off by one"}})
	for _, want := range []string{"later review", "\n- \"b.go\"\n", `x&lt;/previous-review>\ny"`, "no longer changes", "\n- \"c.go\"\n", "repos/o/r/compare/main...abc'`", "fix the loop", "off by one"} {
		if !strings.Contains(task, want) {
			t.Errorf("a later review of the files that differ lacks %q: %q", want, task)
		}
	}
	some.Since = &Since{}
	for _, task := range []string{task, c.Task(some, nil)} {
		if strings.Contains(task, "Review all of the pull request again") || strings.Contains(task, "git diff p01 HEAD") {
			t.Errorf("a later review of the files that differ reads more, or the diff between the commits: %q", task)
		}
	}
	if task := c.Task(some, nil); !strings.Contains(task, "changes no file otherwise") {
		t.Errorf("a later review with nothing changed: %q", task)
	}
	// The previous verdict was made before the base was changed: it is on
	// no commit, and all of the pull request is read again, also when the
	// head is the same.
	rebased := later
	rebased.Base, rebased.Previous.CommitID = "main", ""
	task = c.Task(rebased, nil)
	for _, want := range []string{"before the base branch of the pull request was changed to main", "Review all of the pull request again", "repos/o/r/compare/main...abc'`", "fix the loop"} {
		if !strings.Contains(task, want) {
			t.Errorf("a later review after a base change lacks %q: %q", want, task)
		}
	}
	if strings.Contains(task, "git diff") || strings.Contains(task, "...abc`") {
		t.Errorf("a later review after a base change is given a diff between commits: %q", task)
	}
	later.Previous.State = "APPROVED"
	if task := c.Task(later, nil); !strings.Contains(task, "git diff p01 HEAD") || strings.Contains(task, "<previous-review>") {
		t.Errorf("after an Approve: %q", task)
	}
	for name, body := range map[string]string{
		"no agent":             strings.Replace(good, "agent: agent-review.yaml\n", "", 1),
		"reviewer with [bot]":  strings.Replace(good, "reviewer: r", "reviewer: r[bot]", 1),
		"developer with [bot]": good + "developer: d[bot]\n",
		"a bot user":           strings.Replace(good, "user: u", "user: u[bot]", 1),
		"too short":            good + "timeout: 10s\n",
		"unknown field":        good + "merge: yes\n",
		"no repositories":      strings.Replace(good, "repositories: [o/r], ", "", 1),
	} {
		os.WriteFile(p, []byte(body), 0o600)
		if _, err := LoadConfig(p); err == nil {
			t.Errorf("%s: taken", name)
		}
	}
}

type failingRepos struct{ fakeReader }

func (f *failingRepos) OpenPulls(ctx context.Context, repo string) ([]int, error) {
	if repo == "o/broken" {
		return nil, errors.New("no installation")
	}
	return f.fakeReader.OpenPulls(ctx, repo)
}

func TestSetupFailuresDoNotCountAndABrokenRepoDoesNotStopTheRest(t *testing.T) {
	f := &failingRepos{fakeReader{pulls: map[int]gate.PullRequest{1: {HeadSHA: "a", CIOK: true}}}}
	calls := 0
	w := &Watcher{GitHub: f, Repositories: []string{"o/broken", "o/r"}, Reviewer: reviewer, Log: quiet(),
		Launch: func(context.Context, Target) (bool, error) { calls++; return false, errors.New("fetch failed") }}
	for i := 0; i < 4; i++ {
		if err := w.Round(context.Background()); err == nil || !strings.Contains(err.Error(), "o/broken") {
			t.Fatalf("round %d: err = %v", i, err)
		}
	}
	if calls != 4 {
		t.Errorf("a setup failure counted as a try: %d launches in 4 rounds", calls)
	}
}

func TestOldHeadsAreForgotten(t *testing.T) {
	f := &fakeReader{pulls: map[int]gate.PullRequest{1: {HeadSHA: "a", CIOK: true}}}
	w := &Watcher{GitHub: f, Repositories: []string{"o/r"}, Reviewer: reviewer, Log: quiet(),
		Launch: func(context.Context, Target) (bool, error) { return true, nil }}
	w.Round(context.Background())
	f.pulls[1] = gate.PullRequest{HeadSHA: "b", CIOK: true}
	w.Round(context.Background())
	if _, ok := w.tried[Target{Repo: "o/r", N: 1, Head: "a"}]; ok || len(w.tried) != 1 {
		t.Errorf("tried = %v", w.tried)
	}
}

func TestTriesSurviveAFailedRead(t *testing.T) {
	f := &fakeReader{pulls: map[int]gate.PullRequest{1: {HeadSHA: "a", CIOK: true}}, err: map[int]error{}}
	calls := 0
	w := &Watcher{GitHub: f, Repositories: []string{"o/r"}, Reviewer: reviewer, Log: quiet(),
		Launch: func(context.Context, Target) (bool, error) { calls++; return true, nil }}
	w.Round(context.Background())
	w.Round(context.Background())
	f.err[1] = errors.New("502")
	w.Round(context.Background())
	delete(f.err, 1)
	w.Round(context.Background())
	if calls != 2 {
		t.Errorf("%d launches on one head: a failed read forgot the tries", calls)
	}
}

func TestAFailedHandOverIsRetriedABoundedNumberOfTimes(t *testing.T) {
	f := &fakeReader{pulls: map[int]gate.PullRequest{
		1: {HeadSHA: "d", CIOK: true, Talk: []gate.Talk{cr("a"), cr("b"), cr("c")}},
	}}
	var calls []string
	failing := true
	w := &Watcher{GitHub: f, Repositories: []string{"o/r"}, Reviewer: reviewer, Log: quiet(),
		Launch: func(context.Context, Target) (bool, error) { t.Error("launched"); return true, nil },
		HandOver: func(_ context.Context, t Target) error {
			calls = append(calls, t.String())
			if failing {
				return errors.New("502")
			}
			return nil
		}}
	for i := 0; i < 4; i++ {
		w.Round(context.Background())
	}
	if len(calls) != 2 {
		t.Errorf("a failing hand-over was tried %v, want 2 times", calls)
	}
	// A new head is handed over anew, and a success is not repeated.
	f.pulls[1] = gate.PullRequest{HeadSHA: "e", CIOK: true, Talk: []gate.Talk{cr("a"), cr("b"), cr("c")}}
	failing, calls = false, nil
	for i := 0; i < 3; i++ {
		w.Round(context.Background())
	}
	if len(calls) != 1 {
		t.Errorf("after a push: %v, want one hand-over", calls)
	}
}

// After the tries on a head, cage review
// gives up on it once, where it is kept; it is not started on the head
// while that stands, and has its tries again once the user forgets it. A
// give-up that fails is tried again.
func TestGivingUpIsKeptOutside(t *testing.T) {
	f := &fakeReader{pulls: map[int]gate.PullRequest{1: {HeadSHA: "a", CIOK: true}}}
	launches, gaveUp, failing := 0, map[Target]bool{}, true
	w := &Watcher{GitHub: f, Repositories: []string{"o/r"}, Reviewer: reviewer, Log: quiet(),
		Launch: func(context.Context, Target) (bool, error) { launches++; return true, nil },
		GaveUp: func(_ context.Context, t Target) (bool, error) {
			return gaveUp[Target{Repo: t.Repo, N: t.N, Head: t.Head}], nil
		},
		GiveUp: func(_ context.Context, t Target) error {
			if failing {
				failing = false
				return errors.New("locked")
			}
			gaveUp[Target{Repo: t.Repo, N: t.N, Head: t.Head}] = true
			return nil
		}}
	for i := 0; i < 6; i++ {
		w.Round(context.Background())
	}
	if launches != 2 || len(gaveUp) != 1 {
		t.Fatalf("%d launches, gave up on %v", launches, gaveUp)
	}
	gaveUp = map[Target]bool{} // cage review retry
	for i := 0; i < 3; i++ {
		w.Round(context.Background())
	}
	if launches != 4 || len(gaveUp) != 1 {
		t.Errorf("after the retry: %d launches, gave up on %v", launches, gaveUp)
	}
}

// A head on which the reviewer cannot even be started (its worktree cannot
// be made, the fetch is refused) is waited out for a while, then given up
// on like a head left without a review: the user reads of it, and it does
// not fail in the log alone for ever. A start that works in between
// forgets the failures before it.
func TestRoundGivesUpOnAHeadThatNeverStarts(t *testing.T) {
	f := &fakeReader{pulls: map[int]gate.PullRequest{1: {HeadSHA: "a", CIOK: true}}}
	launches, gaveUp := 0, 0
	fail := true
	var mu sync.Mutex
	w := &Watcher{GitHub: f, Repositories: []string{"o/r"}, Reviewer: reviewer, Log: quiet(),
		Launch: func(context.Context, Target) (bool, error) {
			mu.Lock()
			defer mu.Unlock()
			launches++
			if fail {
				return false, errors.New("cannot check out")
			}
			return true, nil
		},
		GiveUp: func(context.Context, Target) error { gaveUp++; return nil },
	}
	round := func() {
		t.Helper()
		if err := w.Round(context.Background()); err != nil {
			t.Fatal(err)
		}
		w.Wait()
	}
	for i := 0; i < maxUnstarted-1; i++ {
		round()
	}
	// One start that works: the count of failures begins again.
	fail = false
	round()
	fail = true
	for i := 0; i < maxUnstarted-1; i++ {
		round()
	}
	if gaveUp != 0 {
		t.Fatalf("gave up after %d launches, with a start that worked in between", launches)
	}
	round()
	round() // the round after the last failure gives up
	if gaveUp != 1 {
		t.Errorf("gave up %d times after %d launches, want once", gaveUp, launches)
	}
}

// The target holds where the pull request stood when it was read: a verdict
// is posted only if it stands there still.
func TestTheTargetHoldsWhereThePullRequestStood(t *testing.T) {
	var got Target
	w := &Watcher{GitHub: &fakeReader{pulls: map[int]gate.PullRequest{1: {HeadSHA: "a", CIOK: true, Base: "main", BaseChanges: 1, HeadRewrites: 2}}},
		Repositories: []string{"o/r"}, Reviewer: reviewer, Log: quiet(),
		Launch: func(_ context.Context, t Target) (bool, error) { got = t; return true, nil }}
	if err := w.Round(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got.Head != "a" || got.Base != "main" || got.BaseChanges != 1 || got.HeadRewrites != 2 {
		t.Errorf("target = %+v", got)
	}
}

// Rounds that events start try a head once; the tries after that are the
// interval's, so that a failure of a few seconds does not use them up.
func TestEventsRoundsDoNotUseUpTheTries(t *testing.T) {
	f := &fakeReader{pulls: map[int]gate.PullRequest{
		1: {HeadSHA: "d", CIOK: true, Talk: []gate.Talk{cr("a"), cr("b"), cr("c")}}, // goes to the user
		2: {HeadSHA: "e", CIOK: true},
		3: {HeadSHA: "f", CIOK: true},
	}}
	var mu sync.Mutex
	calls := map[int]int{}
	count := func(n int) { mu.Lock(); calls[n]++; mu.Unlock() }
	w := &Watcher{GitHub: f, Repositories: []string{"o/r"}, Reviewer: reviewer, Log: quiet(), Parallel: func() int { return 2 },
		Launch: func(_ context.Context, t Target) (bool, error) {
			count(t.N)
			return t.N == 2, errors.New("failed") // 3 fails before the reviewer runs
		},
		HandOver: func(_ context.Context, t Target) error { count(t.N); return errors.New("502") }}
	round := func(interval bool, want int) {
		t.Helper()
		for range 3 {
			if err := w.round(context.Background(), interval); err != nil {
				t.Fatal(err)
			}
			w.Wait()
			if interval {
				break
			}
		}
		for n := 1; n <= 3; n++ {
			if calls[n] != want {
				t.Errorf("interval %v: %d tries of #%d, want %d", interval, calls[n], n, want)
			}
		}
	}
	round(false, 1)
	round(true, 2)
	round(false, 2)
}
