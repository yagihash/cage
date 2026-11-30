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

// ChangesRequested holds when the reviewer's or the user's latest review of
// the task's open pull request is CHANGES_REQUESTED on its current head
// commit. It is Fix: the developer fixes what was asked; when both asked,
// one message has both, each under its own heading. It is one reason for
// both, not two: the wakes are one fix loop, and counting them together
// stops the loop when the two parties between them are never satisfied.
//
// It does not hold when the request is on an older commit (the developer
// has pushed since, and the reviewer reviews the new head), when the latest
// review approves, or when there is none. A dismissed review counts as no
// review. It is Waiting, not Fix, when the user's change request is on an
// older commit (the developer has pushed; the user will look again): only the
// user can lift it.
//
// It is Mended when each party who has reviewed has approved in their latest
// review (the reviewer, or the user for the user's own), or when a change
// request of theirs was dismissed, so that no change request stands: the
// count of wakes is one for both, so it starts again then. It is Mended too
// when the reviewer has handed the pull request to the user (ADR-031), the
// user has not spoken since and has no change request standing: nobody is
// woken, and the user's answer starts the reviewer's rounds again, so the
// count of wakes starts again with them. Otherwise a "go on" from the user would reach
// MaxWakes a round or two later. A new head the reviewer has not looked at
// yet is only absent.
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
	// A dismissed review counts as no review. A change request of the
	// reviewer's or the user's that was dismissed has been dealt with, which
	// mends the reason when nothing else stands.
	pr := gate.PullRequest{Number: n, HeadSHA: head}
	dismissedAsk := false
	for _, t := range tl.Talk {
		if t.ReviewID != 0 && slices.ContainsFunc(tl.Dismissals, func(d gate.Dismissal) bool { return d.ReviewID == t.ReviewID }) {
			if (t.Login == reviewer || t.Login == user) && strings.EqualFold(t.State, "CHANGES_REQUESTED") {
				dismissedAsk = true
			}
			continue
		}
		pr.Talk = append(pr.Talk, t)
	}

	// The user's latest review (a comment is none), and the reviewer's.
	var asks []ask
	userPrev, userOK := review.PreviousOf(pr, user)
	userHolds := userOK && userPrev.State == "CHANGES_REQUESTED"
	if userHolds && userPrev.CommitID == head {
		asks = append(asks, ask{"The user's review", userPrev})
	}
	if len(asks) == 0 && !userHolds && review.ProgressOf(pr, reviewer, user).WaitsForUser {
		// Handed to the user: nobody is woken, and the count starts again
		// with the reviewer's rounds once the user answers. A change request
		// of the user's that still stands is not mended (below: Waiting).
		return &Finding{Kind: Mended}, nil
	}
	if prev, ok := review.PreviousOf(pr, reviewer); ok && prev.State == "CHANGES_REQUESTED" && prev.CommitID == head &&
		(len(asks) > 0 || !review.ProgressOf(pr, reviewer, user).WaitsForUser) {
		asks = append([]ask{{"The reviewer's review", prev}}, asks...)
	}
	if len(asks) == 0 {
		if userHolds {
			// The developer has pushed since: the gate still waits for the
			// user's approval, but there is nothing to fix until they look.
			return &Finding{Reason: c.Name(), Kind: Waiting, Message: fmt.Sprintf("The user %s requested changes on pull request #%d, on an older commit than its head. The user will look again; it waits for the user's new review. Do nothing.", user, n)}, nil
		}
		// Mended is an approval, or a dismissed change request, with no
		// change request standing; no review yet on the new head is only
		// absent. (userHolds is false here: it returned above.)
		reviewerPrev, reviewerOK := review.PreviousOf(pr, reviewer)
		approved := (userOK || reviewerOK) && (!reviewerOK || reviewerPrev.State == "APPROVED") &&
			(!userOK || userPrev.State == "APPROVED")
		reviewerStands := reviewerOK && reviewerPrev.State == "CHANGES_REQUESTED"
		if approved || (dismissedAsk && !reviewerStands) {
			return &Finding{Kind: Mended}, nil
		}
		return nil, nil
	}

	var b strings.Builder
	fmt.Fprintf(&b, "Changes were requested on pull request #%d, at head commit %s.\n", n, head)
	for _, a := range asks {
		fmt.Fprintf(&b, "\n## %s\n\n%s\n", a.heading, reviewURL(in.Repo, n, a.prev.ReviewID))
		if body := strings.TrimSpace(a.prev.Body); body != "" {
			fmt.Fprintf(&b, "\nReview:\n\n%s\n", body)
		}
		// The line comments are a help: the review body stands without them.
		if cs, err := in.GitHub.ReviewComments(ctx, in.Repo, n, a.prev.ReviewID); err == nil && len(cs) > 0 {
			b.WriteString("\nLine comments:\n")
			for _, lc := range cs {
				fmt.Fprintf(&b, "\n- %s:%d\n  %s\n", lc.Path, lc.Line, strings.ReplaceAll(strings.TrimSpace(lc.Body), "\n", "\n  "))
			}
		}
	}
	if userHolds && userPrev.CommitID != head {
		fmt.Fprintf(&b, "\nThe user's earlier change request (on an older commit) is not for you to fix now: the user will look again.\n")
	}
	sha := head
	if len(sha) > 7 {
		sha = sha[:7]
	}
	fmt.Fprintf(&b, "\nFix what is asked: the reviewer's blocking findings (those that request changes; the `## Follow-ups` section is for later tasks) and everything the user asked for. Reply to each of the reviewer's and the user's threads with \"Fixed in <sha>\" (the SHA of your fix, not %s), push, and wait for CI.", sha)
	return &Finding{Reason: c.Name(), Kind: Fix, Pull: n, Head: head, Message: b.String()}, nil
}

// ask is one party's change request to be fixed.
type ask struct {
	heading string
	prev    review.Previous
}

func reviewURL(repo string, n int, id int64) string {
	return fmt.Sprintf("https://github.com/%s/pull/%d#pullrequestreview-%d", repo, n, id)
}
