package dispatch

import (
	"fmt"
	"strings"

	"github.com/yagihash/cage/internal/gate"
	"github.com/yagihash/cage/internal/github"
	"github.com/yagihash/cage/internal/review"
	"github.com/yagihash/cage/internal/task"
)

// Mover is whose move a started task waits for.
type Mover string

const (
	// Developer: the developer is woken, with the one goal.
	Developer Mover = "developer"
	// CI: the CI check on the head has no result yet.
	CI Mover = "ci"
	// Reviewer: the head waits for the reviewer's verdict.
	Reviewer Mover = "reviewer"
	// User: the reviewer handed the pull request to the user, or the user's
	// change request is on an older commit; only the user lifts it.
	User Mover = "user"
	// Merge: the reviewer approved the head; the gate and the merge (or the
	// user's approval, which the gate asks for) are next.
	Merge Mover = "merge"
)

// Turn decides whose move a started task waits for, from its snapshot
// (ADR-20261201T004307Z-c7a5e86a). It lists only the others' turns, each
// while they can still act: whatever it does not list is the developer's,
// so that a state nobody thought of wakes the developer instead of
// stalling. why says what decided it, for the log.
//
// The others' turns need the head the developer ended as ready on: a head
// it has not (a push after it ended, the user's own push) is not passed by
// the gate, and waiting on it would stall.
func Turn(t task.Task, s Snapshot, reviewer, user string) (m Mover, why string) {
	switch {
	case s.Pull.Number == 0:
		return Developer, "no open pull request"
	case s.Pull.Draft:
		return Developer, "the pull request is a draft"
	case s.Pull.Head != t.ReadyHead:
		return Developer, "the developer has not ended as ready on the head"
	case s.Conflict:
		return Developer, "the pull request conflicts with " + s.Base
	case s.CI.State == github.CIPending:
		return CI, "CI has no result on the head yet"
	case s.CI.State == github.CIFailed:
		return Developer, "CI failed on the head"
	}
	pr := gate.PullRequest{Number: s.Pull.Number, HeadSHA: s.Pull.Head, Talk: s.Talk}
	userPrev, userOK := review.PreviousOf(pr, user)
	userAsks := userOK && userPrev.State == "CHANGES_REQUESTED"
	if userAsks && userPrev.CommitID == s.Pull.Head {
		return Developer, "the user requested changes on the head"
	}
	if review.ProgressOf(pr, reviewer, user).WaitsForUser {
		return User, "the reviewer handed the pull request to the user"
	}
	if userAsks {
		return User, "the user's change request is on an older commit: the user looks again"
	}
	prev, ok := review.PreviousOf(pr, reviewer)
	switch {
	case ok && prev.CommitID == s.Pull.Head && prev.State == "CHANGES_REQUESTED":
		return Developer, "the reviewer requested changes on the head"
	case ok && prev.CommitID == s.Pull.Head && prev.State == "APPROVED":
		return Merge, "the reviewer approved the head"
	}
	return Reviewer, "the head has no verdict of the reviewer yet"
}

// Goal is the one message that wakes a developer
// (ADR-20261201T004307Z-c7a5e86a): the goal, in every wake, so that it is
// not lost to a long session's compaction, and the facts cage read, which
// are not instructions. why is what made it the developer's turn.
func Goal(t task.Task, s Snapshot, why, repo, reviewer, user string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "You are woken for task %s: %s.\n\n", t.Name, why)
	b.WriteString("Check where the task stands, then end in one of two ways:\n" +
		"- ready: the pull request is ready for review (CI passed on your last push, and you ran gh pr ready);\n" +
		"- question: you cannot go on without the user; put the pull request back to draft, and ask.\n" +
		"How to get there is yours to decide. The facts below are what cage read; they may be out of date or incomplete, so check them.\n")
	var facts []string
	if s.Pull.Number == 0 {
		facts = append(facts, "The task's branch has no open pull request.")
	} else {
		facts = append(facts, fmt.Sprintf("Your pull request is #%d (https://github.com/%s/pull/%d), head %s.", s.Pull.Number, repo, s.Pull.Number, s.Pull.Head))
		if s.Pull.Draft {
			facts = append(facts, "It is a draft.")
		}
		if s.Conflict {
			facts = append(facts, "It conflicts with "+s.Base+".")
		}
		for _, f := range s.CI.Failures {
			line := "CI failed on the head:"
			if f.RunURL != "" {
				line += " " + f.RunURL
			}
			if f.RunID != 0 {
				line += fmt.Sprintf(" (gh run view %d --log-failed)", f.RunID)
			}
			if len(f.FailedJobs) > 0 {
				line += "; jobs: " + strings.Join(f.FailedJobs, ", ")
			}
			facts = append(facts, line+".")
		}
		pr := gate.PullRequest{Number: s.Pull.Number, HeadSHA: s.Pull.Head, Talk: s.Talk}
		for _, who := range []struct{ login, name string }{{reviewer, "The reviewer"}, {user, "The user"}} {
			if p, ok := review.PreviousOf(pr, who.login); ok && p.State == "CHANGES_REQUESTED" && p.CommitID == s.Pull.Head {
				facts = append(facts, fmt.Sprintf("%s requested changes on the head: %s", who.name, reviewURL(repo, s.Pull.Number, p.ReviewID)))
			}
		}
	}
	b.WriteString("\nFacts:\n")
	for _, f := range facts {
		b.WriteString("- " + f + "\n")
	}
	return b.String()
}
