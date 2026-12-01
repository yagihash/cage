package github

import (
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/yagihash/cage/internal/gate"
)

// Timeline is the reviews, comments and dismissals in a pull request's
// timeline, as PullRequest reads them, without the files and CI.
type Timeline struct {
	// Talk is the reviews and comments, in order.
	Talk       []gate.Talk
	Dismissals []gate.Dismissal
}

// Timeline reads the reviews, comments and dismissals of pull request n of
// repo. It is the small read for a caller that needs no more than what was
// said (the dispatcher's changes-requested reason).
func (g *Client) Timeline(ctx context.Context, repo string, n int) (Timeline, error) {
	events, err := gate.List[struct {
		Event           string `json:"event"`
		Actor           user   `json:"actor"`
		DismissedReview struct {
			ReviewID int64  `json:"review_id"`
			State    string `json:"state"`
		} `json:"dismissed_review"`
		ID       int64  `json:"id"`
		User     user   `json:"user"`
		State    string `json:"state"`
		CommitID string `json:"commit_id"`
		Body     string `json:"body"`
	}](ctx, g.GitHub, repo, "/repos/"+repo+"/issues/"+strconv.Itoa(n)+"/timeline")
	if err != nil {
		return Timeline{}, err
	}
	var t Timeline
	for _, e := range events {
		switch e.Event {
		case "review_dismissed":
			t.Dismissals = append(t.Dismissals, gate.Dismissal{Actor: e.Actor.Login, ReviewID: e.DismissedReview.ReviewID, WasState: e.DismissedReview.State})
		case "reviewed":
			if !strings.EqualFold(e.State, "pending") {
				t.Talk = append(t.Talk, gate.Talk{Login: e.User.Login, State: strings.ToUpper(e.State), CommitID: e.CommitID, Body: e.Body, ReviewID: e.ID})
			}
		case "commented":
			t.Talk = append(t.Talk, gate.Talk{Login: e.Actor.Login, Body: e.Body})
		}
	}
	return t, nil
}

// Live is the reviews and comments without the dismissed reviews: a
// dismissed review counts as none.
func (t Timeline) Live() []gate.Talk {
	var out []gate.Talk
	for _, x := range t.Talk {
		if x.ReviewID != 0 && slices.ContainsFunc(t.Dismissals, func(d gate.Dismissal) bool { return d.ReviewID == x.ReviewID }) {
			continue
		}
		out = append(out, x)
	}
	return out
}

type user struct {
	Login string `json:"login"`
}
