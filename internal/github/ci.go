package github

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/yagihash/cage/internal/gate"
)

// OpenPull is the open pull request of a branch, as OpenPull reads it.
type OpenPull struct {
	Number int
	Head   string
	Draft  bool
}

// OpenPullOfBranch reads the open pull request of repo whose head is branch
// (of repo itself, not a fork). It returns 0 and no head when there is none.
func (g *Client) OpenPullOfBranch(ctx context.Context, repo, branch string) (int, string, error) {
	p, err := g.OpenPull(ctx, repo, branch)
	return p.Number, p.Head, err
}

// OpenPull reads the open pull request of repo whose head is branch (of
// repo itself, not a fork). Its Number is 0 when there is none.
func (g *Client) OpenPull(ctx context.Context, repo, branch string) (OpenPull, error) {
	owner, _, ok := strings.Cut(repo, "/")
	if !ok {
		return OpenPull{}, fmt.Errorf("repository %q is not owner/name", repo)
	}
	var pulls []pull
	path := "/repos/" + repo + "/pulls?state=open&per_page=100&head=" + url.QueryEscape(owner+":"+branch)
	if err := g.Do(ctx, repo, http.MethodGet, path, nil, &pulls); err != nil {
		return OpenPull{}, err
	}
	if len(pulls) == 0 {
		return OpenPull{}, nil
	}
	if len(pulls) > 1 {
		// One task has one branch and one pull request: this is a mistake
		// somewhere. The first is taken.
		nums := make([]int, len(pulls))
		for i, p := range pulls {
			nums[i] = p.Number
		}
		g.Logger().Warn("more than one open pull request on one head branch; taking the first",
			"repo", repo, "branch", branch, "pulls", nums)
	}
	return OpenPull{Number: pulls[0].Number, Head: pulls[0].Head.SHA, Draft: pulls[0].Draft}, nil
}

// CIFailure is a CI check that concluded badly.
type CIFailure struct {
	// RunURL is the workflow run of the failed check, or the check's own
	// page when its address is not a run's.
	RunURL string
	// RunID is the workflow run's id, 0 when the address is not a run's.
	RunID int64
	// FailedJobs are the names of the jobs of that run that did not
	// succeed (ci-ok itself is left out).
	FailedJobs []string
}

var runURL = regexp.MustCompile(`^(.*/actions/runs/(\d+))(?:/|$)`)

// CIFailed reports why the CI App's check on sha failed: one CIFailure for
// each failed run of the check (a head may have several workflow runs that
// produce it). It is nil when the check is missing, still running or
// passed. A check that was cancelled or timed out counts as failed. Of the
// check runs on sha, only the CI App's, of the same workflow run as a
// failed check, are the jobs it needs.
func (g *Client) CIFailed(ctx context.Context, repo, sha string) ([]CIFailure, error) {
	ci, err := g.CI(ctx, repo, sha)
	return ci.Failures, err
}

// CIState is what became of the CI App's check on a commit.
type CIState int

const (
	// CIPending: no result yet, the check is running or not there (a push
	// whose check has not been made).
	CIPending CIState = iota
	// CIPassed: every run of the check succeeded, as the gate reads it.
	CIPassed
	// CIFailed: a run of the check ended other than with success (failed,
	// cancelled, timed out, skipped, neutral...).
	CIFailed
)

// CIResult is the CI App's check on a commit: its state, and why it failed.
type CIResult struct {
	State    CIState
	Failures []CIFailure
}

