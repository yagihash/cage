package dispatch

import (
	"fmt"
	"strconv"
	"strings"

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
	// CIPassed: the developer is woken, as for Developer, because CI passed
	// on the heads it waits for CI on: a wake that moves the task on, and
	// is not counted.
	CIPassed Mover = "ci-passed"
	// CI: the CI check on the head has no result yet, for up to CIWait, or
	// CIRunWait while CI is queued or in progress.
	CI Mover = "ci"
	// Reviewer: the head waits for the reviewer's verdict.
	Reviewer Mover = "reviewer"
	// User: the reviewer handed the pull request to the user, or the user's
	// change request is on an older commit; only the user lifts it.
	User Mover = "user"
	// Stuck: cage review gave up on the head; the task is review_stuck
	// until the user's cage task retry, or a new push.
	Stuck Mover = "review-stuck"
	// Merge: the reviewer approved the head; the gate and the merge (or the
	// user's approval, which the gate asks for) are next.
	Merge Mover = "merge"
	// Done: the task's pull request has merged or closed; the round's sync
	// ends the task.
	Done Mover = "done"
)

// Turn decides whose move a started task waits for, from its snapshot. It lists only the others' turns, each
// while they can still act: whatever it does not list is the developer's,
// so that a state nobody thought of wakes the developer instead of
// stalling. why says what decided it, for the log.
//
// The others' turns need the head the developer ended as ready on: a head
// it has not (a push after it ended, the user's own push) is not passed by
// the gate, and waiting on it would stall.
//
// reviewer, developer and user are the logins whose words it reads; the
// developer's comments that start with review.RereviewMarker ask the
// reviewer to read a head it requested changes on again.
func Turn(t state.Task, s Snapshot, reviewer, developer, user string) (m Mover, why string) {
	switch {
	case s.Pull.Number == 0 && s.Ended:
		return Done, "the pull request has merged or closed"
	case s.Pull.Number == 0:
		return Developer, "no open pull request"
	case s.BaseEnded:
		return Developer, "the pull request below it has ended, and its base is still that branch"
	case waitsForCI(t, s.Pull):
		// The developer ended while CI runs on this head: CI's result
		// decides, before whether it is a draft. A conflict comes first: GitHub
		// does not run a pull request's CI while it conflicts.
		switch {
		case s.Conflict:
			return Developer, "the pull request conflicts with " + s.Base
		case s.CI.State == github.CIFailed:
			return Developer, "CI failed on the head you waited for CI on"
		case s.CI.State == github.CIPending && s.CI.Running && !t.CISince.IsZero() && s.At.Sub(t.CISince) >= CIRunWait:
			return Developer, fmt.Sprintf("CI on the head has stayed queued or in progress for %s since you ended to wait for it: it may be stuck", CIRunWait)
		case s.CI.State == github.CIPending && s.CI.Running:
			// CI was made for the head and waits for a runner or runs: it
			// is CI's turn up to CIRunWait, not CIWait.
			return CI, "the developer waits for CI on the head, which is queued or in progress"
		case s.CI.State == github.CIPending && !t.CISince.IsZero() && s.At.Sub(t.CISince) >= CIWait:
			return Developer, fmt.Sprintf("CI has had no result on the head for %s since you ended to wait for it: it may not run", CIWait)
		case s.CI.State == github.CIPending:
			return CI, "the developer waits for CI on the head"
		}
		return CIPassed, "CI passed on the head you waited for CI on"
	case s.Pull.Draft:
		return Developer, "the pull request is a draft"
	case s.Pull.Head != t.ReadyHeadOf(s.Pull.Number, s.Branch):
		return Developer, "the developer has not ended as ready on the head"
	case s.Conflict:
		return Developer, "the pull request conflicts with " + s.Base
	case s.CI.State == github.CIPending:
		// The developer ended as ready, so CISince is since a round first
		// saw CI with no result (Dispatcher.countCI).
		limit := CIWait
		if s.CI.Running {
			limit = CIRunWait
		}
		if !t.CISince.IsZero() && s.At.Sub(t.CISince) >= limit {
			if s.CI.Running {
				return Developer, fmt.Sprintf("CI on the head has stayed queued or in progress for %s: it may be stuck", limit)
			}
			return Developer, fmt.Sprintf("CI has had no result on the head for %s: it may not run", limit)
		}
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
	progress := review.ProgressOf(pr, reviewer, developer, user)
	if progress.WaitsForUser {
		return User, "the reviewer handed the pull request to the user"
	}
	prev, ok := review.PreviousOf(pr, reviewer)
	onHead := ok && prev.CommitID == s.Pull.Head
	switch {
	case onHead && prev.State == "CHANGES_REQUESTED" && progress.Rereview && s.ReviewerGaveUp:
		return Stuck, "cage review gave up on reading the head again: it waits for cage task retry"
	case onHead && prev.State == "CHANGES_REQUESTED" && progress.Rereview:
		// The developer answered without a new commit. The ready head
		// checked above may be the one from before the change request:
		// cage review reads the head again as soon as the ask is posted,
		// whether or not the developer has ended yet (the developer's
		// prompt has it post the ask last). A change request that answers
		// it is a new event for the wake (Dispatcher.rereads). cage review
		// hands the pull request to the user once the change requests go
		// past its safety catch.
		return Reviewer, "the developer answered the reviewer's change request on the head and asked it to read the head again"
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

// waitsForCI reports whether p's head is one the developer waits for CI on.
func waitsForCI(t state.Task, p github.OpenPull) bool {
	h, ok := t.CIHeads[p.Number]
	return ok && h != "" && h == p.Head
}

// TaskTurn decides whose move a started task waits for, from the turns of
// its open pull requests:
// the developer's if it is any one's; review_stuck if cage review gave up on
// any; else the others' turn of the first. With none open, it is the
// developer's, unless the task's pull requests have ended.
func TaskTurn(t state.Task, s TaskSnapshot, reviewer, developer, user string) (m Mover, why string) {
	if len(s.Pulls) == 0 {
		return Turn(t, Snapshot{Ended: s.Ended}, reviewer, developer, user)
	}
	var dev, passed []string
	stuck, ci := "", ""
	for _, p := range s.Pulls {
		p.At = s.At
		pm, pwhy := Turn(t, p, reviewer, developer, user)
		pwhy = fmt.Sprintf("#%d: %s", p.Pull.Number, pwhy)
		switch {
		case pm == Developer:
			dev = append(dev, pwhy)
		case pm == CIPassed:
			passed = append(passed, pwhy)
		case pm == Stuck && stuck == "":
			stuck = pwhy
		case pm == CI && ci == "":
			ci = pwhy
			if m == "" {
				m, why = pm, pwhy
			}
		case m == "":
			m, why = pm, pwhy
		}
	}
	switch {
	case len(dev) > 0:
		return Developer, strings.Join(append(dev, passed...), "; ")
	case stuck != "":
		return Stuck, stuck
	case ci != "":
		// CI that passed on one pull request waits for the others' CI:
		// the developer is woken once for a stack.
		return CI, ci
	case len(passed) > 0:
		return CIPassed, strings.Join(passed, "; ")
	}
	return m, why
}

// Goal is the one message that wakes a developer: the goal, in every wake, so that it is
// not lost to a long session's compaction, and the facts cage read, which
// are not instructions. The operator's note (t.Note) is given once, in the
// wake that follows it. why is what made it the developer's turn.
func Goal(t state.Task, s TaskSnapshot, why, repo, reviewer, developer, user string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "You are woken for task %s: %s.\n\n", t.Name, why)
	b.WriteString("Check where the task stands, then end in one of four ways:\n" +
		"- ci: you pushed, every pull request the task needs is open (drafts are fine), and CI runs on them; do not wait for it: cage wakes you when CI has a result, or has had none for a while;\n" +
		"- ready: every pull request the task needs is open (all of a stack's: the task ends when its open ones merge), and each is ready for review (CI passed on your last push to each, and you ran gh pr ready). To answer the reviewer's change request without changing the code, leave the pull request ready, comment on it (gh pr comment) with a body that starts with " + review.RereviewMarker + " and answers each blocking finding, and end as ready: the reviewer reads the same head again. Never push an empty commit to have it read again;\n" +
		"- wait: what is left is outside the task (a release, a change in another repository, a slow external job) and takes a while: give wait_reason, and wake_at (RFC 3339) or wait_minutes, between 5 minutes and 7 days from now; cage wakes you then, with the reason, or earlier if the pull request gets a push or a request for changes. Waiting holds no developer place. Do not poll in a loop, and do not use wait for CI (end as ci);\n" +
		"- question: you cannot go on without the user; put the pull requests back to draft, and ask.\n" +
		"How to get there is yours to decide. The facts below are what cage read; they may be out of date or incomplete, so check them.\n")
	var facts []string
	if len(s.Pulls) == 0 {
		facts = append(facts, "The task's branches have no open pull request.")
	}
	for _, p := range s.Pulls {
		facts = append(facts, pullFacts(p, repo, reviewer, developer, user)...)
	}
	b.WriteString("\nFacts:\n")
	for _, f := range facts {
		b.WriteString("- " + f + "\n")
	}
	if t.Note != "" {
		// Last, as it is free text of many lines: nothing of cage's follows
		// that could be read as part of it.
		b.WriteString("\nA note from the operator, left for you since you were last woken. It corrects or adds to the task: where the two differ, follow the note.\n\n" + strings.TrimRight(t.Note, "\n") + "\n")
	}
	return b.String()
}

// pullFacts are the facts of one open pull request, for Goal.
func pullFacts(s Snapshot, repo, reviewer, developer, user string) []string {
	facts := []string{fmt.Sprintf("Your pull request #%d (https://github.com/%s/pull/%d), head %s.", s.Pull.Number, repo, s.Pull.Number, s.Pull.Head)}
	add := func(f string) { facts = append(facts, fmt.Sprintf("#%d: %s", s.Pull.Number, f)) }
	if s.Pull.Draft {
		add("It is a draft.")
	}
	if s.BaseEnded {
		add("The pull request below it has ended, and its base is still that branch: change the base to the default branch (gh pr edit " + strconv.Itoa(s.Pull.Number) + " --base <default branch>).")
	}
	if s.Conflict {
		add("It conflicts with " + s.Base + ".")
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
		add(line + ".")
	}
	pr := gate.PullRequest{Number: s.Pull.Number, HeadSHA: s.Pull.Head, Talk: s.Talk}
	userPrev, userOK := review.PreviousOf(pr, user)
	userAsks := userOK && userPrev.State == "CHANGES_REQUESTED"
	progress := review.ProgressOf(pr, reviewer, developer, user)
	handed := progress.WaitsForUser
	// The reviewer's request waits for the user once it handed the pull
	// request over, unless the user has asked on the head too.
	if p, ok := review.PreviousOf(pr, reviewer); ok && p.State == "CHANGES_REQUESTED" && p.CommitID == s.Pull.Head &&
		(!handed || userAsks && userPrev.CommitID == s.Pull.Head) {
		if progress.Rereview {
			add("The reviewer requested changes on the head (" + reviewURL(repo, s.Pull.Number, p.ReviewID) + "), and you have answered it and asked it to read the head again: that waits for the reviewer, not for you.")
		} else {
			add("The reviewer requested changes on the head: " + reviewURL(repo, s.Pull.Number, p.ReviewID))
		}
	}
	switch {
	case userAsks && userPrev.CommitID == s.Pull.Head:
		add("The user requested changes on the head: " + reviewURL(repo, s.Pull.Number, userPrev.ReviewID))
	case userAsks:
		add("The user's change request is on an older commit: it waits for the user to look again, not for you.")
	}
	if handed {
		add("The reviewer handed the pull request to the user, who has not answered.")
	}
	return facts
}

func reviewURL(repo string, n int, id int64) string {
	return fmt.Sprintf("https://github.com/%s/pull/%d#pullrequestreview-%d", repo, n, id)
}

// Wake is the developer to wake, and what to tell it.
type Wake struct {
	Task state.Task
	// Why is what made it the developer's turn, for the log.
	Why string
	// Pull is the task's first open pull request (0 if none), and Head the
	// heads of its branches (TaskSnapshot.Heads).
	Pull int
	Head string
	// Message is the one wake message (Goal).
	Message string
	// Recorded is closed once the store has what the wake counts as, or
	// never will. What the actor records of the end of the wake's run
	// (Store.RecordStopped) waits for it: the run may end first. Nil waits
	// for nothing.
	Recorded <-chan struct{}
}
