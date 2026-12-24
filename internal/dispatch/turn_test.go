package dispatch

import (
	"strings"
	"testing"
	"time"

	"github.com/yagihash/cage/internal/gate"
	"github.com/yagihash/cage/internal/github"
	"github.com/yagihash/cage/internal/review"
	"github.com/yagihash/cage/internal/state"
)

// Only the others' turns are listed, each on
// the head the developer ended as ready on; anything else is the
// developer's.
func TestTurn(t *testing.T) {
	const rev, dev, usr = "rev[bot]", "dev[bot]", "usr"
	ready := state.Task{ReadyHeads: map[int]string{7: "h1"}}
	pull := github.OpenPull{Number: 7, Head: "h1"}
	passed := github.CIResult{State: github.CIPassed}
	say := func(login, state, commit, body string) gate.Talk {
		return gate.Talk{Login: login, State: state, CommitID: commit, Body: body, ReviewID: 1}
	}
	for name, c := range map[string]struct {
		t    state.Task
		s    Snapshot
		want Mover
	}{
		"no pull request":     {ready, Snapshot{}, Developer},
		"draft":               {ready, Snapshot{Pull: github.OpenPull{Number: 7, Head: "h1", Draft: true}, CI: passed}, Developer},
		"not ended as ready":  {state.Task{}, Snapshot{Pull: pull, CI: passed}, Developer},
		"a push after ready":  {state.Task{ReadyHeads: map[int]string{7: "h0"}}, Snapshot{Pull: pull, CI: passed}, Developer},
		"conflict":            {ready, Snapshot{Pull: pull, CI: passed, Conflict: true, Base: "main"}, Developer},
		"CI pending":          {ready, Snapshot{Pull: pull}, CI},
		"CI failed":           {ready, Snapshot{Pull: pull, CI: github.CIResult{State: github.CIFailed}}, Developer},
		"no verdict":          {ready, Snapshot{Pull: pull, CI: passed}, Reviewer},
		"verdict on old head": {ready, Snapshot{Pull: pull, CI: passed, Talk: []gate.Talk{say(rev, "APPROVED", "h0", "")}}, Reviewer},
		"approved":            {ready, Snapshot{Pull: pull, CI: passed, Talk: []gate.Talk{say(rev, "APPROVED", "h1", "")}}, Merge},
		"changes requested":   {ready, Snapshot{Pull: pull, CI: passed, Talk: []gate.Talk{say(rev, "CHANGES_REQUESTED", "h1", "")}}, Developer},
		"handed to the user":  {ready, Snapshot{Pull: pull, CI: passed, Talk: []gate.Talk{say(rev, "COMMENTED", "h1", review.AskUserMarker+" over to you")}}, User},
		"user answered the hand-over": {ready, Snapshot{Pull: pull, CI: passed, Talk: []gate.Talk{
			say(rev, "COMMENTED", "h1", review.AskUserMarker), {Login: usr, Body: "go on"}}}, Reviewer},
		"user asks on the head": {ready, Snapshot{Pull: pull, CI: passed, Talk: []gate.Talk{
			say(rev, "COMMENTED", "h1", review.AskUserMarker), say(usr, "CHANGES_REQUESTED", "h1", "no")}}, Developer},
		"user asked on an older head": {ready, Snapshot{Pull: pull, CI: passed, Talk: []gate.Talk{
			say(usr, "CHANGES_REQUESTED", "h0", "no"), say(rev, "APPROVED", "h1", "")}}, User},
		"reviewer asks on the head, user on an older one": {ready, Snapshot{Pull: pull, CI: passed, Talk: []gate.Talk{
			say(usr, "CHANGES_REQUESTED", "h0", "no"), say(rev, "CHANGES_REQUESTED", "h1", "")}}, Developer},
		"merged or closed": {ready, Snapshot{Ended: true}, Done},
		"reviewer gave up": {ready, Snapshot{Pull: pull, CI: passed, ReviewerGaveUp: true}, Stuck},
	} {
		if got, why := Turn(c.t, c.s, rev, dev, usr); got != c.want {
			t.Errorf("%s: %s (%s), want %s", name, got, why, c.want)
		}
	}
}

