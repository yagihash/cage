package dispatch

import (
	"context"
	"fmt"
	"strings"
)

// Conflict holds when the task's open pull request cannot merge into its
// base branch (the pull request's own base ref, main in practice) because
// of a conflict. It is Fix: the developer merges the base in.
//
// GitHub computes mergeable lazily and may answer null. Then the reason
// does not hold this round (no error, no wake); the next round asks again.
// A pull request that is only behind its base does not hold it, and neither
// does a task with no open pull request. A pull request that is mergeable
// is Mended: its count of wakes starts again.
type Conflict struct{}

func (Conflict) Name() string { return "conflict" }

func (Conflict) Check(ctx context.Context, in Input) (*Finding, error) {
	n, head, err := in.GitHub.OpenPullOfBranch(ctx, in.Repo, in.Branch)
	if err != nil || n == 0 {
		return nil, err
	}
	mergeable, _, base, err := in.GitHub.PullMergeable(ctx, in.Repo, n)
	if err != nil {
		return nil, err
	}
	if mergeable == nil {
		return nil, nil // not computed yet: neither holding nor mended
	}
	if *mergeable {
		return &Finding{Kind: Mended}, nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Pull request #%d conflicts with %s, so it cannot be merged.", n, base)
	// Which pull requests went in is a help, not a need: leave it out when
	// it cannot be read.
	if merged, err := in.GitHub.MergedSinceMergeBase(ctx, in.Repo, base, in.Branch, 10); err == nil && len(merged) > 0 {
		fmt.Fprintf(&b, " Merged into %s since your branch's merge base:", base)
		for _, m := range merged {
			fmt.Fprintf(&b, "\n- #%d %s", m.Number, m.Title)
		}
		b.WriteString("\n")
	}
	b.WriteString("\nFollow step 6 of your instructions: merge origin/" + base + " into the branch (git fetch origin && git merge origin/" + base + "), keep both sides' intent, and stop and report if one side would have to go. Run the tests, push, and wait for CI.")
	return &Finding{Reason: "conflict", Kind: Fix, Pull: n, Head: head, Message: b.String()}, nil
}
