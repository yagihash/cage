package gate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// CheckName is the check the gate reports, which main's ruleset requires.
const CheckName = "cage/gate"

// GitHub reads pull requests and reports the gate's check, with the gate
// App's token.
type GitHub struct {
	// Base is the API's root, https://api.github.com unless a test says
	// otherwise.
	Base string
	// Token returns the gate App's token for repo.
	Token func(ctx context.Context, repo string) (string, error)
	// HTTPClient sends the requests; it must not go through cage's proxy.
	HTTPClient *http.Client
	// App is the gate App's slug: only its check runs are the gate's.
	App string
	// CIApp is the slug of the App whose CI check counts (github-actions).
	CIApp string
	// CICheck is the name of that check (ci-ok).
	CICheck string
}

const maxPages = 50 // 100 a page: 5000 items, past the files API's 3000

func (g *GitHub) do(ctx context.Context, repo, method, path string, body, out any) error {
	tok, err := g.Token(ctx, repo)
	if err != nil {
		return err
	}
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		r = strings.NewReader(string(b))
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimSuffix(g.Base, "/")+path, r)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	client := g.HTTPClient
	if client == nil {
		client = http.DefaultClient
	}
	// Never follow a redirect: it would carry the token elsewhere.
	c := *client
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		msg := strings.TrimSpace(string(b))
		if len(msg) > 200 {
			msg = msg[:200]
		}
		return fmt.Errorf("%s %s: %s: %s", method, path, resp.Status, msg)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(b, out); err != nil {
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	return nil
}

// list reads every page of a list endpoint into out, one page at a time.
func list[T any](ctx context.Context, g *GitHub, repo, path string) ([]T, error) {
	var all []T
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	for page := 1; ; page++ {
		if page > maxPages {
			return nil, fmt.Errorf("GET %s: more than %d pages", path, maxPages)
		}
		var got []T
		if err := g.do(ctx, repo, http.MethodGet, path+sep+"per_page=100&page="+strconv.Itoa(page), nil, &got); err != nil {
			return nil, err
		}
		all = append(all, got...)
		if len(got) < 100 {
			return all, nil
		}
	}
}

type ghUser struct {
	Login string `json:"login"`
}

type ghPull struct {
	Number       int    `json:"number"`
	State        string `json:"state"`
	Draft        bool   `json:"draft"`
	Merged       bool   `json:"merged"`
	Body         string `json:"body"`
	ChangedFiles int    `json:"changed_files"`
	User         ghUser `json:"user"`
	Base         struct {
		Ref  string `json:"ref"`
		Repo struct {
			FullName      string `json:"full_name"`
			DefaultBranch string `json:"default_branch"`
		} `json:"repo"`
	} `json:"base"`
	Head struct {
		SHA string `json:"sha"`
	} `json:"head"`
}

// OpenPulls lists the numbers of repo's open pull requests.
func (g *GitHub) OpenPulls(ctx context.Context, repo string) ([]int, error) {
	pulls, err := list[ghPull](ctx, g, repo, "/repos/"+repo+"/pulls?state=open")
	if err != nil {
		return nil, err
	}
	out := make([]int, 0, len(pulls))
	for _, p := range pulls {
		out = append(out, p.Number)
	}
	return out, nil
}

func (g *GitHub) pull(ctx context.Context, repo string, n int) (ghPull, error) {
	var p ghPull
	err := g.do(ctx, repo, http.MethodGet, "/repos/"+repo+"/pulls/"+strconv.Itoa(n), nil, &p)
	return p, err
}

// errMoved is returned when a pull request's head moved while it was read.
var errMoved = errors.New("the head commit moved while the pull request was read")

