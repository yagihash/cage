package review

import (
	"context"
	"errors"
	"reflect"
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
		if got := ProgressOf(gate.PullRequest{Talk: c.talk}, reviewer, developer, user); !reflect.DeepEqual(got, c.want) {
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
	f := &fakeReader{pulls: map[int]gate.PullRequest{1: {HeadSHA: "d", Repo: "o/r", HeadRepo: "o/r", HeadRef: "cage/00001-keen-otter", CIOK: true, Talk: []gate.Talk{cr("a"), cr("b"), cr("c")}}}}
	handed, launched := 0, 0
	w := &Watcher{GitHub: f, Repositories: []string{"o/r"}, Reviewer: reviewer, User: "yagihash", Log: quiet(),
		HandOver: func(_ context.Context, tg Target) error {
			handed++
			// Where the head is, to name the task in the user's notice.
			if tg.HeadRepo != "o/r" || tg.Branch != "cage/00001-keen-otter" {
				t.Errorf("handed over %+v", tg)
			}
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
	// The timeline never shows the hand-over (a stale read).
	f := &fakeReader{pulls: map[int]gate.PullRequest{1: {HeadSHA: "d", CIOK: true, Talk: []gate.Talk{cr("a"), cr("b"), cr("c")}}}}
	handed := 0
	w := &Watcher{GitHub: f, Repositories: []string{"o/r"}, Reviewer: reviewer, User: "yagihash", Log: quiet(),
		HandOver: func(context.Context, Target) error { handed++; return nil },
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

func TestTheUserIsAskedAgainOncePerApprovedHead(t *testing.T) {
	const user = "yagihash"
	approved := gate.Talk{Login: reviewer, State: "APPROVED", CommitID: "b"}
	userCR := gate.Talk{Login: user, State: "CHANGES_REQUESTED", CommitID: "a"}
	for name, c := range map[string]struct {
		talk []gate.Talk
		want int
	}{
		"approved head, user's request on an older one": {[]gate.Talk{userCR, approved}, 1},
		"the user's request is on the head":             {[]gate.Talk{{Login: user, State: "CHANGES_REQUESTED", CommitID: "b"}, approved}, 0},
		"the reviewer requested changes":                {[]gate.Talk{userCR, {Login: reviewer, State: "CHANGES_REQUESTED", CommitID: "b"}}, 0},
		"the reviewer approved an older head":           {[]gate.Talk{userCR, {Login: reviewer, State: "APPROVED", CommitID: "a"}}, 0},
		"the user did not ask for changes":              {[]gate.Talk{{Login: user, State: "APPROVED", CommitID: "a"}, approved}, 0},
		"the user approved after":                       {[]gate.Talk{userCR, approved, {Login: user, State: "APPROVED", CommitID: "b"}}, 0},
		"nothing from the user":                         {[]gate.Talk{approved}, 0},
	} {
		pr := gate.PullRequest{State: gate.StateOpen, HeadSHA: "b", CIOK: true, Talk: c.talk}
		for _, tk := range c.talk { // what GitHub reports as reviews and as talk
			pr.Reviews = append(pr.Reviews, gate.Review{Login: tk.Login, State: tk.State, CommitID: tk.CommitID})
		}
		f := &fakeReader{pulls: map[int]gate.PullRequest{1: pr}}
		asked := 0
		w := &Watcher{GitHub: f, Repositories: []string{"o/r"}, Reviewer: reviewer, User: user, Log: quiet(),
			AskUser: func(context.Context, Target) error { asked++; return nil },
			Launch:  func(context.Context, Target) (bool, error) { return true, nil }}
		for i := 0; i < 3; i++ {
			w.Round(context.Background())
		}
		if asked != c.want {
			t.Errorf("%s: asked %d times, want %d", name, asked, c.want)
		}
	}
}

func TestTheUserIsNotAskedAgainWhenTheRequestNoLongerStandsOrCIFails(t *testing.T) {
	const user = "yagihash"
	base := func() gate.PullRequest {
		return gate.PullRequest{State: gate.StateOpen, HeadSHA: "b", CIOK: true,
			Reviews: []gate.Review{
				{Login: user, State: "CHANGES_REQUESTED", CommitID: "a", ID: 7},
				{Login: reviewer, State: "APPROVED", CommitID: "b"},
			}}
	}
	dismissed := base()
	dismissed.Reviews[0].State = "DISMISSED"
	dismissed.Dismissals = []gate.Dismissal{{Actor: user, ReviewID: 7}}
	red := base()
	red.CIOK = false
	draft := base()
	draft.Draft = true
	for name, pr := range map[string]gate.PullRequest{"dismissed": dismissed, "CI not passing": red, "draft": draft} {
		asked := 0
		w := &Watcher{GitHub: &fakeReader{pulls: map[int]gate.PullRequest{1: pr}}, Repositories: []string{"o/r"}, Reviewer: reviewer, User: user, Log: quiet(),
			AskUser: func(context.Context, Target) error { asked++; return nil },
			Launch:  func(context.Context, Target) (bool, error) { return true, nil }}
		w.Round(context.Background())
		if asked != 0 {
			t.Errorf("%s: asked %d times", name, asked)
		}
	}
	// Control: the same pull request, standing, is asked.
	asked := 0
	pr := base()
	f := &fakeReader{pulls: map[int]gate.PullRequest{1: pr}}
	w := &Watcher{GitHub: f, Repositories: []string{"o/r"}, Reviewer: reviewer, User: user, Log: quiet(),
		AskUser: func(context.Context, Target) error { asked++; return errors.New("422") },
		Launch:  func(context.Context, Target) (bool, error) { return true, nil }}
	for i := 0; i < 5; i++ {
		w.Round(context.Background())
	}
	if asked != 2 {
		t.Errorf("a failing ask was tried %d times, want 2", asked)
	}
	// A new head forgets the old one.
	pr.HeadSHA = "c"
	f.pulls[1] = pr
	w.Round(context.Background())
	if len(w.asked) != 0 {
		t.Errorf("remembers %v", w.asked)
	}
}