// CI reads the CI App's check on sha. A failure wins over a run that
// passed; a check that is partly running and partly passed is pending.
// CIFailed, which uses it, reports a run that ended neutral or skipped as
// failed too.
func (g *Client) CI(ctx context.Context, repo, sha string) (CIResult, error) {
	runs, err := g.CheckRuns(ctx, repo, sha, g.CICheck)
	if err != nil {
		return CIResult{}, err
	}
	var bad []gate.CheckRun
	seen, passed := false, true
	for _, r := range runs {
		if r.App.Slug != g.CIApp {
			continue
		}
		seen = true
		// Any end but success is a failure: one that is neutral, skipped or
		// stale never passes the gate either, and no later result comes.
		if r.Status == "completed" && r.Conclusion != "success" {
			bad = append(bad, r)
		}
		if r.Status != "completed" || r.Conclusion != "success" {
			passed = false
		}
	}
	if len(bad) == 0 {
		if seen && passed {
			return CIResult{State: CIPassed}, nil
		}
		return CIResult{State: CIPending}, nil
	}
	fails, err := g.failures(ctx, repo, sha, bad)
	return CIResult{State: CIFailed, Failures: fails}, err
}

// failures are the failed runs of the check, bad, with the jobs of their
// workflow runs that did not succeed.
func (g *Client) failures(ctx context.Context, repo, sha string, bad []gate.CheckRun) ([]CIFailure, error) {
	var all []gate.CheckRun
	read := false
	var out []CIFailure
	seen := map[string]bool{}
	for _, b := range bad {
		f := CIFailure{RunURL: b.DetailsURL}
		m := runURL.FindStringSubmatch(b.DetailsURL)
		if m == nil {
			out = append(out, f) // no run to look the jobs up in
			continue
		}
		if seen[m[2]] {
			continue
		}
		seen[m[2]] = true
		f.RunURL = m[1]
		f.RunID, _ = strconv.ParseInt(m[2], 10, 64)
		if !read {
			var err error
			if all, err = g.CheckRuns(ctx, repo, sha, ""); err != nil {
				return nil, err
			}
			read = true
		}
		for _, r := range all {
			jm := runURL.FindStringSubmatch(r.DetailsURL)
			if r.App.Slug != g.CIApp || r.Name == g.CICheck || jm == nil || jm[2] != m[2] {
				continue
			}
			if r.Status == "completed" && badConclusion(r.Conclusion) {
				f.FailedJobs = append(f.FailedJobs, r.Name)
			}
		}
		out = append(out, f)
	}
	return out, nil
}

func badConclusion(c string) bool {
	return c == "failure" || c == "cancelled" || c == "timed_out"
}

// BranchPulls counts the pull requests of repo whose head is branch (of repo
// itself), by what became of them. Last is what became of the newest, when
// there is one: a pull request opened again on a branch remakes the one
// closed before it.
type BranchPulls struct {
	Open, Merged, Closed int
	Last                 PullEnd
}

// PullsOfBranch reads every pull request, open or not, from branch. A
// branch with a page of them or more is refused, not counted in part.
func (g *Client) PullsOfBranch(ctx context.Context, repo, branch string) (BranchPulls, error) {
	var st BranchPulls
	owner, _, ok := strings.Cut(repo, "/")
	if !ok {
		return st, fmt.Errorf("repository %q is not owner/name", repo)
	}
	var pulls []struct {
		Number   int    `json:"number"`
		State    string `json:"state"`
		MergedAt string `json:"merged_at"`
	}
	path := "/repos/" + repo + "/pulls?state=all&per_page=" + strconv.Itoa(pageMax) + "&head=" + url.QueryEscape(owner+":"+branch)
	if err := g.Do(ctx, repo, http.MethodGet, path, nil, &pulls); err != nil {
		return st, err
	}
	if len(pulls) >= pageMax {
		return st, fmt.Errorf("branch %s has %d pull requests or more", branch, pageMax)
	}
	newest := 0
	for _, p := range pulls {
		end := PullClosed
		switch {
		case p.State == "open":
			st.Open++
			end = PullOpen
		case p.MergedAt != "":
			st.Merged++
			end = PullMerged
		default:
			st.Closed++
		}
		if p.Number >= newest {
			newest, st.Last = p.Number, end
		}
	}
	return st, nil
}
