package github

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"github.com/yagihash/cage/internal/agent"
)

// pageMax is what one page of a listing of pull requests holds: a branch
// has far fewer, and a full page is refused rather than read in part.
const pageMax = 100

// TaskBranches reads the heads of the task name's branches on GitHub, by
// branch: those under cage/<name> that the one rule takes as the task's
// (ADR-071).
func (g *Client) TaskBranches(ctx context.Context, repo, name string) (map[string]string, error) {
	if !agent.ValidTaskName(name) {
		return nil, fmt.Errorf("%q is not a task's name", name)
	}
	var refs []struct {
		Ref    string `json:"ref"`
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	// The listing of matching refs is not paged: it has every ref that
	// starts so.
	path := "/repos/" + repo + "/git/matching-refs/heads/" + agent.TaskBranch(name)
	if err := g.Do(ctx, repo, http.MethodGet, path, nil, &refs); err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, r := range refs {
		b := strings.TrimPrefix(r.Ref, "refs/heads/")
		if agent.IsTaskBranch(name, b) {
			out[b] = r.Object.SHA
		}
	}
	return out, nil
}

// TaskPull is an open pull request of a task's branch.
type TaskPull struct {
	OpenPull
	// Branch is its head branch, and Base its base branch.
	Branch, Base string
}

// OpenTaskPulls reads the open pull requests of repo whose heads are the
// branches (of repo itself, not a fork), in the order of their numbers.
// One branch may have more than one.
func (g *Client) OpenTaskPulls(ctx context.Context, repo string, branches []string) ([]TaskPull, error) {
	owner, _, ok := strings.Cut(repo, "/")
	if !ok {
		return nil, fmt.Errorf("repository %q is not owner/name", repo)
	}
	var out []TaskPull
	seen := map[string]bool{}
	for _, b := range branches {
		if seen[b] {
			continue
		}
		seen[b] = true
		var pulls []struct {
			pull
			Base struct {
				Ref string `json:"ref"`
			} `json:"base"`
		}
		path := "/repos/" + repo + "/pulls?state=open&per_page=" + strconv.Itoa(pageMax) + "&head=" + url.QueryEscape(owner+":"+b)
		if err := g.Do(ctx, repo, http.MethodGet, path, nil, &pulls); err != nil {
			return nil, err
		}
		if len(pulls) >= pageMax {
			return nil, fmt.Errorf("branch %s has %d open pull requests or more", b, pageMax)
		}
		for _, p := range pulls {
			out = append(out, TaskPull{OpenPull{Number: p.Number, Head: p.Head.SHA, Draft: p.Draft, Title: p.Title, URL: p.URL}, b, p.Base.Ref})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Number < out[j].Number })
	return out, nil
}

// PullEnd is what became of a pull request.
type PullEnd int

const (
	PullOpen PullEnd = iota
	PullMerged
	PullClosed
)

// PullEndOf reads what became of pull request n of repo.
func (g *Client) PullEndOf(ctx context.Context, repo string, n int) (PullEnd, error) {
	var p struct {
		State    string `json:"state"`
		MergedAt string `json:"merged_at"`
	}
	if err := g.Do(ctx, repo, http.MethodGet, "/repos/"+repo+"/pulls/"+strconv.Itoa(n), nil, &p); err != nil {
		return PullOpen, err
	}
	switch {
	case p.State == "open":
		return PullOpen, nil
	case p.MergedAt != "":
		return PullMerged, nil
	}
	return PullClosed, nil
}
