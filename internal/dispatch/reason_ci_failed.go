package dispatch

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// CIFailed holds when the CI check (ci-ok) on the head commit of the task's
// open pull request has failed, was cancelled or timed out. A check still
// running or not started does not count: the developer waits for CI itself.
// A draft pull request counts, as the developer works on drafts. A task
// with no open pull request is not asked about.
//
// When ci-ok has passed on the head, it is Mended: the count of wakes starts
// again. A check that is pending or missing (the developer has just pushed)
// is only absent, and the count stays.
//
// Each new head that fails again is another wake of this reason (ADR-037),
// so a ci-ok that never passes uses the wakes up. A flaky one that passes on
// some head in between starts the count again there: that head is mended.
type CIFailed struct{}

func (CIFailed) Name() string { return "ci-failed" }

func (CIFailed) Check(ctx context.Context, in Input) (*Finding, error) {
	if in.GitHub == nil {
		return nil, errors.New("no GitHub to read")
	}
	n, head, err := in.GitHub.OpenPullOfBranch(ctx, in.Repo, in.Branch)
	if err != nil {
		return nil, err
	}
	if n == 0 {
		return nil, nil
	}
	fails, err := in.GitHub.CIFailed(ctx, in.Repo, head)
	if err != nil {
		return nil, err
	}
	if len(fails) == 0 {
		// Pending or missing is only absent; passed is mended.
		ok, err := ciPassed(ctx, in, head)
		if err != nil || !ok {
			return nil, err
		}
		return &Finding{Kind: Mended}, nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "CI failed on pull request #%d, at head commit %s.", n, head)
	for _, fail := range fails {
		if len(fails) > 1 {
			b.WriteString("\n\n-")
		}
		if fail.RunURL != "" {
			fmt.Fprintf(&b, " The workflow run: %s", fail.RunURL)
			if fail.RunID != 0 {
				fmt.Fprintf(&b, " (run id %d; `gh run view %d --log-failed` reads the logs)", fail.RunID, fail.RunID)
			}
			b.WriteString(".")
		}
		if len(fail.FailedJobs) > 0 {
			fmt.Fprintf(&b, " Jobs that did not succeed: %s.", strings.Join(fail.FailedJobs, ", "))
		}
	}
	b.WriteString("\n\nFind the cause and fix it; do not just re-run. Then push, and wait for CI again.")
	return &Finding{Kind: Fix, Pull: n, Head: head, Message: b.String()}, nil
}

// ciPassed reports whether the CI App's check passed on sha: there is one,
// and every latest run of it (one per workflow run) succeeded. The same
// test as the gate's, which is not exported.
func ciPassed(ctx context.Context, in Input, sha string) (bool, error) {
	runs, err := in.GitHub.CheckRuns(ctx, in.Repo, sha, in.GitHub.CICheck)
	if err != nil {
		return false, err
	}
	seen := false
	for _, r := range runs {
		if r.App.Slug != in.GitHub.CIApp {
			continue
		}
		seen = true
		if r.Status != "completed" || r.Conclusion != "success" {
			return false, nil
		}
	}
	return seen, nil
}
