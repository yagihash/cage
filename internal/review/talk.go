package review

import (
	"strings"

	"github.com/yagihash/cage/internal/gate"
)

// Markers the reviewer, and cage review, start a part of a review with
// (ADR-031).
const (
	// AskUserMarker starts a review that hands the pull request to the
	// user: the reviewer is not started on it again until the user
	// comments or reviews.
	AskUserMarker = "<!-- cage:ask-user -->"
	// FollowUpsMarker heads the list of findings that do not block the
	// merge, to be taken up as tasks later.
	FollowUpsMarker = "<!-- cage:follow-ups -->"
)

// Progress is how the review of a pull request is going, read from its
// timeline (ADR-031).
type Progress struct {
	// Rounds is the number of head commits the reviewer requested changes
	// on since its last Approve or the user's last word.
	Rounds int
	// WaitsForUser says the pull request was handed to the user (a review
	// starting with AskUserMarker) and the user has not spoken since.
	WaitsForUser bool
}

// ProgressOf reads pr's timeline. The user's word is a comment or a
// review of the user's, in any state.
func ProgressOf(pr gate.PullRequest, reviewer, user string) Progress {
	var p Progress
	heads := map[string]bool{}
	for _, t := range pr.Talk {
		switch {
		case strings.EqualFold(t.Login, user):
			heads, p.WaitsForUser = map[string]bool{}, false
		case strings.EqualFold(t.Login, reviewer):
			if strings.HasPrefix(strings.TrimSpace(t.Body), AskUserMarker) {
				p.WaitsForUser = true
			}
			switch t.State {
			case "APPROVED":
				heads = map[string]bool{}
			case "CHANGES_REQUESTED":
				heads[t.CommitID] = true
			}
		}
	}
	p.Rounds = len(heads)
	return p
}

// FollowUps returns the items listed under FollowUpsMarker in body: the
// lines that start with "- " after the marker, up to the first line that
// is neither blank nor an item (the next heading, or "(none)").
func FollowUps(body string) []string {
	_, rest, ok := strings.Cut(body, FollowUpsMarker)
	if !ok {
		return nil
	}
	var items []string
	for _, line := range strings.Split(rest, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		item, ok := strings.CutPrefix(line, "- ")
		if !ok {
			break
		}
		if item = strings.TrimPrefix(item, "[ ] "); item != "" {
			items = append(items, item)
		}
	}
	return items
}

// LatestFollowUps returns the follow-ups of the reviewer's latest review
// or comment that lists them: each review repeats the ones still open, so
// only the latest counts.
func LatestFollowUps(pr gate.PullRequest, reviewer string) []string {
	var latest []string
	for _, t := range pr.Talk {
		if strings.EqualFold(t.Login, reviewer) && strings.Contains(t.Body, FollowUpsMarker) {
			latest = FollowUps(t.Body)
		}
	}
	return latest
}
