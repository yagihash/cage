package review

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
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
	return f.pulls[n], nil
}

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func TestWaits(t *testing.T) {
	ready := gate.PullRequest{HeadSHA: "h", CIOK: true}
	for name, c := range map[string]struct {
		pr   gate.PullRequest
		want bool
	}{
		"ready":                    {ready, true},
		"a draft":                  {gate.PullRequest{HeadSHA: "h", CIOK: true, Draft: true}, false},
		"CI not passed":            {gate.PullRequest{HeadSHA: "h"}, false},
		"approved":                 {gate.PullRequest{HeadSHA: "h", CIOK: true, Reviews: []gate.Review{{Login: reviewer, State: "APPROVED", CommitID: "h"}}}, false},
		"changes requested":        {gate.PullRequest{HeadSHA: "h", CIOK: true, Reviews: []gate.Review{{Login: reviewer, State: "CHANGES_REQUESTED", CommitID: "h"}}}, false},
		"only commented":           {gate.PullRequest{HeadSHA: "h", CIOK: true, Reviews: []gate.Review{{Login: reviewer, State: "COMMENTED", CommitID: "h"}}}, true},
		"dismissed":                {gate.PullRequest{HeadSHA: "h", CIOK: true, Reviews: []gate.Review{{Login: reviewer, State: "DISMISSED", CommitID: "h"}}}, true},
		"reviewed an older head":   {gate.PullRequest{HeadSHA: "h", CIOK: true, Reviews: []gate.Review{{Login: reviewer, State: "APPROVED", CommitID: "old"}}}, true},
		"reviewed by someone else": {gate.PullRequest{HeadSHA: "h", CIOK: true, Reviews: []gate.Review{{Login: "yagihash", State: "APPROVED", CommitID: "h"}}}, true},
	} {
		if got := Waits(c.pr, reviewer); got != c.want {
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
	good := "github: {repositories: [o/r], issuer: https://example.com/i}\nreviewer: r[bot]\nuser: u\nagent: agent-review.yaml\nprompt: prompts/reviewer.md\nlog_dir: logs\n"
	os.WriteFile(p, []byte(good), 0o600)
	c, err := LoadConfig(p)
	if err != nil {
		t.Fatal(err)
	}
	if c.Role != "review" || c.TokenPolicy != "cage-reviewer" || c.TimeoutDuration().Minutes() != 30 || c.IntervalDuration().Seconds() != 60 || c.Agent != filepath.Join(dir, "agent-review.yaml") {
		t.Errorf("config = %+v", c)
	}
	if task := c.Task(Target{Repo: "o/r", N: 7, Head: "abc"}); !strings.Contains(task, "pull request 7 of o/r") || !strings.Contains(task, "abc") || !strings.Contains(task, "login is u") {
		t.Errorf("task = %q", task)
	}
	for name, body := range map[string]string{
		"no agent":        strings.Replace(good, "agent: agent-review.yaml\n", "", 1),
		"a person":        strings.Replace(good, "reviewer: r[bot]", "reviewer: r", 1),
		"a bot user":      strings.Replace(good, "user: u", "user: u[bot]", 1),
		"too short":       good + "timeout: 10s\n",
		"unknown field":   good + "merge: yes\n",
		"no repositories": strings.Replace(good, "repositories: [o/r], ", "", 1),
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

func TestRounds(t *testing.T) {
	cr := func(head string) gate.Review {
		return gate.Review{Login: reviewer, State: "CHANGES_REQUESTED", CommitID: head}
	}
	for name, c := range map[string]struct {
		reviews []gate.Review
		want    int
	}{
		"none":                                   {nil, 0},
		"reset by an Approve":                    {[]gate.Review{cr("a"), cr("b"), {Login: reviewer, State: "APPROVED", CommitID: "c"}, cr("d")}, 1},
		"dismissed ones neither count nor reset": {[]gate.Review{cr("a"), {Login: reviewer, State: "DISMISSED", CommitID: "b"}, cr("c")}, 2},
		"the login in another case":              {[]gate.Review{cr("a"), {Login: "Yagihash-Cage-Reviewer[bot]", State: "CHANGES_REQUESTED", CommitID: "b"}}, 2},
		"three heads":                            {[]gate.Review{cr("a"), cr("b"), cr("c")}, 3},
		"twice on one head":                      {[]gate.Review{cr("a"), cr("a"), cr("b")}, 2},
		"since the last audit":                   {[]gate.Review{cr("a"), cr("b"), cr("c"), {Login: reviewer, State: "COMMENTED", CommitID: "c", Audit: true}, cr("d")}, 1},
		"someone else's":                         {[]gate.Review{cr("a"), {Login: "yagihash", State: "CHANGES_REQUESTED", CommitID: "b"}}, 1},
		"a plain comment is no reset":            {[]gate.Review{cr("a"), {Login: reviewer, State: "COMMENTED", CommitID: "a"}, cr("b")}, 2},
	} {
		if got := Rounds(gate.PullRequest{Reviews: c.reviews}, reviewer); got != c.want {
			t.Errorf("%s: %d, want %d", name, got, c.want)
		}
	}
}

func TestTheAuditorAfterThreeRounds(t *testing.T) {
	cr := func(head string) gate.Review {
		return gate.Review{Login: reviewer, State: "CHANGES_REQUESTED", CommitID: head}
	}
	f := &fakeReader{pulls: map[int]gate.PullRequest{
		1: {HeadSHA: "d", CIOK: true, Reviews: []gate.Review{cr("a"), cr("b"), cr("c")}},
		2: {HeadSHA: "c", CIOK: true, Reviews: []gate.Review{cr("a"), cr("b")}},
	}}
	var got []Target
	w := &Watcher{GitHub: f, Repositories: []string{"o/r"}, Reviewer: reviewer, Log: quiet(),
		Mark:   func(context.Context, Target) error { return nil },
		Launch: func(_ context.Context, t Target) (bool, error) { got = append(got, t); return true, nil }}
	w.Round(context.Background())
	if len(got) != 2 || !got[0].Audit || got[1].Audit {
		t.Errorf("launched %v", got)
	}
	// Once the auditor has decided, the user decides: no agent is started
	// on the pull request again, even after a push.
	f.pulls[1] = gate.PullRequest{HeadSHA: "e", CIOK: true, Reviews: []gate.Review{cr("a"), cr("b"), cr("c"), {Login: reviewer, State: "COMMENTED", CommitID: "d", Audit: true}}}
	got = nil
	w.Round(context.Background())
	if len(got) != 1 || got[0].N != 2 {
		t.Errorf("after the audit: %v", got)
	}
}

func TestTheAuditorRunsOnceAfterTheMark(t *testing.T) {
	cr := func(head string) gate.Review {
		return gate.Review{Login: reviewer, State: "CHANGES_REQUESTED", CommitID: head}
	}
	f := &fakeReader{pulls: map[int]gate.PullRequest{1: {HeadSHA: "d", CIOK: true, Reviews: []gate.Review{cr("a"), cr("b"), cr("c")}}}}
	var marked, launched int
	w := &Watcher{GitHub: f, Repositories: []string{"o/r"}, Reviewer: reviewer, Log: quiet(),
		Mark: func(_ context.Context, t Target) error {
			marked++
			// What GitHub then shows: the marker, from the reviewer's App.
			pr := f.pulls[1]
			pr.Reviews = append(pr.Reviews, gate.Review{Login: reviewer, State: "COMMENTED", CommitID: t.Head, Audit: true})
			f.pulls[1] = pr
			return nil
		},
		Launch: func(_ context.Context, tg Target) (bool, error) {
			if !tg.Audit {
				t.Errorf("the reviewer was started: %v", tg)
			}
			launched++
			return true, errors.New("the auditor posted nothing")
		}}
	for i := 0; i < 4; i++ {
		w.Round(context.Background())
	}
	if marked != 1 || launched != 1 {
		t.Errorf("marked %d, launched %d; want 1 and 1", marked, launched)
	}
}

func TestNoAuditorWithoutTheMark(t *testing.T) {
	cr := func(head string) gate.Review {
		return gate.Review{Login: reviewer, State: "CHANGES_REQUESTED", CommitID: head}
	}
	f := &fakeReader{pulls: map[int]gate.PullRequest{1: {HeadSHA: "d", CIOK: true, Reviews: []gate.Review{cr("a"), cr("b"), cr("c")}}}}
	w := &Watcher{GitHub: f, Repositories: []string{"o/r"}, Reviewer: reviewer, Log: quiet(),
		Mark:   func(context.Context, Target) error { return errors.New("403") },
		Launch: func(_ context.Context, tg Target) (bool, error) { t.Errorf("launched %v", tg); return true, nil }}
	w.Round(context.Background())
}

// From the reviewer agent's review of #62: a failed review request after
// the marker stopped the auditor for good, and on the user's own pull
// requests it always failed.
func TestAFailedRequestAfterTheMarkerStillRunsTheAuditor(t *testing.T) {
	cr := func(head string) gate.Review {
		return gate.Review{Login: reviewer, State: "CHANGES_REQUESTED", CommitID: head}
	}
	for _, author := range []string{"yagihash-cage-developer[bot]", "yagihash"} {
		f := &fakeReader{pulls: map[int]gate.PullRequest{1: {HeadSHA: "d", CIOK: true, Author: author, Reviews: []gate.Review{cr("a"), cr("b"), cr("c")}}}}
		audits, asked := 0, 0
		w := &Watcher{GitHub: f, Repositories: []string{"o/r"}, Reviewer: reviewer, User: "yagihash", Log: quiet(),
			Mark: func(_ context.Context, tg Target) error {
				pr := f.pulls[1]
				pr.Reviews = append(pr.Reviews, gate.Review{Login: reviewer, State: "COMMENTED", CommitID: tg.Head, Audit: true})
				f.pulls[1] = pr
				return nil
			},
			Ask: func(context.Context, Target) error {
				asked++
				return errors.New("422 Review cannot be requested from pull request author")
			},
			Launch: func(_ context.Context, tg Target) (bool, error) {
				if tg.Audit {
					audits++
				}
				return true, nil
			}}
		for i := 0; i < 3; i++ {
			w.Round(context.Background())
		}
		wantAsked := 1
		if author == "yagihash" {
			wantAsked = 0
		}
		if audits != 1 || asked != wantAsked {
			t.Errorf("author %s: the auditor ran %d times, the user was asked %d times", author, audits, asked)
		}
	}
}
