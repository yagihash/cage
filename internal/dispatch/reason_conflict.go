package dispatch

import (
	"context"
	"fmt"
	"strings"
)

// Conflict holds when the task's open pull request cannot merge into main
// because of a conflict. It is Fix: the developer merges main in.
//
// GitHub computes mergeable lazily and may answer null. Then the reason
// does not hold this round (no error, no wake); the next round asks again.
// A pull request that is only behind main does not hold it, and neither
// does a task with no open pull request.
type Conflict struct{}

func (Conflict) Name() string { return "conflict" }

func (Conflict) Check(ctx context.Context, in Input) (*Finding, error) {
	n, _, err := in.GitHub.OpenPullOfBranch(ctx, in.Repo, in.Branch)
	if err != nil || n == 0 {
		return nil, err
	}
	mergeable, _, err := in.GitHub.PullMergeable(ctx, in.Repo, n)
	if err != nil {
		return nil, err
	}
	if mergeable == nil || *mergeable {
		return nil, nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Pull request #%d conflicts with main, so it cannot be merged.", n)
	// Which pull requests went in is a help, not a need: leave it out when
	// it cannot be read.
	if merged, err := in.GitHub.MergedSinceMergeBase(ctx, in.Repo, "main", in.Branch, 10); err == nil && len(merged) > 0 {
		b.WriteString(" Merged into main since your branch's merge base:")
		for _, m := range merged {
			fmt.Fprintf(&b, "\n- #%d %s", m.Number, m.Title)
		}
		b.WriteString("\n")
	}
	b.WriteString("\nFollow step 6 of your instructions: merge origin/main into the branch (git fetch origin && git merge origin/main), keep both sides' intent, and stop and report if one side would have to go. Run the tests, push, and wait for CI.")
	return &Finding{Reason: "conflict", Kind: Fix, Message: b.String()}, nil
}
