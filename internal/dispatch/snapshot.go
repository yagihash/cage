package dispatch

import (
	"context"
	"slices"

	"github.com/yagihash/cage/internal/agent"
	"github.com/yagihash/cage/internal/gate"
	"github.com/yagihash/cage/internal/github"
	"github.com/yagihash/cage/internal/task"
)

// Snapshot is what GitHub says of a started task, read once a round: whose
// turn it is and what the developer is told both come from it, so that
// they cannot disagree, and a task's pull request is read once
// (ADR-20261201T004307Z-c7a5e86a).
type Snapshot struct {
	// Pull is the task branch's open pull request; its Number is 0 when
	// there is none, and nothing else is read.
	Pull github.OpenPull
	// CI is the CI App's check on the pull request's head.
	CI github.CIResult
	// Conflict says that the pull request cannot merge into Base. GitHub
	// computes it lazily: false also when it has not yet.
	Conflict bool
	Base     string
	// Talk is the reviews and comments of the pull request, in order,
	// without the dismissed reviews (a dismissed review counts as none).
	Talk []gate.Talk
}

// snapshot reads the task's Snapshot. An error leaves the task alone this
// round: nothing is decided on half of it.
func (d *Dispatcher) snapshot(ctx context.Context, t task.Task) (Snapshot, error) {
	var s Snapshot
	var err error
	if s.Pull, err = d.GitHub.OpenPull(ctx, d.Repo, agent.TaskBranch(t.Name)); err != nil || s.Pull.Number == 0 {
		return s, err
	}
	if s.CI, err = d.GitHub.CI(ctx, d.Repo, s.Pull.Head); err != nil {
		return s, err
	}
	mergeable, _, base, err := d.GitHub.PullMergeable(ctx, d.Repo, s.Pull.Number)
	if err != nil {
		return s, err
	}
	s.Conflict, s.Base = mergeable != nil && !*mergeable, base
	tl, err := d.GitHub.Timeline(ctx, d.Repo, s.Pull.Number)
	if err != nil {
		return s, err
	}
	for _, t := range tl.Talk {
		if t.ReviewID != 0 && slices.ContainsFunc(tl.Dismissals, func(x gate.Dismissal) bool { return x.ReviewID == t.ReviewID }) {
			continue
		}
		s.Talk = append(s.Talk, t)
	}
	return s, nil
}
