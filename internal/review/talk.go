package review

import (
	"fmt"
	"slices"
	"strings"

	"github.com/yagihash/cage/internal/gate"
)

// Markers the reviewer, and cage review, start a part of a review with.
const (
	// AskUserMarker starts a review that hands the pull request to the
	// user: the reviewer is not started on it again until the user
	// comments or reviews.
	AskUserMarker = "<!-- cage:ask-user -->"
	// FollowUpsMarker heads the list of findings that do not block the
	// merge, to be taken up as tasks later.
	FollowUpsMarker = "<!-- cage:follow-ups -->"
)

// RereviewMarker starts a comment of the developer's that answers the
// reviewer's change request on the head without a new commit, and asks
// the reviewer to read the head again. Only the developer App's comments
// count: anyone else's, the marker or not, asks nothing. It goes in a
// comment on the pull request (gh pr comment), or in the body of a
// review of the developer's, which the timeline holds; a reply to a line
// comment is not read.
const RereviewMarker = "<!-- cage:rereview -->"

// Progress is how the review of a pull request is going, read from its
// timeline.
type Progress struct {
	// Rounds is the number of the reviewer's change requests since its
	// last Approve or the user's last word: one for each head commit it
	// requested changes on, and one more for each time it requested
	// changes again on a head it read again at the developer's ask
	// (Rereview). The safety catch (Watcher.StopAfter) counts them, so the
	// asks on one head are bounded too. One that was made before the base
	// was changed, or that someone other than the user dismissed, counts by
	// itself, whatever its head: the developer can do both, and must not
	// reset the count so.
	Rounds int
	// WaitsForUser says the pull request was handed to the user (a review
	// starting with AskUserMarker) and the user has not spoken since.
	WaitsForUser bool
	// Rereview says the reviewer's latest verdict is a change request on
	// the head, and the developer has asked since, with RereviewMarker,
	// that it read the head again. Replies are those comments, oldest
	// first.
	Rereview bool
	Replies  []string
	// Reread is the ID of the reviewer's latest verdict when it is a change
	// request on the head that it made after it read the head again at the
	// developer's ask; else 0. A change request on a head the developer
	// was already woken on is a new event then (dispatch).
	Reread int64
}

// ProgressOf reads pr's timeline. The user's word is a comment or a
// review of the user's, in any state. developer is the developer App's
// login; empty reads no ask to read a head again.
func ProgressOf(pr gate.PullRequest, reviewer, developer, user string) Progress {
	var p Progress
	heads := map[string]bool{}
	again := 0        // change requests on a head read again at the developer's ask
	var asks []string // the developer's asks since the reviewer's last verdict
	asked := ""       // the head of the reviewer's latest verdict, if it was a change request
	var reread int64  // that verdict's ID, if it answered an ask on the same head
	for i, t := range pr.Talk {
		switch {
		case user != "" && strings.EqualFold(t.Login, user):
			heads, again, p.WaitsForUser = map[string]bool{}, 0, false
		case strings.EqualFold(t.Login, reviewer):
			if strings.HasPrefix(strings.TrimSpace(t.Body), AskUserMarker) {
				p.WaitsForUser = true
			}
			if dismissed(pr, t) {
				// No verdict any more, so it is left out of what the
				// developer's asks are read against.
				if objected(pr, t, user) {
					heads[fmt.Sprintf("review %d", i)] = true
				}
				continue
			}
			switch t.State {
			case "APPROVED":
				heads, again, asks, asked, reread = map[string]bool{}, 0, nil, "", 0
			case "CHANGES_REQUESTED":
				reread = 0
				if asked == t.CommitID && len(asks) > 0 {
					reread = t.ReviewID
				}
				head := t.CommitID
				if head == "" { // from before the base was changed
					head = fmt.Sprintf("review %d", i)
				}
				if heads[head] && len(asks) > 0 {
					again++
				}
				heads[head] = true
				asks, asked = nil, t.CommitID
			}
		case developer != "" && strings.EqualFold(t.Login, developer) && strings.HasPrefix(strings.TrimSpace(t.Body), RereviewMarker):
			asks = append(asks, t.Body)
		}
	}
	p.Rounds = len(heads) + again
	// An ask after an Approve asks nothing: the reviewer has no finding
	// left to read the answer against, and the gate passes the head.
	if asked != "" && asked == pr.HeadSHA {
		if len(asks) > 0 {
			p.Rereview, p.Replies = true, asks
		}
		p.Reread = reread
	}
	return p
}

