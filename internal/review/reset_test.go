package review

import (
	"context"
	"testing"

	"github.com/yagihash/cage/internal/gate"
)

const theUser = "yagihash"

func review(id int64, state, head string) gate.Talk {
	return gate.Talk{Login: reviewer, State: state, CommitID: head, ReviewID: id, Body: "fix the loop"}
}

func dismissedBy(who string, id int64, was string) gate.Dismissal {
	return gate.Dismissal{Actor: who, ReviewID: id, WasState: was}
}

// The developer can change the base and dismiss reviews: neither resets the
// count of the reviewer's change requests.
func TestTheDeveloperCannotResetTheRounds(t *testing.T) {
	for name, c := range map[string]struct {
		pr   gate.PullRequest
		want int
	}{
		"made before the base was changed": {gate.PullRequest{Talk: []gate.Talk{review(1, "CHANGES_REQUESTED", ""), review(2, "CHANGES_REQUESTED", ""), review(3, "CHANGES_REQUESTED", "h")}}, 3},
		"dismissed by the developer": {gate.PullRequest{Talk: []gate.Talk{review(1, "DISMISSED", "h"), review(2, "DISMISSED", "h"), review(3, "CHANGES_REQUESTED", "h")},
			Dismissals: []gate.Dismissal{dismissedBy(developer, 1, "changes_requested"), dismissedBy(developer, 2, "changes_requested")}}, 3},
		"dismissed by the user": {gate.PullRequest{Talk: []gate.Talk{review(1, "DISMISSED", "a"), review(2, "CHANGES_REQUESTED", "b")},
			Dismissals: []gate.Dismissal{dismissedBy(theUser, 1, "changes_requested")}}, 1},
		"an Approve that a push dismissed": {gate.PullRequest{Talk: []gate.Talk{review(1, "DISMISSED", "a"), review(2, "CHANGES_REQUESTED", "b")},
			Dismissals: []gate.Dismissal{dismissedBy("github-actions[bot]", 1, "approved")}}, 1},
	} {
		if got := ProgressOf(c.pr, reviewer, developer, theUser).Rounds; got != c.want {
			t.Errorf("%s: %d rounds, want %d", name, got, c.want)
		}
	}
}

// A change request the developer dismissed is still what the next review
// starts from.
func TestADismissedChangeRequestIsStillThePrevious(t *testing.T) {
	pr := gate.PullRequest{Talk: []gate.Talk{review(1, "DISMISSED", "h")}}
	for who, want := range map[string]bool{developer: true, theUser: false} {
		pr.Dismissals = []gate.Dismissal{dismissedBy(who, 1, "changes_requested")}
		p, ok := previousFor(pr, reviewer, theUser)
		if ok != want || ok && (p.State != "CHANGES_REQUESTED" || p.ReviewID != 1 || p.CommitID != "h") {
			t.Errorf("dismissed by %s: %+v, %v; want %v", who, p, ok, want)
		}
	}
}

// Dismissing each change request gets the head reviewed again until the
// safety catch, not forever.
func TestDismissalsEndAtTheSafetyCatch(t *testing.T) {
	f := &fakeReader{pulls: map[int]gate.PullRequest{1: {HeadSHA: "h", CIOK: true}}}
	launched, handed, gaveUp := 0, 0, 0
	w := &Watcher{GitHub: f, Repositories: []string{"o/r"}, Reviewer: reviewer, Developer: developer, User: theUser, Log: quiet(),
		HandOver: func(_ context.Context, tg Target) error {
			handed++
			pr := f.pulls[1]
			pr.Talk = append(pr.Talk, gate.Talk{Login: reviewer, State: "COMMENTED", Body: AskUserMarker, ReviewID: 100})
			f.pulls[1] = pr
			return nil
		},
		GiveUp: func(context.Context, Target) error { gaveUp++; return nil },
		Launch: func(_ context.Context, tg Target) (bool, error) {
			// It starts from the request before it, dismissed or not.
			if tg.HasPrevious != (launched > 0) || tg.Previous.ReviewID != int64(launched) {
				t.Errorf("launch %d starts from %+v", launched+1, tg.Previous)
			}
			launched++
			id := int64(launched)
			pr := f.pulls[1]
			pr.Talk = append(pr.Talk, review(id, "DISMISSED", tg.Head))
			pr.Dismissals = append(pr.Dismissals, dismissedBy(developer, id, "changes_requested"))
			f.pulls[1] = pr
			return true, nil
		}}
	for i := 0; i < 8; i++ {
		w.Round(context.Background())
	}
	if launched != 3 || handed != 1 || gaveUp != 0 {
		t.Errorf("launched %d, handed %d, gave up %d; want 3, 1 and 0", launched, handed, gaveUp)
	}
}

// A run that posted a review is no try that left none: a head the user sends
// back to the reviewer is not given up on for it.
func TestARunThatPostedAReviewIsNoTry(t *testing.T) {
	f := &fakeReader{pulls: map[int]gate.PullRequest{1: {HeadSHA: "h", CIOK: true}}}
	launched, gaveUp := 0, 0
	posts := true
	w := &Watcher{GitHub: f, Repositories: []string{"o/r"}, Reviewer: reviewer, User: theUser, Log: quiet(),
		GiveUp: func(context.Context, Target) error { gaveUp++; return nil },
		Launch: func(context.Context, Target) (bool, error) {
			launched++
			if posts {
				pr := f.pulls[1]
				pr.Talk = append(pr.Talk, gate.Talk{Login: reviewer, State: "COMMENTED", Body: AskUserMarker}, gate.Talk{Login: theUser, Body: "go on"})
				f.pulls[1] = pr
			}
			return true, nil
		}}
	for i := 0; i < 4; i++ {
		w.Round(context.Background())
	}
	if launched != 4 || gaveUp != 0 {
		t.Fatalf("launched %d, gave up %d; want 4 and 0", launched, gaveUp)
	}
	// Runs that leave none still count.
	posts = false
	for i := 0; i < 3; i++ {
		w.Round(context.Background())
	}
	if launched != 6 || gaveUp != 1 {
		t.Errorf("launched %d, gave up %d; want 6 and 1", launched, gaveUp)
	}
}
