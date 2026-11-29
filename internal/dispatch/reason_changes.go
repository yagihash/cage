package dispatch

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/yagihash/cage/internal/gate"
	"github.com/yagihash/cage/internal/review"
)

// Who the reviews are read for when ChangesRequested names none.
const (
	DefaultReviewer = "yagihash-cage-reviewer[bot]"
	DefaultUser     = "yagihash"
)

// ChangesRequested holds when the reviewer's latest review of the task's
// open pull request is CHANGES_REQUESTED on its current head commit. It is
// Fix: the developer fixes the blocking findings.
//
// It does not hold when the request is on an older commit (the developer
// has pushed since, and the reviewer reviews the new head), when the latest
// review approves, or when there is none. A dismissed review counts as no
// review. It is Waiting, not Fix, when the reviewer has handed the pull
// request to the user (ADR-031) and the user has not spoken since, or when
// the user's own change request stands: only the user can lift those.
type ChangesRequested struct {
	// Reviewer is the reviewer App's login; empty means DefaultReviewer.
	Reviewer string
	// User is the user's login; empty means DefaultUser.
	User string
}

func (ChangesRequested) Name() string { return "changes-requested" }

func (c ChangesRequested) Check(ctx context.Context, in Input) (*Finding, error) {
	if in.GitHub == nil {
		return nil, errors.New("no GitHub to read")
	}
	reviewer, user := c.Reviewer, c.User
	if reviewer == "" {
		reviewer = DefaultReviewer
	}
	if user == "" {
		user = DefaultUser
	}
	n, head, err := in.GitHub.OpenPullOfBranch(ctx, in.Repo, in.Branch)
	if err != nil || n == 0 {
		return nil, err
	}
	tl, err := in.GitHub.Timeline(ctx, in.Repo, n)
	if err != nil {
		return nil, err
	}
	// A dismissed review counts as no review.
	pr := gate.PullRequest{Number: n, HeadSHA: head}
	for _, t := range tl.Talk {
		if t.ReviewID != 0 && slices.ContainsFunc(tl.Dismissals, func(d gate.Dismissal) bool { return d.ReviewID == t.ReviewID }) {
			continue
		}
		pr.Talk = append(pr.Talk, t)
	}

	if userHolds(pr.Talk, user) {
		return &Finding{Reason: c.Name(), Kind: Waiting, Message: fmt.Sprintf("The user %s requested changes on pull request #%d. Only the user can lift that: it waits for the user's new review. Do nothing.", user, n)}, nil
	}
	if review.ProgressOf(pr, reviewer, user).WaitsForUser {
		return &Finding{Reason: c.Name(), Kind: Waiting, Message: fmt.Sprintf("The reviewer handed pull request #%d to the user (ADR-031) and the user has not answered. It waits for the user's comment or review. Do nothing.", n)}, nil
	}
	prev, ok := review.PreviousOf(pr, reviewer)
	if !ok || prev.State != "CHANGES_REQUESTED" || prev.CommitID != head {
		return nil, nil
	}

	var b strings.Builder
	fmt.Fprintf(&b, "The reviewer requested changes on pull request #%d, at head commit %s.\nThe review: %s\n", n, head, reviewURL(in.Repo, n, prev.ReviewID))
	if body := strings.TrimSpace(prev.Body); body != "" {
		fmt.Fprintf(&b, "\nReview:\n\n%s\n", body)
	}
	// The line comments are a help: the review body stands without them.
	if cs, err := in.GitHub.ReviewComments(ctx, in.Repo, n, prev.ReviewID); err == nil && len(cs) > 0 {
		b.WriteString("\nLine comments:\n")
		for _, lc := range cs {
			fmt.Fprintf(&b, "\n- %s:%d\n  %s\n", lc.Path, lc.Line, strings.ReplaceAll(strings.TrimSpace(lc.Body), "\n", "\n  "))
		}
	}
	sha := head
	if len(sha) > 7 {
		sha = sha[:7]
	}
	fmt.Fprintf(&b, "\nFix only the blocking findings (those that request changes); the `## Follow-ups` section is for later tasks. Reply to each thread with \"Fixed in <sha>\" (the SHA of your fix, not %s), push, and wait for CI.", sha)
	return &Finding{Reason: c.Name(), Kind: Fix, Pull: n, Head: head, Message: b.String()}, nil
}

// userHolds reports whether the user's latest review (a comment is none) is
// a change request. Dismissed reviews are already left out of talk.
func userHolds(talk []gate.Talk, user string) bool {
	state := ""
	for _, t := range talk {
		if strings.EqualFold(t.Login, user) && (t.State == "APPROVED" || t.State == "CHANGES_REQUESTED") {
			state = t.State
		}
	}
	return state == "CHANGES_REQUESTED"
}

func reviewURL(repo string, n int, id int64) string {
	return fmt.Sprintf("https://github.com/%s/pull/%d#pullrequestreview-%d", repo, n, id)
}