// dismissed reports whether t, a review in pr's timeline, was dismissed.
func dismissed(pr gate.PullRequest, t gate.Talk) bool {
	return t.State == "DISMISSED" || dismissal(pr, t)
}

// dismissal reports whether pr's timeline has the event that dismissed t.
func dismissal(pr gate.PullRequest, t gate.Talk) bool {
	return t.ReviewID != 0 && slices.ContainsFunc(pr.Dismissals, func(d gate.Dismissal) bool { return d.ReviewID == t.ReviewID })
}

// objected reports whether t, a dismissed review of the reviewer's, was a
// request for changes (or may have been) that someone other than the user
// dismissed: the rule by which the gate keeps the user's own.
func objected(pr gate.PullRequest, t gate.Talk, user string) bool {
	return dismissal(pr, t) && gate.UserHolds([]gate.Review{{Login: user, State: "DISMISSED", ID: t.ReviewID}}, pr.Dismissals, user)
}

// FollowUps returns the items listed under FollowUpsMarker in body: the
// Markdown list items ("- ", "* ", "+ ", "1. " or "1) ", with an optional
// "[ ] ") after the marker, up to the first line that is neither blank,
// an item nor the continuation of one (the next heading, or "(none)"). An
// indented line that is not an item continues the item before it, joined
// with a space.
func FollowUps(body string) []string {
	_, rest, ok := strings.Cut(body, FollowUpsMarker)
	if !ok {
		return nil
	}
	var items []string
	open := false // the last item may take a continuation line
	for _, raw := range strings.Split(rest, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		if item, ok := listItem(line); ok {
			item = strings.TrimPrefix(item, "[ ] ")
			open = item != ""
			if open {
				items = append(items, item)
			}
			continue
		}
		if open && (raw[0] == ' ' || raw[0] == '\t') {
			items[len(items)-1] += " " + line
			continue
		}
		break
	}
	return items
}

// listItem returns a Markdown list item's text: "- x", "* x", "1. x" or
// "1) x".
func listItem(line string) (string, bool) {
	for _, p := range []string{"- ", "* ", "+ "} {
		if item, ok := strings.CutPrefix(line, p); ok {
			return item, true
		}
	}
	digits := len(line) - len(strings.TrimLeft(line, "0123456789"))
	if digits > 0 && digits < len(line)-1 && (line[digits] == '.' || line[digits] == ')') && line[digits+1] == ' ' {
		return line[digits+2:], true
	}
	return "", false
}

// Previous is the reviewer's latest verdict on a pull request: what a
// later review starts from.
type Previous struct {
	// CommitID is the commit it was made on.
	CommitID string
	// State is APPROVED or CHANGES_REQUESTED.
	State string
	// ReviewID and Body are the review's.
	ReviewID int64
	Body     string
	// Lost says that cage has no record of what the review said: Body and
	// the line comments are as GitHub has them now, where others may have
	// edited or deleted them.
	Lost bool
}

// previousFor is PreviousOf for the next review: a request for changes that
// someone other than the user dismissed is still what it starts from, so
// that the developer cannot have its findings forgotten.
func previousFor(pr gate.PullRequest, reviewer, user string) (Previous, bool) {
	talk := slices.Clone(pr.Talk)
	for i, t := range talk {
		if strings.EqualFold(t.Login, reviewer) && t.State != "" && dismissed(pr, t) {
			talk[i].State = "DISMISSED"
			if objected(pr, t, user) {
				talk[i].State = "CHANGES_REQUESTED"
			}
		}
	}
	return PreviousOf(gate.PullRequest{Talk: talk}, reviewer)
}

// PreviousOf returns the reviewer's latest verdict in pr's timeline, or
// false for none: then the next review is the first.
func PreviousOf(pr gate.PullRequest, reviewer string) (Previous, bool) {
	var p Previous
	found := false
	for _, t := range pr.Talk {
		if strings.EqualFold(t.Login, reviewer) && (t.State == "APPROVED" || t.State == "CHANGES_REQUESTED") {
			p, found = Previous{CommitID: t.CommitID, State: t.State, ReviewID: t.ReviewID, Body: t.Body}, true
		}
	}
	return p, found
}