// PullRequest reads what the gate decides on. Everything is read for one
// head commit: if the head moves meanwhile, it fails with errMoved, and the
// next round reads it again.
func (g *GitHub) PullRequest(ctx context.Context, repo string, n int) (PullRequest, error) {
	p, err := g.pull(ctx, repo, n)
	if err != nil {
		return PullRequest{}, err
	}
	if !strings.EqualFold(p.Base.Repo.FullName, repo) {
		return PullRequest{}, fmt.Errorf("#%d is of %s, not %s", n, p.Base.Repo.FullName, repo)
	}
	pr := PullRequest{
		Number: p.Number, Draft: p.Draft, Author: p.User.Login, Base: p.Base.Ref,
		DefaultBranch: p.Base.Repo.DefaultBranch, HeadSHA: p.Head.SHA, Body: p.Body,
		ChangedFiles: p.ChangedFiles, FilesAt: p.Head.SHA,
	}
	files, err := list[struct {
		Filename         string `json:"filename"`
		PreviousFilename string `json:"previous_filename"`
	}](ctx, g, repo, "/repos/"+repo+"/pulls/"+strconv.Itoa(n)+"/files")
	if err != nil {
		return PullRequest{}, err
	}
	for _, f := range files {
		pr.Files = append(pr.Files, f.Filename)
		if f.PreviousFilename != "" {
			pr.Files = append(pr.Files, f.PreviousFilename)
		}
	}
	reviews, err := list[struct {
		ID       int64  `json:"id"`
		User     ghUser `json:"user"`
		State    string `json:"state"`
		CommitID string `json:"commit_id"`
	}](ctx, g, repo, "/repos/"+repo+"/pulls/"+strconv.Itoa(n)+"/reviews")
	if err != nil {
		return PullRequest{}, err
	}
	for _, r := range reviews {
		pr.Reviews = append(pr.Reviews, Review{Login: r.User.Login, State: r.State, CommitID: r.CommitID, ID: r.ID})
	}
	events, err := list[struct {
		Event             string `json:"event"`
		Actor             ghUser `json:"actor"`
		RequestedReviewer ghUser `json:"requested_reviewer"`
		DismissedReview   struct {
			ReviewID int64 `json:"review_id"`
		} `json:"dismissed_review"`
	}](ctx, g, repo, "/repos/"+repo+"/issues/"+strconv.Itoa(n)+"/timeline")
	if err != nil {
		return PullRequest{}, err
	}
	for _, e := range events {
		switch e.Event {
		case "review_requested":
			pr.Requests = append(pr.Requests, ReviewRequest{Actor: e.Actor.Login, Requested: e.RequestedReviewer.Login})
		case "review_dismissed":
			pr.Dismissals = append(pr.Dismissals, Dismissal{Actor: e.Actor.Login, ReviewID: e.DismissedReview.ReviewID})
		}
	}
	if pr.CIOK, err = g.ciPassed(ctx, repo, pr.HeadSHA); err != nil {
		return PullRequest{}, err
	}
	again, err := g.pull(ctx, repo, n)
	if err != nil {
		return PullRequest{}, err
	}
	if again.Head.SHA != pr.HeadSHA {
		return PullRequest{}, errMoved
	}
	pr.Merged = func(dep int) (bool, error) {
		d, err := g.pull(ctx, repo, dep)
		if err != nil {
			return false, err
		}
		return d.Merged, nil
	}
	return pr, nil
}

type checkRun struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	App        struct {
		Slug string `json:"slug"`
	} `json:"app"`
	Output struct {
		Title   string `json:"title"`
		Summary string `json:"summary"`
	} `json:"output"`
}

func (g *GitHub) checkRuns(ctx context.Context, repo, sha, name string) ([]checkRun, error) {
	var page struct {
		CheckRuns []checkRun `json:"check_runs"`
	}
	path := "/repos/" + repo + "/commits/" + sha + "/check-runs?check_name=" + url.QueryEscape(name) + "&filter=latest&per_page=100"
	if err := g.do(ctx, repo, http.MethodGet, path, nil, &page); err != nil {
		return nil, err
	}
	return page.CheckRuns, nil
}

// ciPassed reports whether the CI App's check passed on sha.
func (g *GitHub) ciPassed(ctx context.Context, repo, sha string) (bool, error) {
	runs, err := g.checkRuns(ctx, repo, sha, g.CICheck)
	if err != nil {
		return false, err
	}
	for _, r := range runs {
		if r.App.Slug == g.CIApp && r.Status == "completed" && r.Conclusion == "success" {
			return true, nil
		}
	}
	return false, nil
}

// Report sets the gate's check on sha to d, changing it only when it
// differs. A check that passed and no longer does is replaced by a new one:
// GitHub takes the latest check run of a name.
func (g *GitHub) Report(ctx context.Context, repo, sha string, d Decision) (bool, error) {
	runs, err := g.checkRuns(ctx, repo, sha, CheckName)
	if err != nil {
		return false, err
	}
	var mine *checkRun
	for i := range runs {
		if runs[i].App.Slug == g.App {
			mine = &runs[i]
			break
		}
	}
	title, summary := describe(d)
	body := map[string]any{"output": map[string]string{"title": title, "summary": summary}}
	if d.Pass {
		body["status"], body["conclusion"] = "completed", "success"
		body["completed_at"] = time.Now().UTC().Format(time.RFC3339)
	} else {
		body["status"] = "in_progress"
	}
	switch {
	case mine != nil && mine.Output.Title == title && mine.Output.Summary == summary &&
		(mine.Status == "completed") == d.Pass:
		return false, nil // as it is
	case mine != nil && mine.Status != "completed":
		return true, g.do(ctx, repo, http.MethodPatch, "/repos/"+repo+"/check-runs/"+strconv.FormatInt(mine.ID, 10), body, nil)
	default:
		body["name"], body["head_sha"] = CheckName, sha
		return true, g.do(ctx, repo, http.MethodPost, "/repos/"+repo+"/check-runs", body, nil)
	}
}

// describe is the check's title and summary for d.
func describe(d Decision) (string, string) {
	var b strings.Builder
	if d.Pass {
		b.WriteString("Every condition is met.\n")
	} else {
		b.WriteString("Waiting for:\n\n")
		for _, m := range d.Missing {
			fmt.Fprintf(&b, "- %s\n", m)
		}
	}
	if len(d.KeyFiles) > 0 {
		b.WriteString("\nKey places changed, which need the user's approval:\n\n")
		for _, f := range d.KeyFiles {
			fmt.Fprintf(&b, "- `%s`\n", f)
		}
	}
	title := fmt.Sprintf("Waiting for %d things", len(d.Missing))
	switch {
	case d.Pass:
		title = "May be merged"
	case len(d.Missing) == 1:
		title = "Waiting: " + d.Missing[0]
	}
	return clip(title, 255), clip(b.String(), 60000) // GitHub's limits
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n-3] + "..."
}
