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

// OpenPullOfBranch reads the open pull request of repo whose head is branch
// (of repo itself, not a fork). It returns 0 and no head when there is none.
func (g *Client) OpenPullOfBranch(ctx context.Context, repo, branch string) (int, string, error) {
	p, err := g.OpenPull(ctx, repo, branch)
	return p.Number, p.Head, err
}

// OpenPull is the open pull request of a branch: Number is 0 when there is
// none.
type OpenPull struct {
	Number int
	Head   string
	Draft  bool
}

// OpenPull reads the open pull request of repo whose head is branch (of
// repo itself, not a fork), with whether it is a draft.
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

// BranchHead reads the head commit of branch on repo, "" when the branch
// is not there.
func (g *Client) BranchHead(ctx context.Context, repo, branch string) (string, error) {
	var refs []struct {
		Ref    string `json:"ref"`
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	// matching-refs answers [] for none, where the ref itself answers 404.
	if err := g.Do(ctx, repo, http.MethodGet, "/repos/"+repo+"/git/matching-refs/heads/"+escapeRef(branch), nil, &refs); err != nil {
		return "", err
	}
	for _, r := range refs {
		if r.Ref == "refs/heads/"+branch {
			return r.Object.SHA, nil
		}
	}
	return "", nil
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
	runs, err := g.CheckRuns(ctx, repo, sha, g.CICheck)
	if err != nil {
		return nil, err
	}
	var bad []gate.CheckRun
	for _, r := range runs {
		if r.App.Slug == g.CIApp && r.Status == "completed" && badConclusion(r.Conclusion) {
			bad = append(bad, r)
		}
	}
	if len(bad) == 0 {
		return nil, nil
	}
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
// itself), by what became of them.
type BranchPulls struct{ Open, Merged, Closed int }

// PullsOfBranch reads every pull request, open or not, from branch.
func (g *Client) PullsOfBranch(ctx context.Context, repo, branch string) (BranchPulls, error) {
	var st BranchPulls
	owner, _, ok := strings.Cut(repo, "/")
	if !ok {
		return st, fmt.Errorf("repository %q is not owner/name", repo)
	}
	var pulls []struct {
		State    string `json:"state"`
		MergedAt string `json:"merged_at"`
	}
	path := "/repos/" + repo + "/pulls?state=all&per_page=100&head=" + url.QueryEscape(owner+":"+branch)
	if err := g.Do(ctx, repo, http.MethodGet, path, nil, &pulls); err != nil {
		return st, err
	}
	for _, p := range pulls {
		switch {
		case p.State == "open":
			st.Open++
		case p.MergedAt != "":
			st.Merged++
		default:
			st.Closed++
		}
	}
	return st, nil
}

// escapeRef escapes each part of a ref, keeping its slashes.
func escapeRef(ref string) string {
	parts := strings.Split(ref, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return strings.Join(parts, "/")
}