// The wake message has the goal and the facts of the snapshot.
func TestGoal(t *testing.T) {
	s := Snapshot{
		Pull:     github.OpenPull{Number: 7, Head: "h1", Draft: true},
		Conflict: true, Base: "main",
		CI:   github.CIResult{State: github.CIFailed, Failures: []github.CIFailure{{RunURL: "https://x/runs/5", RunID: 5, FailedJobs: []string{"go"}}}},
		Talk: []gate.Talk{{Login: "rev[bot]", State: "CHANGES_REQUESTED", CommitID: "h1", ReviewID: 9}},
	}
	got := Goal(state.Task{Name: "00001-a"}, TaskSnapshot{Pulls: []Snapshot{s}}, "the pull request is a draft", "o/r", "rev[bot]", "dev[bot]", "usr")
	for _, want := range []string{"task 00001-a: the pull request is a draft", "- ci:", "- ready:", "- question:", "#7", "It is a draft.",
		"conflicts with main", "gh run view 5 --log-failed", "jobs: go", "pullrequestreview-9"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in:\n%s", want, got)
		}
	}
	if got := Goal(state.Task{Name: "00001-a"}, TaskSnapshot{}, "no open pull request", "o/r", "r", "d", "u"); !strings.Contains(got, "no open pull request.") {
		t.Errorf("with no pull request:\n%s", got)
	}
}

// The reviewer's request is not given once it handed the pull request to
// the user; the user's request on an older commit is said to wait; a CI
// failure with no run reads whole.
func TestGoalLeavesWhatWaitsForTheUser(t *testing.T) {
	s := Snapshot{
		Pull: github.OpenPull{Number: 7, Head: "h1"},
		CI:   github.CIResult{State: github.CIFailed, Failures: []github.CIFailure{{}}},
		Talk: []gate.Talk{
			{Login: "usr", State: "CHANGES_REQUESTED", CommitID: "h0", ReviewID: 3},
			{Login: "rev[bot]", State: "CHANGES_REQUESTED", CommitID: "h1", ReviewID: 9, Body: review.AskUserMarker},
		},
	}
	got := Goal(state.Task{Name: "00001-a"}, TaskSnapshot{Pulls: []Snapshot{s}}, "CI failed on the head", "o/r", "rev[bot]", "dev[bot]", "usr")
	if strings.Contains(got, "pullrequestreview-9") || !strings.Contains(got, "older commit") || !strings.Contains(got, "handed the pull request to the user") {
		t.Errorf("goal:\n%s", got)
	}
	if !strings.Contains(got, "- #7: CI failed on the head.\n") {
		t.Errorf("a CI failure with no run:\n%s", got)
	}
}

// The turn of a stack is the developer's if it is any pull request's, then
// review_stuck if any was given up on, else the first one's.
func TestTaskTurn(t *testing.T) {
	tk := state.Task{ReadyHeads: map[int]string{7: "h7", 8: "h8"}}
	passed := github.CIResult{State: github.CIPassed}
	ci := Snapshot{Pull: github.OpenPull{Number: 7, Head: "h7"}}
	dev := Snapshot{Pull: github.OpenPull{Number: 8, Head: "h8", Draft: true}, CI: passed}
	stuck := Snapshot{Pull: github.OpenPull{Number: 8, Head: "h8"}, CI: passed, ReviewerGaveUp: true}
	for name, c := range map[string]struct {
		s    TaskSnapshot
		want Mover
		why  string
	}{
		"none open":           {TaskSnapshot{}, Developer, "no open pull request"},
		"none open, ended":    {TaskSnapshot{Ended: true}, Done, ""},
		"one is the dev's":    {TaskSnapshot{Pulls: []Snapshot{ci, dev}}, Developer, "#8: the pull request is a draft"},
		"one was given up on": {TaskSnapshot{Pulls: []Snapshot{ci, stuck}}, Stuck, "#8"},
		"others' turns":       {TaskSnapshot{Pulls: []Snapshot{ci}}, CI, "#7"},
	} {
		m, why := TaskTurn(tk, c.s, "rev[bot]", "dev[bot]", "usr")
		if m != c.want || !strings.Contains(why, c.why) {
			t.Errorf("%s: %s (%s); want %s", name, m, why, c.want)
		}
	}
}

