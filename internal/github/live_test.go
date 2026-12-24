package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/yagihash/cage/internal/gate"
	"github.com/yagihash/cage/internal/testenv"
)

// A review made before the base was changed is on no commit, as the gate
// reads it.
func TestTimelineForgetsTheCommitOfReviewsBeforeABaseChange(t *testing.T) {
	testenv.NeedsPorts(t)
	for _, event := range []string{"base_ref_changed", "automatic_base_change_succeeded"} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			json.NewEncoder(w).Encode([]map[string]any{
				{"event": "reviewed", "id": 1, "user": map[string]any{"login": "rev[bot]"}, "state": "approved", "commit_id": "h"},
				{"event": event},
				{"event": "reviewed", "id": 2, "user": map[string]any{"login": "rev[bot]"}, "state": "changes_requested", "commit_id": "h"},
			})
		}))
		tl, err := newClient(srv.URL, srv.Client()).Timeline(context.Background(), "o/r", 7)
		srv.Close()
		if err != nil {
			t.Fatal(err)
		}
		if len(tl.Talk) != 2 || tl.Talk[0].CommitID != "" || tl.Talk[1].CommitID != "h" {
			t.Errorf("%s: %+v", event, tl.Talk)
		}
	}
}

// Live says of the user's request for changes what the gate says of it.
func TestLiveKeepsTheRequestsTheGateKeeps(t *testing.T) {
	const user, dev, rev = "usr", "dev[bot]", "rev[bot]"
	by := func(login, state string, id int64) gate.Talk {
		return gate.Talk{Login: login, State: state, CommitID: "h", ReviewID: id}
	}
	for name, c := range map[string]struct {
		talk       []gate.Talk
		dismissals []gate.Dismissal
		holds      bool
	}{
		"standing":                 {[]gate.Talk{by(user, "CHANGES_REQUESTED", 1)}, nil, true},
		"dismissed by the user":    {[]gate.Talk{by(user, "DISMISSED", 1)}, []gate.Dismissal{{Actor: user, ReviewID: 1, WasState: "changes_requested"}}, false},
		"dismissed by an agent":    {[]gate.Talk{by(user, "DISMISSED", 1)}, []gate.Dismissal{{Actor: dev, ReviewID: 1, WasState: "changes_requested"}}, true},
		"dismissed by nobody told": {[]gate.Talk{by(user, "DISMISSED", 1)}, []gate.Dismissal{{Actor: dev, ReviewID: 1}}, true},
		"approved after it":        {[]gate.Talk{by(user, "DISMISSED", 1), by(user, "APPROVED", 2)}, []gate.Dismissal{{Actor: dev, ReviewID: 1, WasState: "changes_requested"}}, false},
		"an approve a push dismissed, after a request": {[]gate.Talk{by(user, "CHANGES_REQUESTED", 1), by(user, "DISMISSED", 2)},
			[]gate.Dismissal{{Actor: "github-actions[bot]", ReviewID: 2, WasState: "approved"}}, false},
	} {
		live := Timeline{Talk: c.talk, Dismissals: c.dismissals}.Live()
		last := ""
		for _, x := range live {
			if x.State == "APPROVED" || x.State == "CHANGES_REQUESTED" {
				last = x.State
			}
		}
		var reviews []gate.Review
		for _, x := range c.talk {
			reviews = append(reviews, gate.Review{Login: x.Login, State: x.State, CommitID: x.CommitID, ID: x.ReviewID})
		}
		if got, gates := last == "CHANGES_REQUESTED", gate.UserHolds(reviews, c.dismissals, user); got != c.holds || gates != c.holds {
			t.Errorf("%s: holds %v here and %v in the gate, want %v", name, got, gates, c.holds)
		}
	}
	// The reviewer's dismissed review is none: the head is reviewed again.
	tl := Timeline{Talk: []gate.Talk{by(rev, "DISMISSED", 1), by(rev, "CHANGES_REQUESTED", 2)}, Dismissals: []gate.Dismissal{{Actor: dev, ReviewID: 1}, {Actor: user, ReviewID: 2}}}
	if live := tl.Live(); len(live) != 0 {
		t.Errorf("the reviewer's dismissed reviews: %+v", live)
	}
}
