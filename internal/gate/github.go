package gate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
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
	// Reactions: PullRequest reads the +1 reactions on the description,
	// which only the gate needs.
	Reactions bool
	// CIApp is the slug of the App whose CI check counts (github-actions).
	CIApp string
	// CICheck is the name of that check (ci-ok).
	CICheck string
	// CIWorkflow is the workflow whose job the CI check must be (a glob,
	// as CIWorkflowGlob matches it). With it, PullRequest counts a check
	// only when it is a job of a run of that workflow, made by a
	// pull_request event of the pull request itself (ciJobs): the token
	// must read Actions. Empty: any check of CIApp named CICheck counts.
	CIWorkflow string
	// Log gets the things worth a line (slog.Default when nil).
	Log *slog.Logger

	mu    sync.Mutex
	etags map[string]cached // GET answers by URL, sent again with If-None-Match
}

// cached is a GET answer kept for a conditional request: GitHub does not
// count an answer of 304 Not Modified against the rate limit.
type cached struct {
	etag string
	body []byte
}

// RateLimitError is returned when GitHub refuses for the rate limit.
type RateLimitError struct {
	// Reset is when the limit resets.
	Reset time.Time
}

func (e *RateLimitError) Error() string {
	return "GitHub's rate limit is used up until " + e.Reset.Format(time.RFC3339)
}

// minLimitWait is the least time waited for the rate limit: a reset that
// is past, or about to be (GitHub's clock is not the Mac's, and a secondary
// limit names no time that holds), would start round after round at once.
const minLimitWait = time.Minute

// Wait is how long to wait from now before asking GitHub again.
func (e *RateLimitError) Wait(now time.Time) time.Duration {
	return max(e.Reset.Sub(now), minLimitWait)
}

const maxPages = 50 // 100 a page: 5000 items, past the files API's 3000

const (
	// maxAnswer is the size of the largest answer read.
	maxAnswer = 16 << 20
	// maxCached is the number of answers kept for conditional requests.
	maxCached = 4096
)

func (g *GitHub) logger() *slog.Logger {
	if g.Log != nil {
		return g.Log
	}
	return slog.Default()
}

// Do sends a request with the gate App's token, through the rate limit and
// the ETag cache, and reads the answer into out. It is what internal/github
// builds its reads on.
func (g *GitHub) Do(ctx context.Context, repo, method, path string, body, out any) error {
	return g.do(ctx, repo, method, path, body, out)
}

// Logger is the logger for the things worth a line.
func (g *GitHub) Logger() *slog.Logger { return g.logger() }

func (g *GitHub) do(ctx context.Context, repo, method, path string, body, out any) error {
	return g.send(ctx, repo, method, path, body, out, true)
}

// doFresh is do for a GET that must not be answered from the ETag cache:
// it sends no If-None-Match, so GitHub answers with what it knows now.
func (g *GitHub) doFresh(ctx context.Context, repo, path string, out any) error {
	return g.send(ctx, repo, http.MethodGet, path, nil, out, false)
}