// On a head the developer waits for CI on, CI's result decides, before
// whether it is a draft; CI with no result past CIWait is the developer's,
// unless CI is queued or in progress: then only past CIRunWait.
func TestTurnOnAHeadWaitedForCIOn(t *testing.T) {
	since := time.Date(2026, 12, 6, 14, 0, 0, 0, time.UTC)
	waits := state.Task{CIHeads: map[int]string{7: "h1"}, CISince: since}
	draft := github.OpenPull{Number: 7, Head: "h1", Draft: true}
	in := since.Add(CIWait - time.Second)
	for name, c := range map[string]struct {
		t    state.Task
		s    Snapshot
		want Mover
	}{
		"CI pending":          {waits, Snapshot{Pull: draft, At: in}, CI},
		"CI pending too long": {waits, Snapshot{Pull: draft, At: since.Add(CIWait)}, Developer},
		"CI queued":           {waits, Snapshot{Pull: draft, At: since.Add(CIWait), CI: github.CIResult{Running: true}}, CI},
		"CI queued long":      {waits, Snapshot{Pull: draft, At: since.Add(CIRunWait - time.Second), CI: github.CIResult{Running: true}}, CI},
		"CI queued too long":  {waits, Snapshot{Pull: draft, At: since.Add(CIRunWait), CI: github.CIResult{Running: true}}, Developer},
		"CI queued, conflict": {waits, Snapshot{Pull: draft, At: in, CI: github.CIResult{Running: true}, Conflict: true}, Developer},
		"CI failed":           {waits, Snapshot{Pull: draft, At: in, CI: github.CIResult{State: github.CIFailed}}, Developer},
		"CI passed":           {waits, Snapshot{Pull: draft, At: in, CI: github.CIResult{State: github.CIPassed}}, CIPassed},
		"CI passed, conflict": {waits, Snapshot{Pull: draft, At: in, CI: github.CIResult{State: github.CIPassed}, Conflict: true}, Developer},
		"a push since":        {waits, Snapshot{Pull: github.OpenPull{Number: 7, Head: "h2", Draft: true}, At: in}, Developer},
		"another pull":        {waits, Snapshot{Pull: github.OpenPull{Number: 8, Head: "h1", Draft: true}, At: in}, Developer},
	} {
		if got, why := Turn(c.t, c.s, "rev[bot]", "dev[bot]", "usr"); got != c.want {
			t.Errorf("%s: %s (%s), want %s", name, got, why, c.want)
		}
	}
}

// In a stack, CI that passed waits for the others' CI, so that the
// developer is woken once; anything that is the developer's wakes it now.
func TestTaskTurnWaitsForTheStacksCI(t *testing.T) {
	since := time.Date(2026, 12, 6, 14, 0, 0, 0, time.UTC)
	tk := state.Task{CIHeads: map[int]string{7: "h7", 8: "h8"}, CISince: since}
	passed := github.CIResult{State: github.CIPassed}
	p7 := Snapshot{Pull: github.OpenPull{Number: 7, Head: "h7", Draft: true}, CI: passed}
	p8 := Snapshot{Pull: github.OpenPull{Number: 8, Head: "h8", Draft: true}}
	p8passed, p8failed := p8, p8
	p8passed.CI, p8failed.CI = passed, github.CIResult{State: github.CIFailed}
	at := since.Add(time.Minute)
	for name, c := range map[string]struct {
		pulls []Snapshot
		want  Mover
	}{
		"one waits":   {[]Snapshot{p7, p8}, CI},
		"both passed": {[]Snapshot{p7, p8passed}, CIPassed},
		"one failed":  {[]Snapshot{p7, p8failed}, Developer},
	} {
		if m, why := TaskTurn(tk, TaskSnapshot{Pulls: c.pulls, At: at}, "rev[bot]", "dev[bot]", "usr"); m != c.want {
			t.Errorf("%s: %s (%s); want %s", name, m, why, c.want)
		}
	}
}

// A conflict on a head waited for CI on is the developer's at once: CI does
// not run on it. A pull request with no head waited on is not waited on,
// whatever its head.
func TestTurnOnAHeadWaitedForCIOnConflicts(t *testing.T) {
	waits := state.Task{CIHeads: map[int]string{7: "h1"}, CISince: time.Now()}
	if m, why := Turn(waits, Snapshot{Pull: github.OpenPull{Number: 7, Head: "h1", Draft: true}, Conflict: true, Base: "main", At: time.Now()}, "r", "d", "u"); m != Developer || !strings.Contains(why, "conflicts") {
		t.Errorf("conflict: %s (%s)", m, why)
	}
	if m, _ := Turn(waits, Snapshot{Pull: github.OpenPull{Number: 8, Draft: true}}, "r", "d", "u"); m != Developer {
		t.Errorf("no head: %s", m)
	}
}

