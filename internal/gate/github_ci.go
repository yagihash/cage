package gate

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// OpenPullOfBranch reads the open pull request of repo whose head is branch
// (of repo itself, not a fork). It returns 0 and no head when there is none.
func (g *GitHub) OpenPullOfBranch(ctx context.Context, repo, branch string) (int, string, error) {
	owner, _, ok := strings.Cut(repo, "/")
	if !ok {
		return 0, "", fmt.Errorf("repository %q is not owner/name", repo)
	}
	var pulls []ghPull
	path := "/repos/" + repo + "/pulls?state=open&per_page=100&head=" + url.QueryEscape(owner+":"+branch)
	if err := g.do(ctx, repo, http.MethodGet, path, nil, &pulls); err != nil {
		return 0, "", err
	}
	for _, p := range pulls {
		return p.Number, p.Head.SHA, nil
	}
	return 0, "", nil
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

// CIFailed reports why the CI App's check on sha failed, or nil: the check
// is missing, still running or passed. A check that was cancelled or timed
// out counts as failed. Of the check runs on sha, only the CI App's, of the
// same workflow run as the failed check, are the jobs it needs.
func (g *GitHub) CIFailed(ctx context.Context, repo, sha string) (*CIFailure, error) {
	runs, err := g.checkRuns(ctx, repo, sha, g.CICheck)
	if err != nil {
		return nil, err
	}
	var bad *checkRun
	for i := range runs {
		r := &runs[i]
		if r.App.Slug == g.CIApp && r.Status == "completed" && badConclusion(r.Conclusion) {
			bad = r
			break
		}
	}
	if bad == nil {
		return nil, nil
	}
	f := &CIFailure{RunURL: bad.DetailsURL}
	m := runURL.FindStringSubmatch(bad.DetailsURL)
	if m == nil {
		return f, nil // no run to look the jobs up in
	}
	f.RunURL = m[1]
	f.RunID, _ = strconv.ParseInt(m[2], 10, 64)
	all, err := g.allCheckRuns(ctx, repo, sha)
	if err != nil {
		return nil, err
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
	return f, nil
}

func badConclusion(c string) bool {
	return c == "failure" || c == "cancelled" || c == "timed_out"
}

// allCheckRuns reads every latest check run on sha, whatever its name.
func (g *GitHub) allCheckRuns(ctx context.Context, repo, sha string) ([]checkRun, error) {
	var all []checkRun
	for page := 1; ; page++ {
		if page > maxPages {
			return nil, fmt.Errorf("check runs of %s: more than %d pages", sha, maxPages)
		}
		var got struct {
			CheckRuns []checkRun `json:"check_runs"`
		}
		path := "/repos/" + repo + "/commits/" + sha + "/check-runs?filter=latest&per_page=100&page=" + strconv.Itoa(page)
		if err := g.do(ctx, repo, http.MethodGet, path, nil, &got); err != nil {
			return nil, err
		}
		all = append(all, got.CheckRuns...)
		if len(got.CheckRuns) < 100 {
			return all, nil
		}
	}
}
