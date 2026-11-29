package review

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/yagihash/cage/internal/gate"
)

func cr(head string) gate.Talk {
	return gate.Talk{Login: reviewer, State: "CHANGES_REQUESTED", CommitID: head}
}

func TestProgressOf(t *testing.T) {
	const user = "yagihash"
	for name, c := range map[string]struct {
		talk []gate.Talk
		want Progress
	}{
		"nothing":                                   {nil, Progress{}},
		"three heads":                               {[]gate.Talk{cr("a"), cr("b"), cr("c")}, Progress{Rounds: 3}},
		"twice on one head":                         {[]gate.Talk{cr("a"), cr("a")}, Progress{Rounds: 1}},
		"reset by an Approve":                       {[]gate.Talk{cr("a"), {Login: reviewer, State: "APPROVED", CommitID: "b"}, cr("c")}, Progress{Rounds: 1}},
		"reset by the user's comment":               {[]gate.Talk{cr("a"), cr("b"), {Login: user, Body: "go on with X"}, cr("c")}, Progress{Rounds: 1}},
		"reset by the user's review":                {[]gate.Talk{cr("a"), {Login: user, State: "COMMENTED"}, cr("b")}, Progress{Rounds: 1}},
		"a dismissed one neither counts nor resets": {[]gate.Talk{cr("a"), {Login: reviewer, State: "DISMISSED", CommitID: "b"}, cr("c")}, Progress{Rounds: 2}},
		"handed to the user":                        {[]gate.Talk{cr("a"), {Login: reviewer, State: "COMMENTED", Body: AskUserMarker + "\nwhy"}}, Progress{Rounds: 1, WaitsForUser: true}},
		"and the user spoke":                        {[]gate.Talk{cr("a"), {Login: reviewer, State: "COMMENTED", Body: AskUserMarker}, {Login: "YAGIHASH", Body: "ok"}}, Progress{}},
		"someone else's marker":                     {[]gate.Talk{{Login: "yagihash-cage-developer[bot]", Body: AskUserMarker}}, Progress{}},
	} {
		if got := ProgressOf(gate.PullRequest{Talk: c.talk}, reviewer, user); got != c.want {
			t.Errorf("%s: %+v, want %+v", name, got, c.want)
		}
	}
}

func TestFollowUps(t *testing.T) {
	body := "Approved.\n\n## Follow-ups\n" + FollowUpsMarker + "\n- [ ] gitcheck: follow links into .git\n- case variants of .git paths\n\nnot an item\n## Checked\n- go test\n"
	if got, want := FollowUps(body), []string{"gitcheck: follow links into .git", "case variants of .git paths"}; !slices.Equal(got, want) {
		t.Errorf("FollowUps = %q, want %q", got, want)
	}
	if got := FollowUps("## Follow-ups\n" + FollowUpsMarker + "\n(none)\n## Checked\n- go test\n"); got != nil {
		t.Errorf("an empty list took another section's items: %q", got)
	}
	if got := FollowUps("- no marker\n"); got != nil {
		t.Errorf("without the marker: %q", got)
	}
}

func TestTheSafetyCatchHandsOverAndWaits(t *testing.T) {
	f := &fakeReader{pulls: map[int]gate.PullRequest{1: {HeadSHA: "d", CIOK: true, Talk: []gate.Talk{cr("a"), cr("b"), cr("c")}}}}
	handed, launched := 0, 0
	w := &Watcher{GitHub: f, Repositories: []string{"o/r"}, Reviewer: reviewer, User: "yagihash", Log: quiet(),
		HandOver: func(_ context.Context, tg Target) error {
			handed++
			pr := f.pulls[1]
			pr.Talk = append(pr.Talk, gate.Talk{Login: reviewer, State: "COMMENTED", CommitID: tg.Head, Body: AskUserMarker})
			f.pulls[1] = pr
			return nil
		},
		Launch: func(context.Context, Target) (bool, error) { launched++; return true, nil }}
	for i := 0; i < 3; i++ {
		w.Round(context.Background())
	}
	if handed != 1 || launched != 0 {
		t.Fatalf("handed %d, launched %d; want 1 and 0", handed, launched)
	}
	// The user's word starts the reviewer again.
	pr := f.pulls[1]
	pr.Talk = append(pr.Talk, gate.Talk{Login: "yagihash", Body: "keep the scope to X"})
	f.pulls[1] = pr
	w.Round(context.Background())
	if launched != 1 {
		t.Errorf("after the user's comment: launched %d", launched)
	}
}