// The developer's ask, after the reviewer's change request on the head,
// makes it the reviewer's turn; no one else's comment does, nor an ask
// after an Approve.
func TestTurnOnTheDevelopersAsk(t *testing.T) {
	const rev, dev, usr = "rev[bot]", "dev[bot]", "usr"
	ready := state.Task{ReadyHeads: map[int]string{7: "h1"}}
	pull := github.OpenPull{Number: 7, Head: "h1"}
	passed := github.CIResult{State: github.CIPassed}
	asks := review.RereviewMarker + "\nthe loop is bounded"
	changes := gate.Talk{Login: rev, State: "CHANGES_REQUESTED", CommitID: "h1", ReviewID: 1}
	for name, c := range map[string]struct {
		t    state.Task
		s    Snapshot
		want Mover
	}{
		"asked":                              {ready, Snapshot{Pull: pull, CI: passed, Talk: []gate.Talk{changes, {Login: dev, Body: asks}}}, Reviewer},
		"asked by someone else":              {ready, Snapshot{Pull: pull, CI: passed, Talk: []gate.Talk{changes, {Login: "mallory", Body: asks}}}, Developer},
		"asked by the reviewer":              {ready, Snapshot{Pull: pull, CI: passed, Talk: []gate.Talk{changes, {Login: rev, Body: asks}}}, Developer},
		"a comment with no marker":           {ready, Snapshot{Pull: pull, CI: passed, Talk: []gate.Talk{changes, {Login: dev, Body: "the loop is bounded"}}}, Developer},
		"asked, not ended as ready":          {state.Task{}, Snapshot{Pull: pull, CI: passed, Talk: []gate.Talk{changes, {Login: dev, Body: asks}}}, Developer},
		"asked, and changes requested again": {ready, Snapshot{Pull: pull, CI: passed, Talk: []gate.Talk{changes, {Login: dev, Body: asks}, changes}}, Developer},
		"asked after an Approve": {ready, Snapshot{Pull: pull, CI: passed, Talk: []gate.Talk{
			{Login: rev, State: "APPROVED", CommitID: "h1", ReviewID: 1}, {Login: dev, Body: asks}}}, Merge},
		"asked, and handed to the user": {ready, Snapshot{Pull: pull, CI: passed, Talk: []gate.Talk{
			changes, {Login: dev, Body: asks}, {Login: rev, State: "COMMENTED", CommitID: "h1", Body: review.AskUserMarker}}}, User},
		"asked, and cage review gave up": {ready, Snapshot{Pull: pull, CI: passed, ReviewerGaveUp: true, Talk: []gate.Talk{changes, {Login: dev, Body: asks}}}, Stuck},
	} {
		if got, why := Turn(c.t, c.s, rev, dev, usr); got != c.want {
			t.Errorf("%s: %s (%s), want %s", name, got, why, c.want)
		}
	}
	// The wake message tells how to ask, and a pull request that waits on
	// an ask says so.
	s := Snapshot{Pull: pull, CI: passed, Talk: []gate.Talk{changes, {Login: dev, Body: asks}}}
	g := Goal(ready, TaskSnapshot{Pulls: []Snapshot{s}}, "x", "o/r", rev, dev, usr)
	for _, want := range []string{review.RereviewMarker, "Never push an empty commit", "asked it to read the head again: that waits for the reviewer"} {
		if !strings.Contains(g, want) {
			t.Errorf("the goal lacks %q:\n%s", want, g)
		}
	}
}

// On a head the developer ended as ready on, CI with no result is CI's turn
// for as long as on one it waits for CI on, from when a round first saw it.
func TestTurnOnAReadyHeadWithNoCI(t *testing.T) {
	since := time.Date(2026, 12, 6, 14, 0, 0, 0, time.UTC)
	ready := state.Task{ReadyHeads: map[int]string{7: "h1"}}
	counted := ready
	counted.CISince = since
	pull := github.OpenPull{Number: 7, Head: "h1"}
	running := github.CIResult{Running: true}
	for name, c := range map[string]struct {
		t    state.Task
		s    Snapshot
		want Mover
	}{
		"not counted yet":  {ready, Snapshot{Pull: pull, At: since.Add(CIRunWait)}, CI},
		"no result":        {counted, Snapshot{Pull: pull, At: since.Add(CIWait - time.Second)}, CI},
		"none for long":    {counted, Snapshot{Pull: pull, At: since.Add(CIWait)}, Developer},
		"running":          {counted, Snapshot{Pull: pull, At: since.Add(CIRunWait - time.Second), CI: running}, CI},
		"running for long": {counted, Snapshot{Pull: pull, At: since.Add(CIRunWait), CI: running}, Developer},
		"passed late":      {counted, Snapshot{Pull: pull, At: since.Add(CIRunWait), CI: github.CIResult{State: github.CIPassed}}, Reviewer},
	} {
		if got, why := Turn(c.t, c.s, "rev[bot]", "dev[bot]", "usr"); got != c.want {
			t.Errorf("%s: %s (%s), want %s", name, got, why, c.want)
		}
	}
}
