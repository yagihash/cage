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
// branch: those under cage/<name> that the one rule takes as the task's.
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
	// PullMerged: what it merged is in the default branch.
	PullMerged
	// PullClosed: it was closed, or merged into another branch, from where
	// nothing brings it to the default branch. While an open pull request
	// may, it is PullOpen.
	PullClosed
)

// endedPull is a pull request as both the listing and the single read give it.
type endedPull struct {
	Number         int    `json:"number"`
	State          string `json:"state"`
	MergedAt       string `json:"merged_at"`
	MergeCommitSHA string `json:"merge_commit_sha"`
	Base           struct {
		Ref  string `json:"ref"`
		Repo struct {
			DefaultBranch string `json:"default_branch"`
		} `json:"repo"`
	} `json:"base"`
}

// maxMergeSteps bounds how many merges, one into the branch of the next,
// are followed.
const maxMergeSteps = 20

// end is what became of p. Required checks are the default branch's: a
// merge into another branch may have passed none, and is not the end of the
// work. It is merged once the pull request of that branch merged later and
// so came to the default branch, or once the merge commit is there; open
// while such a pull request is; else closed.
func (g *Client) end(ctx context.Context, repo string, p endedPull) (PullEnd, error) {
	return g.endWithin(ctx, repo, p, maxMergeSteps)
}

func (g *Client) endWithin(ctx context.Context, repo string, p endedPull, steps int) (PullEnd, error) {
	def := p.Base.Repo.DefaultBranch
	switch {
	case p.State == "open":
		return PullOpen, nil
	case p.MergedAt == "":
		return PullClosed, nil
	case p.Base.Ref == "" || def == "":
		return PullOpen, fmt.Errorf("#%d of %s was merged, and GitHub does not say into what", p.Number, repo)
	case p.Base.Ref == def:
		return PullMerged, nil
	case steps == 0:
		return PullOpen, fmt.Errorf("#%d of %s: more than %d merges from branch to branch", p.Number, repo, maxMergeSteps)
	}
	next, err := g.pullsFrom(ctx, repo, p.Base.Ref)
	if err != nil {
		return PullOpen, err
	}
	end := PullClosed
	for _, q := range next {
		// One that merged before p did not take p along.
		if q.Number == p.Number || q.State != "open" && q.MergedAt < p.MergedAt {
			continue
		}
		e, err := g.endWithin(ctx, repo, q, steps-1)
		if err != nil || e == PullMerged {
			return e, err
		}
		if e == PullOpen {
			end = PullOpen
		}
	}
	if end == PullOpen {
		return PullOpen, nil
	}
	if p.MergeCommitSHA == "" {
		return PullOpen, fmt.Errorf("#%d of %s was merged, and GitHub does not say as which commit", p.Number, repo)
	}
	var cmp struct {
		AheadBy *int `json:"ahead_by"`
	}
	if err := g.Do(ctx, repo, http.MethodGet, "/repos/"+repo+"/compare/"+url.PathEscape(def)+"..."+url.PathEscape(p.MergeCommitSHA)+"?per_page=1", nil, &cmp); err != nil {
		return PullOpen, err
	}
	if cmp.AheadBy == nil {
		return PullOpen, fmt.Errorf("the comparison of #%d's merge with %s tells nothing", p.Number, def)
	}
	if *cmp.AheadBy > 0 {
		return PullClosed, nil
	}
	return PullMerged, nil
}

// PullEndOf reads what became of pull request n of repo.
func (g *Client) PullEndOf(ctx context.Context, repo string, n int) (PullEnd, error) {
	var p endedPull
	if err := g.Do(ctx, repo, http.MethodGet, "/repos/"+repo+"/pulls/"+strconv.Itoa(n), nil, &p); err != nil {
		return PullOpen, err
	}
	return g.end(ctx, repo, p)
}
