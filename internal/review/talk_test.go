package review

import (
	"context"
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