func TestLatestFollowUps(t *testing.T) {
	list := func(items ...string) string {
		b := "## Follow-ups\n" + FollowUpsMarker + "\n"
		for _, i := range items {
			b += "- " + i + "\n"
		}
		return b
	}
	pr := gate.PullRequest{Talk: []gate.Talk{
		{Login: reviewer, State: "CHANGES_REQUESTED", Body: list("a", "b")},
		{Login: "yagihash-cage-developer[bot]", Body: list("x")},
		{Login: reviewer, State: "APPROVED", Body: list("a")},
		{Login: reviewer, State: "COMMENTED", Body: "Fixed in abc"},
	}}
	if got := LatestFollowUps(pr, reviewer); !slices.Equal(got, []string{"a"}) {
		t.Errorf("LatestFollowUps = %q", got)
	}
}

func TestPreviousOf(t *testing.T) {
	pr := gate.PullRequest{Talk: []gate.Talk{
		{Login: reviewer, State: "CHANGES_REQUESTED", CommitID: "a", ReviewID: 1, Body: "x"},
		{Login: reviewer, State: "COMMENTED", CommitID: "b", ReviewID: 2},
		{Login: "yagihash", State: "APPROVED", CommitID: "b", ReviewID: 3},
		{Login: reviewer, State: "DISMISSED", CommitID: "b", ReviewID: 4},
	}}
	if p, ok := PreviousOf(pr, reviewer); !ok || p != (Previous{CommitID: "a", State: "CHANGES_REQUESTED", ReviewID: 1, Body: "x"}) {
		t.Errorf("PreviousOf = %+v, %v", p, ok)
	}
	if _, ok := PreviousOf(gate.PullRequest{}, reviewer); ok {
		t.Error("a pull request with no verdict has a previous one")
	}
}

func TestTheLaunchGetsThePreviousVerdict(t *testing.T) {
	f := &fakeReader{pulls: map[int]gate.PullRequest{1: {HeadSHA: "b", CIOK: true, Talk: []gate.Talk{{Login: reviewer, State: "CHANGES_REQUESTED", CommitID: "a", ReviewID: 9}}}}}
	var got []Target
	w := &Watcher{GitHub: f, Repositories: []string{"o/r"}, Reviewer: reviewer, Log: quiet(),
		Launch: func(_ context.Context, tg Target) (bool, error) { got = append(got, tg); return true, nil }}
	for i := 0; i < 3; i++ {
		w.Round(context.Background())
	}
	if len(got) != 2 || !got[0].HasPrevious || got[0].Previous.CommitID != "a" || got[0].Previous.ReviewID != 9 {
		t.Errorf("launches = %+v; want 2 (the tries), with the previous verdict on a", got)
	}
}

func TestFollowUpsListStyles(t *testing.T) {
	body := FollowUpsMarker + "\n* star\n+ plus\n1. one\n2) two\n- [ ] box\n10.no space\n- after\n"
	if got, want := FollowUps(body), []string{"star", "plus", "one", "two", "box"}; !slices.Equal(got, want) {
		t.Errorf("FollowUps = %q, want %q", got, want)
	}
}

func TestFollowUpsContinueOnIndentedLines(t *testing.T) {
	body := FollowUpsMarker + "\n- first, which is long\n  and wraps\n\t onto a third line\n- [ ] second\n- third\n  wraps too\nnot indented: the end\n- lost\n"
	want := []string{"first, which is long and wraps onto a third line", "second", "third wraps too"}
	if got := FollowUps(body); !slices.Equal(got, want) {
		t.Errorf("FollowUps = %q, want %q", got, want)
	}
	// An indented line before any item belongs to nothing.
	if got := FollowUps(FollowUpsMarker + "\n  (none)\n- x\n"); got != nil {
		t.Errorf("FollowUps = %q, want none", got)
	}
}

func TestTheSafetyCatchHandsOverOncePerHead(t *testing.T) {
	// The timeline never shows the hand-over (a stale read), and the first
	// one fails.
	f := &fakeReader{pulls: map[int]gate.PullRequest{1: {HeadSHA: "d", CIOK: true, Talk: []gate.Talk{cr("a"), cr("b"), cr("c")}}}}
	handed := 0
	w := &Watcher{GitHub: f, Repositories: []string{"o/r"}, Reviewer: reviewer, User: "yagihash", Log: quiet(),
		HandOver: func(context.Context, Target) error { handed++; return errors.New("502") },
		Launch:   func(context.Context, Target) (bool, error) { return true, nil }}
	for i := 0; i < 3; i++ {
		w.Round(context.Background())
	}
	if handed != 1 {
		t.Fatalf("handed over %d times on one head", handed)
	}
	// A new head is handed over again; the old one is forgotten.
	pr := f.pulls[1]
	pr.HeadSHA = "e"
	f.pulls[1] = pr
	w.Round(context.Background())
	w.Round(context.Background())
	if handed != 2 || len(w.handed) != 1 {
		t.Errorf("handed %d times, remembers %v", handed, w.handed)
	}
}
