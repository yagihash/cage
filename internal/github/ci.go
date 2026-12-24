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

// OpenPull is an open pull request, as OpenTaskPulls reads it.
type OpenPull struct {
	Number int
	Head   string
	Draft  bool
	// Title and URL are what the screen shows of it: its title, and the
	// address of its page.
	Title, URL string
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
	ci, err := g.ciCheck(ctx, repo, sha)
	return ci.Failures, err
}

// CIState is what became of the CI App's check on a commit.
type CIState int

const (
	// CIPending: no result yet, the check is running or not there (a push
	// whose check has not been made). CIResult.Running tells CI that was
	// made and is queued or in progress from none.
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
	// Running is set only when State is CIPending: CI was made for the
	// commit and is expected to give a result. Either a run of the check
	// itself has not completed, or a workflow run of the CI workflow
	// (Client.CIWorkflow) on the commit has not (queued, in progress,
	// waiting...). A workflow run that waits for a free runner (the
	// account's limit of jobs at once) is queued, while the check, a job
	// that needs the others, is not there yet; a workflow run stays in
	// progress between its jobs, when no job's check run is.
	Running bool
}

// CI reads the CI App's check on sha. A failure wins over a run that
// passed; a check that is partly running and partly passed is pending.
// CIFailed reports a run that ended neutral or skipped as failed too.
// When the check is pending, CI also reads the CI workflow's runs on sha
// (Running): one more read, only then. A failure to read them is logged
// and leaves Running unset, as it was before CI read them: the token may
// not read Actions.
func (g *Client) CI(ctx context.Context, repo, sha string) (CIResult, error) {
	ci, err := g.ciCheck(ctx, repo, sha)
	if err != nil || ci.State != CIPending || ci.Running || g.CIWorkflow == "" {
		return ci, err
	}
	workflow, err := gate.CIWorkflowGlob(g.CIWorkflow)
	if err != nil {
		g.Logger().Warn("cannot match the CI workflow's runs: CI with no result is taken as not made", "repo", repo, "sha", sha, "err", err)
		return ci, nil
	}
	var got struct {
		Runs []struct {
			Path   string `json:"path"`
			Status string `json:"status"`
		} `json:"workflow_runs"`
	}
	path := "/repos/" + repo + "/actions/runs?per_page=" + strconv.Itoa(pageMax) + "&head_sha=" + url.QueryEscape(sha)
	if err := g.Do(ctx, repo, http.MethodGet, path, nil, &got); err != nil {
		g.Logger().Warn("cannot read the CI workflow's runs: CI with no result is taken as not made", "repo", repo, "sha", sha, "err", err)
		return ci, nil
	}
	for _, r := range got.Runs {
		// A run's path may end in @ref (a reusable or dynamic workflow).
		p, _, _ := strings.Cut(r.Path, "@")
		if workflow.Match(p) && r.Status != "completed" {
			ci.Running = true
			break
		}
	}
	return ci, nil
}

// ciCheck reads the CI App's check on sha, as CI does, without reading
// the other check runs: Running is set only when a run of the check itself
// has not completed.
func (g *Client) ciCheck(ctx context.Context, repo, sha string) (CIResult, error) {
	runs, err := g.CheckRuns(ctx, repo, sha, g.CICheck)
	if err != nil {
		return CIResult{}, err
	}
	var bad []gate.CheckRun
	seen, passed, running := false, true, false
	for _, r := range runs {
		if r.App.Slug != g.CIApp {
			continue
		}
		seen = true
		running = running || r.Status != "completed"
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
		return CIResult{State: CIPending, Running: running}, nil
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

// PullsOfBranch reads every pull request, open or not, from branch. One
// that merged into another branch than the default one counts by what
// became of it from there (PullEnd). A branch with a page of them or more
// is refused, not counted in part.
func (g *Client) PullsOfBranch(ctx context.Context, repo, branch string) (BranchPulls, error) {
	var st BranchPulls
	pulls, err := g.pullsFrom(ctx, repo, branch)
	if err != nil {
		return st, err
	}
	newest := 0
	for _, p := range pulls {
		end, err := g.end(ctx, repo, p)
		if err != nil {
			return BranchPulls{}, err
		}
		switch end {
		case PullOpen:
			st.Open++
		case PullMerged:
			st.Merged++
		default:
			st.Closed++
		}
		if p.Number >= newest {
			newest, st.Last = p.Number, end
		}
	}
	return st, nil
}

// pullsFrom lists every pull request, open or not, from branch of repo.
func (g *Client) pullsFrom(ctx context.Context, repo, branch string) ([]endedPull, error) {
	owner, _, ok := strings.Cut(repo, "/")
	if !ok {
		return nil, fmt.Errorf("repository %q is not owner/name", repo)
	}
	var pulls []endedPull
	path := "/repos/" + repo + "/pulls?state=all&per_page=" + strconv.Itoa(pageMax) + "&head=" + url.QueryEscape(owner+":"+branch)
	if err := g.Do(ctx, repo, http.MethodGet, path, nil, &pulls); err != nil {
		return nil, err
	}
	if len(pulls) >= pageMax {
		return nil, fmt.Errorf("branch %s has %d pull requests or more", branch, pageMax)
	}
	return pulls, nil
}
