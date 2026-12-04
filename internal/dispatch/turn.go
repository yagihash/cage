package dispatch

import (
	"fmt"
	"strings"

	"github.com/yagihash/cage/internal/agent"
	"github.com/yagihash/cage/internal/gate"
	"github.com/yagihash/cage/internal/github"
	"github.com/yagihash/cage/internal/review"
	"github.com/yagihash/cage/internal/state"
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
	// Stuck: cage review gave up on the head; the task is review_stuck
	// until the user's cage task retry, or a new push
	// (ADR-059).
	Stuck Mover = "review-stuck"
	// Merge: the reviewer approved the head; the gate and the merge (or the
	// user's approval, which the gate asks for) are next.
	Merge Mover = "merge"
	// Done: the task's pull request has merged or closed; the round's sync
	// ends the task.
	Done Mover = "done"
)

// Turn decides whose move a started task waits for, from its snapshot
// (ADR-057). It lists only the others' turns, each
// while they can still act: whatever it does not list is the developer's,
// so that a state nobody thought of wakes the developer instead of
// stalling. why says what decided it, for the log.
//
// The others' turns need the head the developer ended as ready on: a head
// it has not (a push after it ended, the user's own push) is not passed by
// the gate, and waiting on it would stall.
func Turn(t state.Task, s Snapshot, reviewer, user string) (m Mover, why string) {
	switch {
	case s.Pull.Number == 0 && s.Ended:
		return Done, "the pull request has merged or closed"
	case s.Pull.Number == 0:
		return Developer, "no open pull request"
	case s.Pull.Draft:
		return Developer, "the pull request is a draft"
	case s.Pull.Head != t.ReadyHeadOf(s.Pull.Number, agent.TaskBranch(t.Name)):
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
	prev, ok := review.PreviousOf(pr, reviewer)
	onHead := ok && prev.CommitID == s.Pull.Head
	switch {
	case onHead && prev.State == "CHANGES_REQUESTED":
		return Developer, "the reviewer requested changes on the head"
	case userAsks:
		return User, "the user's change request is on an older commit: the user looks again"
	case onHead && prev.State == "APPROVED":
		return Merge, "the reviewer approved the head"
	case s.ReviewerGaveUp:
		return Stuck, "cage review gave up on the head: it waits for cage task retry"
	}
	return Reviewer, "the head has no verdict of the reviewer yet"
}

// Goal is the one message that wakes a developer
// (ADR-057): the goal, in every wake, so that it is
// not lost to a long session's compaction, and the facts cage read, which
// are not instructions. why is what made it the developer's turn.
func Goal(t state.Task, s Snapshot, why, repo, reviewer, user string) string {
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
			line := "CI failed on the head"
			if f.RunURL != "" {
				line += ": " + f.RunURL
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
		userPrev, userOK := review.PreviousOf(pr, user)
		userAsks := userOK && userPrev.State == "CHANGES_REQUESTED"
		handed := review.ProgressOf(pr, reviewer, user).WaitsForUser
		// The reviewer's request waits for the user once it handed the pull
		// request over, unless the user has asked on the head too.
		if p, ok := review.PreviousOf(pr, reviewer); ok && p.State == "CHANGES_REQUESTED" && p.CommitID == s.Pull.Head &&
			(!handed || userAsks && userPrev.CommitID == s.Pull.Head) {
			facts = append(facts, "The reviewer requested changes on the head: "+reviewURL(repo, s.Pull.Number, p.ReviewID))
		}
		switch {
		case userAsks && userPrev.CommitID == s.Pull.Head:
			facts = append(facts, "The user requested changes on the head: "+reviewURL(repo, s.Pull.Number, userPrev.ReviewID))
		case userAsks:
			facts = append(facts, "The user's change request is on an older commit: it waits for the user to look again, not for you.")
		}
		if handed {
			facts = append(facts, "The reviewer handed the pull request to the user, who has not answered.")
		}
	}
	b.WriteString("\nFacts:\n")
	for _, f := range facts {
		b.WriteString("- " + f + "\n")
	}
	return b.String()
}

func reviewURL(repo string, n int, id int64) string {
	return fmt.Sprintf("https://github.com/%s/pull/%d#pullrequestreview-%d", repo, n, id)
}

// Wake is the developer to wake, and what to tell it.
type Wake struct {
	Task state.Task
	// Why is what made it the developer's turn, for the log.
	Why string
	// Pull is the task's open pull request (0 if none), and Head its head.
	Pull int
	Head string
	// Message is the one wake message (Goal).
	Message string
}