func (g *GitHub) send(ctx context.Context, repo, method, path string, body, out any, useCache bool) error {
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
	key := method + " " + req.URL.String()
	var prev cached
	if method == http.MethodGet && useCache {
		g.mu.Lock()
		prev = g.etags[key]
		g.mu.Unlock()
		if prev.etag != "" {
			req.Header.Set("If-None-Match", prev.etag)
		}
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
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer+1))
	if err != nil {
		return err
	}
	if len(b) > maxAnswer {
		// Never a part of an answer: it does not parse, and kept with
		// its ETag it would be what every later read gets.
		return fmt.Errorf("%s %s: the answer is larger than %d MiB", method, path, maxAnswer>>20)
	}
	if resp.StatusCode == http.StatusNotModified && prev.etag != "" {
		b = prev.body
	} else if resp.StatusCode/100 == 2 && method == http.MethodGet {
		if et := resp.Header.Get("ETag"); et != "" {
			g.mu.Lock()
			if g.etags == nil {
				g.etags = map[string]cached{}
			}
			if _, kept := g.etags[key]; !kept && len(g.etags) >= maxCached {
				// Any one: an answer not kept only costs a read
				// that counts. URLs come and go with pull requests
				// and commits, so the cache would only grow.
				for k := range g.etags {
					delete(g.etags, k)
					break
				}
			}
			g.etags[key] = cached{etag: et, body: b}
			g.mu.Unlock()
		}
	}
	if (resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests) &&
		(resp.Header.Get("X-RateLimit-Remaining") == "0" || resp.Header.Get("Retry-After") != "") {
		reset := time.Now().Add(time.Minute)
		if sec, err := strconv.ParseInt(resp.Header.Get("Retry-After"), 10, 64); err == nil {
			reset = time.Now().Add(time.Duration(sec) * time.Second)
		} else if unix, err := strconv.ParseInt(resp.Header.Get("X-RateLimit-Reset"), 10, 64); err == nil {
			reset = time.Unix(unix, 0)
		}
		return &RateLimitError{Reset: reset}
	}
	if resp.StatusCode == http.StatusNotFound {
		return fmt.Errorf("%s %s: %w", method, path, errNotFound)
	}
	if resp.StatusCode/100 != 2 && !(resp.StatusCode == http.StatusNotModified && prev.etag != "") {
		msg := strings.TrimSpace(string(b))
		if len(msg) > 200 {
			msg = msg[:200]
		}
		return &StatusError{Code: resp.StatusCode, text: fmt.Sprintf("%s %s: %s: %s", method, path, resp.Status, msg)}
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(b, out); err != nil {
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	return nil
}

// List reads every page of a list endpoint into a slice (see Do).
func List[T any](ctx context.Context, g *GitHub, repo, path string) ([]T, error) {
	return list[T](ctx, g, repo, path)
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
	Number   int    `json:"number"`
	State    string `json:"state"`
	Draft    bool   `json:"draft"`
	Merged   bool   `json:"merged"`
	Title    string `json:"title"`
	MergedAt string `json:"merged_at"`
	// MergeCommitSHA is the commit a merged pull request left on its base
	// (the merge commit, or the squashed or last rebased commit).
	MergeCommitSHA string `json:"merge_commit_sha"`
	// Mergeable is null while GitHub has not computed it yet.
	Mergeable      *bool  `json:"mergeable"`
	MergeableState string `json:"mergeable_state"`
	Body           string `json:"body"`
	ChangedFiles   int    `json:"changed_files"`
	User           ghUser `json:"user"`
	Base           struct {
		Ref  string `json:"ref"`
		Repo struct {
			FullName      string `json:"full_name"`
			DefaultBranch string `json:"default_branch"`
		} `json:"repo"`
	} `json:"base"`
	Head struct {
		SHA  string `json:"sha"`
		Ref  string `json:"ref"`
		Repo struct {
			FullName string `json:"full_name"`
		} `json:"repo"`
	} `json:"head"`
}

func (p ghPull) state() string {
	switch {
	case p.Merged:
		return StateMerged
	case p.State == "open":
		return StateOpen
	default:
		return StateClosed
	}
}

// State reads whether pull request n of repo is open, merged or closed.
func (g *GitHub) State(ctx context.Context, repo string, n int) (string, error) {
	p, err := g.pull(ctx, repo, n)
	if err != nil {
		return "", err
	}
	return p.state(), nil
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

// Pulls lists pull requests of repo in state (open, closed or all), the
// latest updated first, at most limit of them. It reads pages of at most
// 100 and stops once limit are filled.
func (g *GitHub) Pulls(ctx context.Context, repo, state string, limit int) ([]int, error) {
	out := []int{}
	perPage := min(limit, 100)
	if perPage < 1 {
		return out, nil
	}
	path := "/repos/" + repo + "/pulls?sort=updated&direction=desc&state=" + url.QueryEscape(state) + "&per_page=" + strconv.Itoa(perPage)
	for page := 1; len(out) < limit; page++ {
		if page > maxPages {
			return nil, fmt.Errorf("GET %s: more than %d pages", path, maxPages)
		}
		var got []ghPull
		if err := g.do(ctx, repo, http.MethodGet, path+"&page="+strconv.Itoa(page), nil, &got); err != nil {
			return nil, err
		}
		for _, p := range got {
			if len(out) == limit {
				break
			}
			out = append(out, p.Number)
		}
		if len(got) < perPage {
			break
		}
	}
	return out, nil
}

// Comment posts a comment on pull request n's head sha, as a review that
// decides nothing.
func (g *GitHub) Comment(ctx context.Context, repo string, n int, sha, body string) error {
	return g.do(ctx, repo, http.MethodPost, "/repos/"+repo+"/pulls/"+strconv.Itoa(n)+"/reviews", map[string]any{"commit_id": sha, "event": "COMMENT", "body": body}, nil)
}

// StatusError is an answer that refuses the request, other than a rate
// limit or 404.
type StatusError struct {
	// Code is the answer's HTTP status.
	Code int
	text string
}

func (e *StatusError) Error() string { return e.text }

// IsUnprocessable reports whether GitHub refused what the request said
// (422): sending the same again fails the same way.
func IsUnprocessable(err error) bool {
	var s *StatusError
	return errors.As(err, &s) && s.Code == http.StatusUnprocessableEntity
}

// Review posts one review of pull request n on commit sha: event is
// APPROVE, REQUEST_CHANGES or COMMENT, and comments are on lines of the
// new side of the diff.
func (g *GitHub) Review(ctx context.Context, repo string, n int, sha, event, body string, comments []LineComment) error {
	req := map[string]any{"commit_id": sha, "event": event, "body": body}
	if len(comments) > 0 {
		cs := make([]map[string]any, 0, len(comments))
		for _, c := range comments {
			cs = append(cs, map[string]any{"path": c.Path, "line": c.Line, "side": "RIGHT", "body": c.Body})
		}
		req["comments"] = cs
	}
	return g.do(ctx, repo, http.MethodPost, "/repos/"+repo+"/pulls/"+strconv.Itoa(n)+"/reviews", req, nil)
}

// ThreadComment is a comment on a line of a pull request's diff.
type ThreadComment struct {
	// Author is the login of who wrote it.
	Author string
	// Pull is the number of the pull request it is on.
	Pull int
	// Reply says that it answers another comment: a thread is replied to
	// at its first comment.
	Reply bool
}

// ThreadComment reads the line comment id of repo.
func (g *GitHub) ThreadComment(ctx context.Context, repo string, id int64) (ThreadComment, error) {
	var c struct {
		User struct {
			Login string `json:"login"`
		} `json:"user"`
		PullRequestURL string `json:"pull_request_url"`
		InReplyTo      int64  `json:"in_reply_to_id"`
	}
	if err := g.doFresh(ctx, repo, "/repos/"+repo+"/pulls/comments/"+strconv.FormatInt(id, 10), &c); err != nil {
		return ThreadComment{}, err
	}
	// .../repos/<owner>/<name>/pulls/<n>
	n, _ := strconv.Atoi(c.PullRequestURL[strings.LastIndex(c.PullRequestURL, "/")+1:])
	return ThreadComment{Author: c.User.Login, Pull: n, Reply: c.InReplyTo != 0}, nil
}

// Reply answers the thread that line comment id of pull request n starts.
func (g *GitHub) Reply(ctx context.Context, repo string, n int, id int64, body string) error {
	return g.do(ctx, repo, http.MethodPost, "/repos/"+repo+"/pulls/"+strconv.Itoa(n)+"/comments/"+strconv.FormatInt(id, 10)+"/replies", map[string]any{"body": body}, nil)
}

// LineComment is a review's comment on a line of the diff.
type LineComment struct {
	Path string
	Line int
	Body string
}

// ReviewComments reads review id's line comments on pull request n.
func (g *GitHub) ReviewComments(ctx context.Context, repo string, n int, id int64) ([]LineComment, error) {
	cs, err := list[struct {
		Path         string `json:"path"`
		Line         int    `json:"line"`
		OriginalLine int    `json:"original_line"`
		Body         string `json:"body"`
	}](ctx, g, repo, "/repos/"+repo+"/pulls/"+strconv.Itoa(n)+"/reviews/"+strconv.FormatInt(id, 10)+"/comments")
	if err != nil {
		return nil, err
	}
	out := make([]LineComment, 0, len(cs))
	for _, c := range cs {
		line := c.Line
		if line == 0 { // outdated: the line it was made on
			line = c.OriginalLine
		}
		out = append(out, LineComment{Path: c.Path, Line: line, Body: c.Body})
	}
	return out, nil
}

// RequestReview asks login for a review of pull request n.
func (g *GitHub) RequestReview(ctx context.Context, repo string, n int, login string) error {
	return g.do(ctx, repo, http.MethodPost, "/repos/"+repo+"/pulls/"+strconv.Itoa(n)+"/requested_reviewers", map[string]any{"reviewers": []string{login}}, nil)
}

// Head returns pull request n's head commit.
func (g *GitHub) Head(ctx context.Context, repo string, n int) (string, error) {
	p, err := g.pull(ctx, repo, n)
	return p.Head.SHA, err
}

// Position is where a pull request stands: its state, what it would merge
// into what, and how often either moved. Two that are equal, read at two
// times, say that neither moved between them, also not away and back.
type Position struct {
	State, Head, Base string
	// BaseChanges and HeadRewrites are PullRequest's.
	BaseChanges, HeadRewrites int
}

// Position reads where pull request n of repo stands now.
func (g *GitHub) Position(ctx context.Context, repo string, n int) (Position, error) {
	p, err := g.pullFresh(ctx, repo, n)
	if err != nil {
		return Position{}, err
	}
	s := Position{State: p.state(), Head: p.Head.SHA, Base: p.Base.Ref}
	events, err := list[struct {
		Event string `json:"event"`
	}](ctx, g, repo, "/repos/"+repo+"/issues/"+strconv.Itoa(n)+"/timeline")
	if err != nil {
		return Position{}, err
	}
	for _, e := range events {
		switch e.Event {
		case "base_ref_changed", "automatic_base_change_succeeded":
			s.BaseChanges++
		case "head_ref_force_pushed":
			s.HeadRewrites++
		}
	}
	return s, nil
}

func (g *GitHub) pull(ctx context.Context, repo string, n int) (ghPull, error) {
	var p ghPull
	err := g.do(ctx, repo, http.MethodGet, "/repos/"+repo+"/pulls/"+strconv.Itoa(n), nil, &p)
	return p, err
}

// pullFresh is pull without the ETag cache.
func (g *GitHub) pullFresh(ctx context.Context, repo string, n int) (ghPull, error) {
	var p ghPull
	err := g.doFresh(ctx, repo, "/repos/"+repo+"/pulls/"+strconv.Itoa(n), &p)
	return p, err
}

// errNotFound is returned for an answer of 404.
var errNotFound = errors.New("not found")

// IsNotFound reports whether err is GitHub's answer that there is no such
// thing (or none the token may see).
func IsNotFound(err error) bool { return errors.Is(err, errNotFound) }

// errMoved is returned when a pull request's head or base moved while it
// was read.
var errMoved = errors.New("the head commit or the base moved while the pull request was read")

// ghFile is a changed file as GitHub lists it, for a pull request or a
// comparison.
type ghFile struct {
	Filename         string `json:"filename"`
	PreviousFilename string `json:"previous_filename"`
	Status           string `json:"status"`
	Additions        int    `json:"additions"`
	Deletions        int    `json:"deletions"`
	// ContentsURL ends in ?ref=<commit>: the head the list was made for,
	// except for a removed file, which the head does not have.
	ContentsURL string `json:"contents_url"`
}

// at is the commit f is listed at, or "" when f does not tell.
func (f ghFile) at() string {
	u, err := url.Parse(f.ContentsURL)
	if err != nil {
		return ""
	}
	return u.Query().Get("ref")
}

// maxCompareFiles is how many files a comparison lists at most.
const maxCompareFiles = 300

// filesAtHead lists the files pr changes, at pr.HeadSHA. GitHub lists the
// files of whatever the head is at that moment. The head may leave and come
// back between the two reads of it in PullRequest, so that the head is the
// same before and after says nothing of the list: each file tells the commit
// it was listed at. A page of removed files only does not, and the files
// are then read from the comparison with the commit itself.
func (g *GitHub) filesAtHead(ctx context.Context, repo string, pr PullRequest) ([]ghFile, error) {
	files, err := list[ghFile](ctx, g, repo, "/repos/"+repo+"/pulls/"+strconv.Itoa(pr.Number)+"/files")
	if err != nil {
		return nil, err
	}
	told := true
	for page := range slices.Chunk(files, 100) { // as list reads them
		tells := false
		for _, f := range page {
			if f.Status == "removed" {
				continue
			}
			if at := f.at(); at != pr.HeadSHA {
				return nil, fmt.Errorf("the changed files were listed at %q, not at the head commit %s", at, pr.HeadSHA)
			}
			tells = true
		}
		told = told && tells
	}
	if told {
		return files, nil
	}
	var cmp struct {
		Files []ghFile `json:"files"`
	}
	if err := g.do(ctx, repo, http.MethodGet, "/repos/"+repo+"/compare/"+url.PathEscape(pr.Base)+"..."+url.PathEscape(pr.HeadSHA)+"?per_page=1", nil, &cmp); err != nil {
		return nil, err
	}
	if len(cmp.Files) >= maxCompareFiles {
		return nil, fmt.Errorf("cannot tell which commit the changed files were listed at: the comparison lists %d files or more", maxCompareFiles)
	}
	return cmp.Files, nil
}

// PullRequest reads what the gate decides on. Everything is read for one
// head commit and one base: if either moves meanwhile, it fails with
// errMoved, and the next round reads it again.
func (g *GitHub) PullRequest(ctx context.Context, repo string, n int) (PullRequest, error) {
	p, err := g.pull(ctx, repo, n)
	if err != nil {
		return PullRequest{}, err
	}
	if !strings.EqualFold(p.Base.Repo.FullName, repo) {
		return PullRequest{}, fmt.Errorf("#%d is of %s, not %s", n, p.Base.Repo.FullName, repo)
	}
	pr := PullRequest{
		Number: p.Number, Repo: p.Base.Repo.FullName, State: p.state(), Draft: p.Draft, Author: p.User.Login, Base: p.Base.Ref,
		DefaultBranch: p.Base.Repo.DefaultBranch, HeadSHA: p.Head.SHA, HeadRef: p.Head.Ref, HeadRepo: p.Head.Repo.FullName, Body: p.Body,
		ChangedFiles: p.ChangedFiles, FilesAt: p.Head.SHA,
	}
	files, err := g.filesAtHead(ctx, repo, pr)
	if err != nil {
		return PullRequest{}, err
	}
	for _, f := range files {
		pr.Changes = append(pr.Changes, FileChange{f.Filename, f.PreviousFilename, f.Status, f.Additions, f.Deletions})
		pr.Files = append(pr.Files, f.Filename)
		if f.PreviousFilename != "" {
			pr.Files = append(pr.Files, f.PreviousFilename)
		}
	}
	reviews, err := list[struct {
		ID          int64     `json:"id"`
		User        ghUser    `json:"user"`
		State       string    `json:"state"`
		CommitID    string    `json:"commit_id"`
		SubmittedAt time.Time `json:"submitted_at"`
	}](ctx, g, repo, "/repos/"+repo+"/pulls/"+strconv.Itoa(n)+"/reviews")
	if err != nil {
		return PullRequest{}, err
	}
	events, err := list[struct {
		Event             string `json:"event"`
		Actor             ghUser `json:"actor"`
		RequestedReviewer ghUser `json:"requested_reviewer"`
		DismissedReview   struct {
			ReviewID int64  `json:"review_id"`
			State    string `json:"state"`
		} `json:"dismissed_review"`
		ID        int64     `json:"id"`
		User      ghUser    `json:"user"` // of a reviewed event
		State     string    `json:"state"`
		CommitID  string    `json:"commit_id"`
		Body      string    `json:"body"`
		CreatedAt time.Time `json:"created_at"`
	}](ctx, g, repo, "/repos/"+repo+"/issues/"+strconv.Itoa(n)+"/timeline")
	if err != nil {
		return PullRequest{}, err
	}
	// A review is of what the pull request would merge into the base it
	// had then. One made before the base was last changed is of another
	// diff, with the same head: it stays in the record, on no commit, so
	// that nothing takes it for a review of the head. The timeline is in
	// the order things happened; the time is for a review it does not
	// hold.
	var rebased time.Time
	old := map[int64]bool{}
	for _, e := range events {
		switch e.Event {
		case "base_ref_changed", "automatic_base_change_succeeded":
			pr.BaseChanges++
			rebased = e.CreatedAt
			pr.BaseChangedAt = e.CreatedAt
			for _, t := range pr.Talk {
				if t.ReviewID != 0 {
					old[t.ReviewID] = true
				}
			}
			for i := range pr.Talk {
				pr.Talk[i].CommitID = ""
			}
		case "head_ref_force_pushed":
			pr.HeadRewrites++
		case "review_requested":
			pr.Requests = append(pr.Requests, ReviewRequest{Actor: e.Actor.Login, Requested: e.RequestedReviewer.Login})
		case "review_dismissed":
			pr.Dismissals = append(pr.Dismissals, Dismissal{Actor: e.Actor.Login, ReviewID: e.DismissedReview.ReviewID, WasState: e.DismissedReview.State})
		case "reviewed":
			if !strings.EqualFold(e.State, "pending") {
				pr.Talk = append(pr.Talk, Talk{Login: e.User.Login, State: strings.ToUpper(e.State), CommitID: e.CommitID, Body: e.Body, ReviewID: e.ID})
			}
		case "commented":
			pr.Talk = append(pr.Talk, Talk{Login: e.Actor.Login, Body: e.Body})
		}
	}
	for _, r := range reviews {
		if r.State == "PENDING" {
			continue // a draft review, which only its author sees
		}
		commit := r.CommitID
		if old[r.ID] || pr.BaseChanges > 0 && !r.SubmittedAt.After(rebased) {
			commit = ""
			if r.State == "APPROVED" {
				pr.OldApprovals++
			}
		}
		pr.Reviews = append(pr.Reviews, Review{Login: r.User.Login, State: r.State, CommitID: commit, ID: r.ID})
	}
	var reactions []struct {
		ID      int64  `json:"id"`
		User    ghUser `json:"user"`
		Content string `json:"content"`
	}
	if g.Reactions {
		// Between the two reads of the head: a +1 is read with the head
		// it was given on (state.Store.GateSee).
		if reactions, err = list[struct {
			ID      int64  `json:"id"`
			User    ghUser `json:"user"`
			Content string `json:"content"`
		}](ctx, g, repo, "/repos/"+repo+"/issues/"+strconv.Itoa(n)+"/reactions?content=%2B1"); err != nil {
			return PullRequest{}, err
		}
	}
	for _, r := range reactions {
		if r.Content != "+1" {
			continue
		}
		if pr.PlusOnes == nil {
			pr.PlusOnes = map[string][]int64{}
		}
		login := strings.ToLower(r.User.Login)
		pr.PlusOnes[login] = append(pr.PlusOnes[login], r.ID)
	}
	if pr.CIOK, pr.OldCI, err = g.ciPassed(ctx, repo, pr); err != nil {
		return PullRequest{}, err
	}
	again, err := g.pull(ctx, repo, n)
	if err != nil {
		return PullRequest{}, err
	}
	if again.Head.SHA != pr.HeadSHA || again.Base.Ref != pr.Base {
		return PullRequest{}, errMoved
	}
	pr.Merged = func(dep int) (bool, error) {
		d, err := g.pull(ctx, repo, dep)
		if errors.Is(err, errNotFound) {
			return false, nil // no such pull request (an issue's number?): it never merges
		}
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
	DetailsURL string `json:"details_url"`
	App        struct {
		Slug string `json:"slug"`
	} `json:"app"`
	Output struct {
		Title   string `json:"title"`
		Summary string `json:"summary"`
	} `json:"output"`
}

// checkRuns reads every latest check run on sha, page by page: those named
// name, or all of them when name is empty.
func (g *GitHub) checkRuns(ctx context.Context, repo, sha, name string) ([]checkRun, error) {
	path := "/repos/" + repo + "/commits/" + sha + "/check-runs?filter=latest"
	if name != "" {
		path += "&check_name=" + url.QueryEscape(name)
	}
	var all []checkRun
	for page := 1; ; page++ {
		if page > maxPages {
			return nil, fmt.Errorf("check runs of %s: more than %d pages", sha, maxPages)
		}
		var got struct {
			CheckRuns []checkRun `json:"check_runs"`
		}
		if err := g.do(ctx, repo, http.MethodGet, path+"&per_page=100&page="+strconv.Itoa(page), nil, &got); err != nil {
			return nil, err
		}
		all = append(all, got.CheckRuns...)
		if len(got.CheckRuns) < 100 {
			return all, nil
		}
	}
}

// CheckRun is a check run as the API returns it.
type CheckRun = checkRun

// CheckRuns reads every latest check run on sha: those named name, or all
// of them when name is empty (see Do).
func (g *GitHub) CheckRuns(ctx context.Context, repo, sha, name string) ([]CheckRun, error) {
	return g.checkRuns(ctx, repo, sha, name)
}

// ciPassed reports whether the CI App's check passed on pr's head: there is
// one, and every latest run of it (one per workflow run) succeeded. With
// CIWorkflow, a check run that is not a job of the pull request's own CI
// run is not the CI check at all (ciJobs). When no check counts, old says why
// one that is there does not, if it is one of the pull request's CI.
func (g *GitHub) ciPassed(ctx context.Context, repo string, pr PullRequest) (ok bool, old string, err error) {
	runs, err := g.checkRuns(ctx, repo, pr.HeadSHA, g.CICheck)
	if err != nil {
		return false, "", err
	}
	var jobs map[int64]string
	seen := false
	for _, r := range runs {
		if r.App.Slug != g.CIApp {
			continue
		}
		if g.CIWorkflow != "" {
			// Read only when a check is there: most rounds of a pull
			// request whose CI has not ended cost no more than before.
			if jobs == nil {
				if jobs, err = g.ciJobs(ctx, repo, pr); err != nil {
					return false, "", err
				}
			}
			why, known := jobs[r.ID]
			if why != "" {
				old = why
				continue
			}
			if !known {
				g.logger().Warn("a check with the CI check's name is not a job of the pull request's CI workflow run: it does not count", "repo", repo, "pr", pr.Number, "sha", pr.HeadSHA, "check_run", r.ID)
				continue
			}
		}
		seen = true
		if r.Status != "completed" || r.Conclusion != "success" {
			return false, "", nil
		}
	}
	if seen {
		old = ""
	}
	return seen, old, nil
}

// ciJobs are the ids of the jobs named CICheck in the runs of the CI
// workflow that a pull_request event of pr made on its head. A job's id is
// its check run's id.
//
// The name and the App of a check run say little: any workflow run's token
// with checks: write makes a check run of any name on any commit of the
// repository, and it is github-actions's. So does a job named CICheck in
// another workflow, or in a run that another event made (a push of a
// branch, whose workflow file is that branch's). Only a job of a run can
// be listed here, and the run tells its workflow, its event and its pull
// request.
//
// A run is of the merge into the base the pull request had when it was made.
// The value of a job is why its run does not count for the base pr has now,
// or "" when it does.
func (g *GitHub) ciJobs(ctx context.Context, repo string, pr PullRequest) (map[int64]string, error) {
	workflow, err := CIWorkflowGlob(g.CIWorkflow)
	if err != nil {
		return nil, err
	}
	var got struct {
		TotalCount int `json:"total_count"`
		Runs       []struct {
			ID           int64     `json:"id"`
			Path         string    `json:"path"`
			Event        string    `json:"event"`
			HeadSHA      string    `json:"head_sha"`
			HeadBranch   string    `json:"head_branch"`
			CreatedAt    time.Time `json:"created_at"`
			PullRequests []struct {
				Number int `json:"number"`
			} `json:"pull_requests"`
			HeadRepository struct {
				FullName string `json:"full_name"`
			} `json:"head_repository"`
		} `json:"workflow_runs"`
	}
	path := "/repos/" + repo + "/actions/runs?event=pull_request&per_page=100&head_sha=" + url.QueryEscape(pr.HeadSHA)
	if err := g.do(ctx, repo, http.MethodGet, path, nil, &got); err != nil {
		return nil, fmt.Errorf("read the workflow runs of %s (the gate's token needs actions: read): %w", pr.HeadSHA, err)
	}
	if got.TotalCount > len(got.Runs) {
		return nil, fmt.Errorf("%s has %d workflow runs of pull_request events: more than one page", pr.HeadSHA, got.TotalCount)
	}
	fork := !strings.EqualFold(pr.HeadRepo, repo)
	jobs := map[int64]string{}
	var others []otherPull
	read := false
	for _, r := range got.Runs {
		// A run's path may end in @ref (a reusable or dynamic workflow).
		p, _, _ := strings.Cut(r.Path, "@")
		if r.Event != "pull_request" || r.HeadSHA != pr.HeadSHA || !workflow.Match(p) {
			continue
		}
		// The run is of this pull request, not of another one with the
		// same head (whose base, and so whose workflow file, may differ).
		// GitHub lists no pull request for a run of a fork's: the head's
		// repository and branch tell it then.
		if r.HeadBranch != pr.HeadRef {
			continue
		}
		mine := false
		if fork {
			mine = pr.HeadRepo != "" && strings.EqualFold(r.HeadRepository.FullName, pr.HeadRepo)
		} else {
			for _, of := range r.PullRequests {
				mine = mine || of.Number == pr.Number
			}
		}
		if !mine {
			continue
		}
		if !read {
			if others, err = g.othersOfBranch(ctx, repo, pr); err != nil {
				return nil, err
			}
			read = true
		}
		// A re-run keeps the time and the merge of the run it repeats. A run
		// of an event from seconds before the change may be made after it;
		// the run that the change itself makes (the type edited) then has to
		// pass too, as every run that counts has.
		why := ""
		if pr.BaseChanges > 0 && !r.CreatedAt.After(pr.BaseChangedAt) {
			why = fmt.Sprintf("CI ran before the base was changed to %s: it has to run again (the CI workflow's pull_request needs the type edited)", pr.Base)
		}
		for _, o := range others {
			if o.mayHaveMade(r.CreatedAt) {
				do := "push a commit"
				if o.ClosedAt == nil {
					do = fmt.Sprintf("close #%d and push a commit", o.Number)
				}
				why = fmt.Sprintf("the CI run may be of #%d, which has the same branch and may have another base: %s", o.Number, do)
			}
		}
		var list struct {
			TotalCount int `json:"total_count"`
			Jobs       []struct {
				ID   int64  `json:"id"`
				Name string `json:"name"`
			} `json:"jobs"`
		}
		if err := g.do(ctx, repo, http.MethodGet, "/repos/"+repo+"/actions/runs/"+strconv.FormatInt(r.ID, 10)+"/jobs?filter=latest&per_page=100", nil, &list); err != nil {
			return nil, fmt.Errorf("read the jobs of workflow run %d (the gate's token needs actions: read): %w", r.ID, err)
		}
		if list.TotalCount > len(list.Jobs) {
			return nil, fmt.Errorf("workflow run %d has %d jobs: more than one page", r.ID, list.TotalCount)
		}
		for _, j := range list.Jobs {
			if j.Name == g.CICheck {
				jobs[j.ID] = why
			}
		}
	}
	return jobs, nil
}

// otherPull is another pull request with the same head branch.
type otherPull struct {
	Number    int        `json:"number"`
	CreatedAt time.Time  `json:"created_at"`
	ClosedAt  *time.Time `json:"closed_at"`
}

// runDelay is how long after its event a workflow run may be made.
const runDelay = time.Minute

// mayHaveMade reports whether a run made at t may be of an event of o: o was
// open then, or was closed just before.
func (o otherPull) mayHaveMade(t time.Time) bool {
	return !t.Before(o.CreatedAt) && (o.ClosedAt == nil || !t.After(o.ClosedAt.Add(runDelay)))
}

// othersOfBranch lists the other pull requests, open or closed, from pr's
// head branch. A run lists the open pull requests with its head, not the one
// whose event made it, so a run of one of these, against its own base, looks
// like a run of pr.
func (g *GitHub) othersOfBranch(ctx context.Context, repo string, pr PullRequest) ([]otherPull, error) {
	owner, _, _ := strings.Cut(pr.HeadRepo, "/")
	all, err := list[otherPull](ctx, g, repo, "/repos/"+repo+"/pulls?state=all&head="+url.QueryEscape(owner+":"+pr.HeadRef))
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(all, func(o otherPull) bool { return o.Number == pr.Number }), nil
}

// Passed reports whether the gate's latest check on sha has passed.
func (g *GitHub) Passed(ctx context.Context, repo, sha string) (bool, error) {
	mine, err := g.mine(ctx, repo, sha)
	if err != nil || mine == nil {
		return false, err
	}
	return mine.Status == "completed" && mine.Conclusion == "success", nil
}

// mine is the gate App's latest check run on sha, or nil.
func (g *GitHub) mine(ctx context.Context, repo, sha string) (*checkRun, error) {
	runs, err := g.checkRuns(ctx, repo, sha, CheckName)
	if err != nil {
		return nil, err
	}
	for i := range runs {
		if runs[i].App.Slug == g.App {
			return &runs[i], nil
		}
	}
	return nil, nil
}

// Report sets the gate's check on sha to d, changing it only when it
// differs. A check that passed and no longer does is replaced by a new one:
// GitHub takes the latest check run of a name. A pass is a new run too, never
// the waiting run completed as a success: GitHub's auto-merge did not merge
// pull requests whose waiting run was (yagihash/rivus-bench#160, #175), and
// merged those that got a new run. The
// waiting run is closed as cancelled first, a second before the pass, so
// that no run of the gate is left unfinished and the pass is the latest.
func (g *GitHub) Report(ctx context.Context, repo, sha string, d Decision) (bool, error) {
	mine, err := g.mine(ctx, repo, sha)
	if err != nil {
		return false, err
	}
	title, summary := describe(d)
	body := map[string]any{"output": map[string]string{"title": title, "summary": summary}}
	now := time.Now().UTC().Truncate(time.Second)
	if d.Pass {
		body["status"], body["conclusion"] = "completed", "success"
		body["completed_at"] = now.Format(time.RFC3339)
	} else {
		body["status"] = "in_progress"
	}
	switch {
	case mine != nil && mine.Output.Title == title && mine.Output.Summary == summary &&
		(mine.Status == "completed") == d.Pass && (!d.Pass || mine.Conclusion == "success"):
		return false, nil // as it is
	case mine != nil && mine.Status != "completed" && !d.Pass:
		return true, g.do(ctx, repo, http.MethodPatch, "/repos/"+repo+"/check-runs/"+strconv.FormatInt(mine.ID, 10), body, nil)
	default:
		if mine != nil && mine.Status != "completed" {
			// A failed close leaves the waiting run, which fails the
			// check: the pass is tried again next round.
			closed := map[string]any{"status": "completed", "conclusion": "cancelled", "completed_at": now.Add(-time.Second).Format(time.RFC3339),
				"output": map[string]string{"title": "Replaced by a new run", "summary": "The gate passed this commit in a new check run."}}
			if err := g.do(ctx, repo, http.MethodPatch, "/repos/"+repo+"/check-runs/"+strconv.FormatInt(mine.ID, 10), closed, nil); err != nil {
				return false, err
			}
		}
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
	if d.PlusOne {
		b.WriteString("\nThe user's +1 on the description stands for their approval of this head.\n")
		if len(d.IgnoredStops) > 0 {
			b.WriteString("\nStops not looked at for this pull request, because of the +1:\n\n")
			// The sources only: a reason may change from round to round,
			// and the check would be reported again each time.
			for _, st := range d.IgnoredStops {
				fmt.Fprintf(&b, "- %s\n", st.Source)
			}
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

// clip cuts s to n bytes at most, between characters.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n - 3
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "..."
}

// PullMergeable reads whether pull request n of repo merges into its
// base: nil while GitHub has not computed it (it does so lazily), false
// for a conflict. state is GitHub's mergeable_state (dirty is a conflict,
// behind is not), and base is the branch the pull request targets.
//
// The read skips the ETag cache: GitHub computes mergeable after the first
// read, and a cached answer of null would be confirmed by 304 as long as
// the pull request itself did not change.
func (g *GitHub) PullMergeable(ctx context.Context, repo string, n int) (mergeable *bool, state, base string, err error) {
	p, err := g.pullFresh(ctx, repo, n)
	if err != nil {
		return nil, "", "", err
	}
	return p.Mergeable, p.MergeableState, p.Base.Ref, nil
}

// MergeBase reads the merge base of base (a branch of repo) and commit.
func (g *GitHub) MergeBase(ctx context.Context, repo, base, commit string) (string, error) {
	var cmp struct {
		MergeBase struct {
			SHA string `json:"sha"`
		} `json:"merge_base_commit"`
	}
	if err := g.do(ctx, repo, http.MethodGet, "/repos/"+repo+"/compare/"+url.PathEscape(base)+"..."+url.PathEscape(commit)+"?per_page=1", nil, &cmp); err != nil {
		return "", err
	}
	if cmp.MergeBase.SHA == "" {
		return "", errors.New("the comparison has no merge base")
	}
	return cmp.MergeBase.SHA, nil
}

// MergedPull is a pull request that was merged.
type MergedPull struct {
	Number int
	Title  string
}

// MergedSinceMergeBase lists the pull requests merged into base after the
// merge base of base and head (a branch of repo), the latest first, at
// most limit of them.
//
// It is exact for the pull requests it looks at: the commits between the
// merge base and base's head are read from the comparison, and a closed
// pull request counts when its merge commit is one of them. It looks only
// at the 100 closed pull requests into base that were updated last, so a
// pull request that went in long ago, and was not touched since, may be
// missing from a branch that fell far behind.
func (g *GitHub) MergedSinceMergeBase(ctx context.Context, repo, base, head string, limit int) ([]MergedPull, error) {
	var cmp struct {
		MergeBase struct {
			SHA string `json:"sha"`
		} `json:"merge_base_commit"`
	}
	// A branch name may hold a slash. The compare endpoint takes it
	// percent-encoded (checked against api.github.com, which answers the
	// same for the encoded and the plain form).
	if err := g.do(ctx, repo, http.MethodGet, "/repos/"+repo+"/compare/"+url.PathEscape(base)+"..."+url.PathEscape(head)+"?per_page=1", nil, &cmp); err != nil {
		return nil, err
	}
	if cmp.MergeBase.SHA == "" {
		return nil, errors.New("the comparison has no merge base")
	}
	onBase := map[string]bool{}
	for page := 1; ; page++ {
		if page > maxPages {
			return nil, fmt.Errorf("compare of %s: more than %d pages", base, maxPages)
		}
		var got struct {
			AheadBy int `json:"ahead_by"`
			Commits []struct {
				SHA string `json:"sha"`
			} `json:"commits"`
		}
		path := "/repos/" + repo + "/compare/" + cmp.MergeBase.SHA + "..." + url.PathEscape(base) + "?per_page=100&page=" + strconv.Itoa(page)
		if err := g.do(ctx, repo, http.MethodGet, path, nil, &got); err != nil {
			return nil, err
		}
		for _, c := range got.Commits {
			onBase[c.SHA] = true
		}
		if len(got.Commits) == 0 || len(onBase) >= got.AheadBy {
			break
		}
	}
	var closed []ghPull
	path := "/repos/" + repo + "/pulls?state=closed&sort=updated&direction=desc&per_page=100&base=" + url.QueryEscape(base)
	if err := g.do(ctx, repo, http.MethodGet, path, nil, &closed); err != nil {
		return nil, err
	}
	type merged struct {
		MergedPull
		at time.Time
	}
	var found []merged
	for _, p := range closed {
		at, err := time.Parse(time.RFC3339, p.MergedAt)
		if err != nil || !onBase[p.MergeCommitSHA] {
			continue
		}
		found = append(found, merged{MergedPull{Number: p.Number, Title: p.Title}, at})
	}
	sort.SliceStable(found, func(i, j int) bool { return found[i].at.After(found[j].at) })
	out := []MergedPull{}
	for _, m := range found {
		if len(out) == limit {
			break
		}
		out = append(out, m.MergedPull)
	}
	return out, nil
}

// BranchHead is the head of branch of repo, answered from the ETag cache
// when it did not change.
func (g *GitHub) BranchHead(ctx context.Context, repo, branch string) (string, error) {
	var ref struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if err := g.do(ctx, repo, "GET", "/repos/"+repo+"/git/ref/heads/"+url.PathEscape(branch), nil, &ref); err != nil {
		return "", err
	}
	if ref.Object.SHA == "" {
		return "", errors.New("no head")
	}
	return ref.Object.SHA, nil
}
