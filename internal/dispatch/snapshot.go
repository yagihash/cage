package dispatch

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/yagihash/cage/internal/agent"
	"github.com/yagihash/cage/internal/gate"
	"github.com/yagihash/cage/internal/github"
	"github.com/yagihash/cage/internal/state"
)

// TaskSnapshot is what GitHub says of a started task, read once a round:
// whose turn it is and what the developer is told both come from it, so
// that they cannot disagree, and each pull request is read once
// (ADR-057). A task may have a stack of pull requests
// (ADR-071).
type TaskSnapshot struct {
	// Branches are the heads of the task's branches on GitHub, by branch.
	Branches map[string]string
	// Pulls are the task's open pull requests, in the order of their
	// numbers.
	Pulls []Snapshot
	// Ended says, with no open pull request, that the task has one that
	// merged or closed.
	Ended bool
	// At is when it was read.
	At time.Time
}

// Heads is the heads of the task's branches as one string, which a push to
// any of them changes: what the head of a wake is (ADR-071).
// With one branch it is that branch's head, as before stacks; empty with
// none.
func (s TaskSnapshot) Heads() string {
	if len(s.Branches) == 1 {
		for _, h := range s.Branches {
			return h
		}
	}
	var b strings.Builder
	for _, n := range slices.Sorted(maps.Keys(s.Branches)) {
		if b.Len() > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(n + "=" + s.Branches[n])
	}
	return b.String()
}

// Unsettled says that GitHub has not worked out whether one of the pull
// requests conflicts.
func (s TaskSnapshot) Unsettled() bool {
	return slices.ContainsFunc(s.Pulls, func(p Snapshot) bool { return p.Unsettled })
}

// Snapshot is what GitHub says of one open pull request of a started task.
type Snapshot struct {
	// Pull is the open pull request; its Number is 0 when there is none,
	// and then only Ended is read.
	Pull github.OpenPull
	// Branch is its head branch.
	Branch string
	// Ended says, with no open pull request, that the branch has one that
	// merged or closed.
	Ended bool
	// BaseEnded says that the base is a branch of the task whose pull
	// request merged, with none open: the base was left on the branch of
	// the pull request below.
	BaseEnded bool
	// ReviewerGaveUp says cage review gave up on the head: the state store
	// keeps it on the pull request's row of the review queue (ADR-062)
	// (ADR-059).
	ReviewerGaveUp bool
	// CI is the CI App's check on the pull request's head.
	CI github.CIResult
	// Conflict says that the pull request cannot merge into Base. GitHub
	// computes it lazily: Unsettled says it has not yet, and Conflict is
	// then false.
	Conflict  bool
	Unsettled bool
	Base      string
	// Talk is the reviews and comments of the pull request, in order,
	// without the dismissed reviews (a dismissed review counts as none).
	Talk []gate.Talk
	// At is when the task's snapshot was read.
	At time.Time
}

// snapshot reads the task's TaskSnapshot. An error leaves the task alone
// this round: nothing is decided on half of it.
func (d *Dispatcher) snapshot(ctx context.Context, t state.Task) (TaskSnapshot, error) {
	s := TaskSnapshot{At: time.Now()}
	open, err := d.openPulls(ctx, t.Name, &s.Branches)
	if err != nil {
		return s, err
	}
	if len(open) == 0 {
		s.Ended, err = d.endedPulls(ctx, t.Name)
		return s, err
	}
	if !d.DryRun {
		seen := make([]state.Pull, len(open))
		for i, p := range open {
			seen[i] = state.Pull{Number: p.Number, Branch: p.Branch}
		}
		if err := d.Store.SawPulls(ctx, t.Name, seen); err != nil {
			return s, err
		}
	}
	busy := map[string]bool{}
	for _, p := range open {
		busy[p.Branch] = true
	}
	for _, p := range open {
		ps, err := d.pullSnapshot(ctx, p.OpenPull)
		if err != nil {
			return s, err
		}
		ps.Branch = p.Branch
		if agent.IsTaskBranch(t.Name, p.Base) && !busy[p.Base] {
			// Not yet opened, or closed to be opened again, is not
			// ended: only a merge leaves the base behind.
			st, err := d.GitHub.PullsOfBranch(ctx, d.Repo, p.Base)
			if err != nil {
				return s, err
			}
			ps.BaseEnded = st.Open == 0 && st.Merged > 0 && st.Last == github.PullMerged
		}
		s.Pulls = append(s.Pulls, ps)
	}
	// One head for all of it: a push in the middle would pair CI of the
	// old head with what was said of the new one. The next round reads it
	// again.
	var again map[string]string
	now, err := d.openPulls(ctx, t.Name, &again)
	if err != nil {
		return s, err
	}
	if !slices.Equal(now, open) || !maps.Equal(again, s.Branches) {
		return s, fmt.Errorf("the pull requests of %s moved while they were read", t.Name)
	}
	return s, nil
}

// openPulls reads the heads of the task's branches into branches, and
// returns the open pull requests of those branches.
func (d *Dispatcher) openPulls(ctx context.Context, name string, branches *map[string]string) ([]github.TaskPull, error) {
	b, err := d.GitHub.TaskBranches(ctx, d.Repo, name)
	if err != nil {
		return nil, err
	}
	*branches = b
	return d.GitHub.OpenTaskPulls(ctx, d.Repo, slices.Sorted(maps.Keys(b)))
}

// endedPulls says whether a task with no open pull request has one that
// merged or closed: one seen open, or, for one never seen, a pull request
// of its first branch in either form.
func (d *Dispatcher) endedPulls(ctx context.Context, name string) (bool, error) {
	seen, err := d.Store.Pulls(ctx, name)
	if err != nil || len(seen) > 0 {
		return len(seen) > 0, err
	}
	for _, b := range []string{agent.TaskBranch(name), agent.StackBranch(name, 1)} {
		st, err := d.GitHub.PullsOfBranch(ctx, d.Repo, b)
		if err != nil || st.Merged+st.Closed > 0 {
			return st.Merged+st.Closed > 0, err
		}
	}
	return false, nil
}

// pullSnapshot reads the Snapshot of the open pull request p.
func (d *Dispatcher) pullSnapshot(ctx context.Context, p github.OpenPull) (Snapshot, error) {
	s := Snapshot{Pull: p}
	var err error
	if s.CI, err = d.GitHub.CI(ctx, d.Repo, s.Pull.Head); err != nil {
		return s, err
	}
	mergeable, _, base, err := d.GitHub.PullMergeable(ctx, d.Repo, s.Pull.Number)
	if err != nil {
		return s, err
	}
	s.Conflict, s.Unsettled, s.Base = mergeable != nil && !*mergeable, mergeable == nil, base
	tl, err := d.GitHub.Timeline(ctx, d.Repo, s.Pull.Number)
	if err != nil {
		return s, err
	}
	s.Talk = tl.Live()
	k, ok, err := d.Store.Reviews().Of(ctx, d.Repo, s.Pull.Number)
	if err != nil {
		return s, err
	}
	s.ReviewerGaveUp = ok && k.GaveUpHead == s.Pull.Head
	return s, nil
}
