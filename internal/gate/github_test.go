package gate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/yagihash/cage/internal/testenv"
)

const repo = "o/r"

// fakeGitHub answers the gate's reads for one pull request, #7, and keeps
// the check runs it is sent.
type fakeGitHub struct {
	mu      sync.Mutex
	heads   []string // the head the pull request reports, one per read; the last repeats
	reads   int
	runs    []map[string]any
	patched []map[string]any
	auth    []string

	failTimeline bool
}

func (f *fakeGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.auth = append(f.auth, r.Header.Get("Authorization"))
	path := r.URL.Path
	page := r.URL.Query().Get("page")
	emptyAfterFirst := func(v any) {
		if page != "" && page != "1" {
			w.Write([]byte("[]"))
			return
		}
		json.NewEncoder(w).Encode(v)
	}
	switch {
	case r.Method == http.MethodGet && path == "/repos/o/r/pulls":
		emptyAfterFirst([]map[string]any{{"number": 7}})
	case r.Method == http.MethodGet && path == "/repos/o/r/pulls/7":
		head := f.heads[min(f.reads, len(f.heads)-1)]
		f.reads++
		json.NewEncoder(w).Encode(map[string]any{
			"number": 7, "state": "open", "draft": false, "body": "Depends-On: #5", "changed_files": 2,
			"user": map[string]any{"login": "yagihash-cage-developer[bot]"},
			"base": map[string]any{"ref": "main", "repo": map[string]any{"full_name": "o/r", "default_branch": "main"}},
			"head": map[string]any{"sha": head},
		})
	case r.Method == http.MethodGet && path == "/repos/o/r/pulls/5":
		json.NewEncoder(w).Encode(map[string]any{"number": 5, "merged": true})
	case path == "/repos/o/r/pulls/7/files":
		emptyAfterFirst([]map[string]any{{"filename": "a.go", "status": "modified", "additions": 3, "deletions": 1, "contents_url": contentsURL("a.go", head)}, {"filename": ".github/new.yml", "previous_filename": "docs/old.yml", "status": "renamed", "contents_url": contentsURL(".github/new.yml", head)}})
	case path == "/repos/o/r/pulls/7/reviews":
		emptyAfterFirst([]map[string]any{
			{"id": 3, "user": map[string]any{"login": user}, "state": "PENDING", "commit_id": head},
			{"id": 1, "user": map[string]any{"login": reviewer}, "state": "APPROVED", "commit_id": head},
			{"id": 2, "user": map[string]any{"login": user}, "state": "DISMISSED", "commit_id": "old"},
		})
	case path == "/repos/o/r/issues/7/reactions" && r.URL.Query().Get("content") == "+1":
		emptyAfterFirst([]map[string]any{
			{"id": 41, "user": map[string]any{"login": "YagiHash"}, "content": "+1"},
			{"id": 42, "user": map[string]any{"login": reviewer}, "content": "+1"},
		})
	case path == "/repos/o/r/issues/7/timeline" && f.failTimeline:
		http.Error(w, "boom", http.StatusInternalServerError)
	case path == "/repos/o/r/issues/7/timeline":
		emptyAfterFirst([]map[string]any{
			{"event": "review_requested", "actor": map[string]any{"login": reviewer}, "requested_reviewer": map[string]any{"login": user}},
			{"event": "review_dismissed", "actor": map[string]any{"login": user}, "dismissed_review": map[string]any{"review_id": 2, "state": "approved"}},
			{"event": "commented", "actor": map[string]any{"login": dev}, "body": "a note"},
			{"event": "reviewed", "user": map[string]any{"login": reviewer}, "state": "changes_requested", "commit_id": head, "body": "fix X"},
			{"event": "reviewed", "user": map[string]any{"login": user}, "state": "pending"},
		})
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/repos/o/r/commits/") && strings.HasSuffix(path, "/check-runs"):
		var out []map[string]any
		switch r.URL.Query().Get("check_name") {
		case "ci-ok":
			out = []map[string]any{
				{"id": 90, "name": "ci-ok", "status": "completed", "conclusion": "success", "app": map[string]any{"slug": "someone-else"}},
				{"id": 91, "name": "ci-ok", "status": "completed", "conclusion": "success", "app": map[string]any{"slug": "github-actions"}},
			}
		case CheckName:
			for i := len(f.runs) - 1; i >= 0; i-- { // the latest first
				out = append(out, f.runs[i])
			}
		}
		json.NewEncoder(w).Encode(map[string]any{"check_runs": out})
	case r.Method == http.MethodPost && path == "/repos/o/r/check-runs":
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		body["id"] = float64(100 + len(f.runs))
		body["app"] = map[string]any{"slug": "yagihash-cage-gate"}
		f.runs = append(f.runs, body)
		w.WriteHeader(http.StatusCreated)
		w.Write([]byte("{}"))
	case r.Method == http.MethodPatch && strings.HasPrefix(path, "/repos/o/r/check-runs/"):
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		f.patched = append(f.patched, body)
		for _, run := range f.runs {
			if path == "/repos/o/r/check-runs/"+strconv.FormatFloat(run["id"].(float64), 'f', -1, 64) {
				for k, v := range body {
					run[k] = v
				}
			}
		}
		w.Write([]byte("{}"))
	default:
		http.Error(w, "unexpected "+r.Method+" "+path, http.StatusNotFound)
	}
}

func newFake(t *testing.T, heads ...string) (*fakeGitHub, *GitHub) {
	t.Helper()
	testenv.NeedsPorts(t)
	f := &fakeGitHub{heads: heads}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return f, &GitHub{
		Base:       srv.URL,
		Token:      func(context.Context, string) (string, error) { return "the-gate-token", nil },
		HTTPClient: srv.Client(),
		App:        "yagihash-cage-gate", CIApp: "github-actions", CICheck: "ci-ok",
	}
}

func TestReadAPullRequest(t *testing.T) {
	f, g := newFake(t, head)
	pr, err := g.PullRequest(context.Background(), repo, 7)
	if err != nil {
		t.Fatal(err)
	}
	if pr.HeadSHA != head || pr.FilesAt != head || pr.Base != "main" || pr.DefaultBranch != "main" || pr.ChangedFiles != 2 || !pr.CIOK {
		t.Errorf("pr = %+v", pr)
	}
	if want := []string{"a.go", ".github/new.yml", "docs/old.yml"}; !slices.Equal(pr.Files, want) {
		t.Errorf("files = %v, want %v (a rename counts both paths)", pr.Files, want)
	}
	if want := []FileChange{{"a.go", "", "modified", 3, 1}, {".github/new.yml", "docs/old.yml", "renamed", 0, 0}}; !slices.Equal(pr.Changes, want) {
		t.Errorf("changes = %v, want %v", pr.Changes, want)
	}
	if !Requested(pr.Requests, reviewer, user) || len(pr.Dismissals) != 1 || pr.Dismissals[0].ReviewID != 2 || pr.Dismissals[0].WasState != "approved" || len(pr.Reviews) != 2 || pr.Reviews[1].ID != 2 {
		t.Errorf("requests %v, dismissals %v, reviews %v", pr.Requests, pr.Dismissals, pr.Reviews)
	}
	if len(pr.Talk) != 2 || pr.Talk[0] != (Talk{Login: dev, Body: "a note"}) || pr.Talk[1] != (Talk{Login: reviewer, State: "CHANGES_REQUESTED", CommitID: head, Body: "fix X"}) {
		t.Errorf("talk = %+v", pr.Talk)
	}
	if merged, err := pr.Merged(5); err != nil || !merged {
		t.Errorf("#5 merged = %v, %v", merged, err)
	}
	for _, a := range f.auth {
		if a != "Bearer the-gate-token" {
			t.Errorf("Authorization = %q", a)
		}
	}
}

func TestAHeadThatMovesIsReadAgain(t *testing.T) {
	_, g := newFake(t, head, "newer")
	if _, err := g.PullRequest(context.Background(), repo, 7); !errors.Is(err, errMoved) {
		t.Errorf("err = %v, want errMoved", err)
	}
}

func TestReport(t *testing.T) {
	ctx := context.Background()
	f, g := newFake(t, head)
	wait := Decision{Missing: []string{"the user has not approved the head commit"}, KeyFiles: []string{".github/new.yml"}, NeedsUser: true}
	pass := Decision{Pass: true}

	if changed, err := g.Report(ctx, repo, head, wait); err != nil || !changed || len(f.runs) != 1 {
		t.Fatalf("first report: %v %v, runs %d", changed, err, len(f.runs))
	}
	if r := f.runs[0]; r["status"] != "in_progress" || r["name"] != CheckName || r["head_sha"] != head {
		t.Errorf("run = %v", r)
	}
	if !strings.Contains(f.runs[0]["output"].(map[string]any)["summary"].(string), ".github/new.yml") {
		t.Errorf("the key files are not in the summary: %v", f.runs[0]["output"])
	}
	if changed, _ := g.Report(ctx, repo, head, wait); changed {
		t.Error("the same decision was reported again")
	}
	// Another wait on the same head updates the waiting run.
	again := Decision{Missing: []string{"the reviewer has not approved the head commit"}}
	if changed, err := g.Report(ctx, repo, head, again); err != nil || !changed || len(f.patched) != 1 || len(f.runs) != 1 {
		t.Fatalf("waiting for something else: %v %v, patched %v, runs %d", changed, err, f.patched, len(f.runs))
	}
	// A pass is a new completed run, not the waiting one completed as a
	// success: GitHub's auto-merge did not act on that. The waiting run is
	// closed first, as cancelled and earlier than the pass.
	if changed, err := g.Report(ctx, repo, head, pass); err != nil || !changed || len(f.patched) != 2 || len(f.runs) != 2 || f.runs[1]["conclusion"] != "success" || f.runs[1]["status"] != "completed" {
		t.Fatalf("passing: %v %v, patched %v, runs %v", changed, err, f.patched, f.runs)
	}
	if r := f.runs[0]; r["status"] != "completed" || r["conclusion"] != "cancelled" || r["completed_at"].(string) >= f.runs[1]["completed_at"].(string) {
		t.Errorf("the waiting run was not closed before the pass: %v, pass %v", r, f.runs[1])
	}
	if changed, _ := g.Report(ctx, repo, head, pass); changed {
		t.Error("the pass was reported again")
	}
	// A completed run cannot go back to waiting: a new run is made.
	if changed, err := g.Report(ctx, repo, head, wait); err != nil || !changed || len(f.runs) != 3 || f.runs[2]["status"] != "in_progress" {
		t.Errorf("waiting again: %v %v, runs %v", changed, err, f.runs)
	}
}

func TestOthersChecksAreNotTheGates(t *testing.T) {
	ctx := context.Background()
	f, g := newFake(t, head)
	f.runs = []map[string]any{{"id": float64(50), "name": CheckName, "status": "completed", "conclusion": "success", "app": map[string]any{"slug": "someone-else"}}}
	if _, err := g.Report(ctx, repo, head, Decision{Missing: []string{"x"}}); err != nil {
		t.Fatal(err)
	}
	if len(f.patched) != 0 || len(f.runs) != 2 {
		t.Errorf("another App's run was changed: patched %v, runs %d", f.patched, len(f.runs))
	}
}

func TestRoundReportsEachPullRequest(t *testing.T) {
	ctx := context.Background()
	f, g := newFake(t, head)
	var out strings.Builder
	r := &Runner{Gate: newGate(t, project), GitHub: g, Repositories: []string{repo}, Log: discard(), Out: &out}
	var told []Decision
	r.Notify = func(_ context.Context, rp string, pr PullRequest, d Decision) {
		if rp != repo || pr.Number != 7 || pr.HeadSHA != head {
			t.Errorf("told of %s#%d@%s", rp, pr.Number, pr.HeadSHA)
		}
		told = append(told, d)
	}
	if err := r.Round(ctx); err != nil {
		t.Fatal(err)
	}
	// .github/ changed and the reviewer asked for the user, who has not approved.
	if len(f.runs) != 1 || f.runs[0]["status"] != "in_progress" {
		t.Errorf("runs = %v", f.runs)
	}
	if len(told) != 1 || !told[0].NeedsUser || len(told[0].KeyFiles) == 0 {
		t.Errorf("told %v", told)
	}
	r.DryRun, f.runs = true, nil
	if err := r.Round(ctx); err != nil {
		t.Fatal(err)
	}
	if len(told) != 1 {
		t.Errorf("a dry run told: %v", told)
	}
	if len(f.runs) != 0 || !strings.Contains(out.String(), "o/r#7") || !strings.Contains(out.String(), "user has not approved") {
		t.Errorf("dry run: runs %v, out %q", f.runs, out.String())
	}
}

func discard() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func TestEveryCIRunMustPass(t *testing.T) {
	testenv.NeedsPorts(t)
	for name, c := range map[string]struct {
		runs []map[string]any
		want bool
	}{
		"one passed":            {[]map[string]any{{"status": "completed", "conclusion": "success", "app": map[string]any{"slug": "github-actions"}}}, true},
		"one of two failed":     {[]map[string]any{{"status": "completed", "conclusion": "success", "app": map[string]any{"slug": "github-actions"}}, {"status": "completed", "conclusion": "failure", "app": map[string]any{"slug": "github-actions"}}}, false},
		"one still running":     {[]map[string]any{{"status": "completed", "conclusion": "success", "app": map[string]any{"slug": "github-actions"}}, {"status": "in_progress", "app": map[string]any{"slug": "github-actions"}}}, false},
		"only another App's":    {[]map[string]any{{"status": "completed", "conclusion": "success", "app": map[string]any{"slug": "x"}}}, false},
		"none":                  {nil, false},
		"another App's failure": {[]map[string]any{{"status": "completed", "conclusion": "success", "app": map[string]any{"slug": "github-actions"}}, {"status": "completed", "conclusion": "failure", "app": map[string]any{"slug": "x"}}}, true},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			json.NewEncoder(w).Encode(map[string]any{"check_runs": c.runs})
		}))
		g := &GitHub{Base: srv.URL, Token: func(context.Context, string) (string, error) { return "t", nil }, HTTPClient: srv.Client(), CIApp: "github-actions", CICheck: "ci-ok"}
		got, err := g.ciPassed(context.Background(), repo, PullRequest{HeadSHA: head})
		srv.Close()
		if err != nil || got != c.want {
			t.Errorf("%s: %v, %v; want %v", name, got, err, c.want)
		}
	}
}

func TestConditionalRequestsAndTheRateLimit(t *testing.T) {
	testenv.NeedsPorts(t)
	calls, limited := 0, false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if limited {
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", "4102444800")
			http.Error(w, "rate limit exceeded", http.StatusForbidden)
			return
		}
		if r.Header.Get("If-None-Match") == `"v1"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"v1"`)
		w.Write([]byte(`{"head": {"sha": "abc123"}}`))
	}))
	defer srv.Close()
	g := &GitHub{Base: srv.URL, Token: func(context.Context, string) (string, error) { return "t", nil }, HTTPClient: srv.Client()}
	for i := 0; i < 2; i++ {
		if h, _, err := g.head(context.Background(), repo, 7); err != nil || h != head {
			t.Fatalf("read %d: %q, %v", i, h, err)
		}
	}
	limited = true
	_, _, err := g.head(context.Background(), repo, 7)
	var rl *RateLimitError
	if !errors.As(err, &rl) || rl.Reset.Year() != 2100 {
		t.Errorf("err = %v, want the rate limit until 2100", err)
	}
}

func TestAnUndecidablePullRequestDoesNotKeepItsPass(t *testing.T) {
	ctx := context.Background()
	f, g := newFake(t, head)
	f.runs = []map[string]any{{"id": float64(100), "name": CheckName, "status": "completed", "conclusion": "success", "app": map[string]any{"slug": "yagihash-cage-gate"},
		"output": map[string]any{"title": "May be merged", "summary": "Every condition is met.\n"}}}
	failing := &Runner{Gate: newGate(t, project), GitHub: g, Repositories: []string{repo}, Log: discard(), Out: io.Discard}
	failing.GitHub.Token = func(_ context.Context, _ string) (string, error) { return "the-gate-token", nil }
	// The timeline cannot be read: no decision.
	f.mu.Lock()
	f.failTimeline = true
	f.mu.Unlock()
	if err := failing.Round(ctx); err == nil {
		t.Fatal("a round that could not read the timeline passed")
	}
	if len(f.runs) != 2 || f.runs[1]["status"] != "in_progress" || !strings.Contains(f.runs[1]["output"].(map[string]any)["title"].(string), "could not decide") {
		t.Fatalf("runs = %v", f.runs)
	}
	// The check is public: it does not carry the error, which may hold a
	// path of the user's machine.
	out := f.runs[1]["output"].(map[string]any)
	if text := out["title"].(string) + out["summary"].(string); strings.Contains(text, "timeline") || strings.Contains(text, "/repos/") {
		t.Errorf("the check tells the error: %q", text)
	}
}

// A reset that is past, or seconds away, is still waited for a while:
// the next round would meet the same limit at once.
func TestTheRateLimitIsWaitedForAtLeastAWhile(t *testing.T) {
	now := time.Now()
	for name, c := range map[string]struct {
		reset time.Time
		want  time.Duration
	}{
		"past":       {now.Add(-time.Hour), minLimitWait},
		"now":        {now, minLimitWait},
		"in seconds": {now.Add(5 * time.Second), minLimitWait},
		"in an hour": {now.Add(time.Hour), time.Hour},
	} {
		if got := (&RateLimitError{Reset: c.reset}).Wait(now); got != c.want {
			t.Errorf("%s: waits %s, want %s", name, got, c.want)
		}
	}
}

func TestAMissingDependencyIsUnmerged(t *testing.T) {
	_, g := newFake(t, head)
	pr, err := g.PullRequest(context.Background(), repo, 7)
	if err != nil {
		t.Fatal(err)
	}
	if merged, err := pr.Merged(1); err != nil || merged {
		t.Errorf("#1 (not a pull request): %v, %v", merged, err)
	}
}

func TestClipKeepsCharactersWhole(t *testing.T) {
	s := strings.Repeat("あ", 100) // 300 bytes
	got := clip(s, 255)
	if len(got) > 255 || !utf8.ValidString(got) || !strings.HasSuffix(got, "...") {
		t.Errorf("clip = %q (%d bytes)", got, len(got))
	}
}

func TestPassesAreWithdrawnAtStart(t *testing.T) {
	ctx := context.Background()
	f, g := newFake(t, head)
	f.runs = []map[string]any{{"id": float64(100), "name": CheckName, "status": "completed", "conclusion": "success", "app": map[string]any{"slug": "yagihash-cage-gate"},
		"output": map[string]any{"title": "May be merged", "summary": "Every condition is met.\n"}}}
	r := &Runner{Gate: newGate(t, project), GitHub: g, Repositories: []string{repo}, Log: discard(), Out: io.Discard}
	if err := r.Withdraw(ctx); err != nil {
		t.Fatal(err)
	}
	if len(f.runs) != 2 || f.runs[1]["status"] != "in_progress" || !strings.Contains(f.runs[1]["output"].(map[string]any)["title"].(string), "started again") {
		t.Fatalf("runs = %v", f.runs)
	}
	// Waiting already: nothing to withdraw.
	if err := r.Withdraw(ctx); err != nil || len(f.runs) != 2 {
		t.Errorf("a second withdrawal: %v, runs %d", err, len(f.runs))
	}
}

func TestReviewComments(t *testing.T) {
	testenv.NeedsPorts(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/"+repo+"/pulls/7/reviews/9/comments" {
			http.NotFound(w, r)
			return
		}
		json.NewEncoder(w).Encode([]map[string]any{
			{"path": "a.go", "line": 3, "body": "off by one"},
			{"path": "b.go", "line": nil, "original_line": 5, "body": "outdated"},
			{"path": "c.go", "body": "the whole file"},
		})
	}))
	defer srv.Close()
	g := &GitHub{Base: srv.URL, Token: func(context.Context, string) (string, error) { return "t", nil }, HTTPClient: srv.Client()}
	got, err := g.ReviewComments(context.Background(), repo, 7, 9)
	want := []LineComment{{"a.go", 3, "off by one"}, {"b.go", 5, "outdated"}, {"c.go", 0, "the whole file"}}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("ReviewComments = %+v, %v; want %+v", got, err, want)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestPullsReadsOnlyAsManyPagesAsTheLimitNeeds(t *testing.T) {
	var queries []string
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		queries = append(queries, r.URL.RawQuery)
		per, _ := strconv.Atoi(r.URL.Query().Get("per_page"))
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		var out []map[string]any
		for i := 0; i < per; i++ { // a repository with endless pull requests
			out = append(out, map[string]any{"number": 1000 - (page-1)*per - i})
		}
		b, _ := json.Marshal(out)
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(b)), Header: http.Header{}, Request: r}, nil
	})}
	g := &GitHub{Base: "https://api.test", Token: func(context.Context, string) (string, error) { return "t", nil }, HTTPClient: client}

	got, err := g.Pulls(context.Background(), repo, "all", 3)
	if err != nil || !slices.Equal(got, []int{1000, 999, 998}) || len(queries) != 1 || !strings.Contains(queries[0], "per_page=3") {
		t.Errorf("limit 3: %v, %v, queries %v", got, err, queries)
	}
	queries = nil
	got, err = g.Pulls(context.Background(), repo, "all", 250)
	if err != nil || len(got) != 250 || got[249] != 751 || len(queries) != 3 || !strings.Contains(queries[0], "per_page=100") {
		t.Errorf("limit 250: %d pulls, %v, queries %v", len(got), err, queries)
	}
}

func TestPullMergeableAndWhatMergedSince(t *testing.T) {
	testenv.NeedsPorts(t)
	no, yes := false, true
	for name, c := range map[string]struct {
		body  string
		want  *bool
		state string
	}{
		"conflict": {`"mergeable":false,"mergeable_state":"dirty"`, &no, "dirty"},
		"not yet":  {`"mergeable":null,"mergeable_state":"unknown"`, nil, "unknown"},
		"behind":   {`"mergeable":true,"mergeable_state":"behind"`, &yes, "behind"},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/repos/o/r/pulls/7" {
				t.Errorf("%s: unexpected %s", name, r.URL)
			}
			w.Write([]byte(`{"number":7,` + c.body + `}`))
		}))
		g := &GitHub{Base: srv.URL, Token: func(context.Context, string) (string, error) { return "t", nil }, HTTPClient: srv.Client()}
		got, state, _, err := g.PullMergeable(context.Background(), repo, 7)
		srv.Close()
		if err != nil || state != c.state || (got == nil) != (c.want == nil) || got != nil && *got != *c.want {
			t.Errorf("%s: got %v, %q, %v", name, got, state, err)
		}
	}

	var escaped []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		escaped = append(escaped, r.URL.EscapedPath())
		switch r.URL.Path {
		case "/repos/o/r/compare/main...cage/x":
			w.Write([]byte(`{"merge_base_commit":{"sha":"mb"}}`))
		case "/repos/o/r/compare/mb...main":
			w.Write([]byte(`{"ahead_by":2,"commits":[{"sha":"c9"},{"sha":"c8"}]}`))
		case "/repos/o/r/pulls":
			w.Write([]byte(`[{"number":9,"title":"new","merged_at":"2026-01-03T00:00:00Z","merge_commit_sha":"c9"},
				{"number":8,"title":"closed unmerged","merged_at":null,"merge_commit_sha":"c8"},
				{"number":10,"title":"newer","merged_at":"2026-01-04T00:00:00Z","merge_commit_sha":"c8"},
				{"number":5,"title":"old","merged_at":"2026-01-01T00:00:00Z","merge_commit_sha":"c5"}]`))
		default:
			t.Errorf("unexpected %s", r.URL)
		}
	}))
	defer srv.Close()
	g := &GitHub{Base: srv.URL, Token: func(context.Context, string) (string, error) { return "t", nil }, HTTPClient: srv.Client()}
	got, err := g.MergedSinceMergeBase(context.Background(), repo, "main", "cage/x", 10)
	if err != nil || len(got) != 2 || got[0].Number != 10 || got[1].Number != 9 {
		t.Errorf("got %+v, %v; want #10 then #9 (not the unmerged #8, nor #5, which is before the merge base)", got, err)
	}
	if escaped[0] != "/repos/o/r/compare/main...cage%2Fx" {
		t.Errorf("branch name with a slash sent as %q", escaped[0])
	}
}

func TestPullMergeableSkipsTheETagCache(t *testing.T) {
	testenv.NeedsPorts(t)
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Header.Get("If-None-Match") != "" {
			t.Errorf("call %d sent If-None-Match", calls)
		}
		w.Header().Set("ETag", `"same"`)
		if calls == 1 {
			w.Write([]byte(`{"number":7,"mergeable":null}`))
			return
		}
		w.Write([]byte(`{"number":7,"mergeable":false,"mergeable_state":"dirty","base":{"ref":"main"}}`))
	}))
	defer srv.Close()
	g := &GitHub{Base: srv.URL, Token: func(context.Context, string) (string, error) { return "t", nil }, HTTPClient: srv.Client()}
	if m, _, _, err := g.PullMergeable(context.Background(), repo, 7); err != nil || m != nil {
		t.Fatalf("first: %v, %v", m, err)
	}
	if m, state, base, err := g.PullMergeable(context.Background(), repo, 7); err != nil || m == nil || *m || state != "dirty" || base != "main" {
		t.Errorf("second: %v, %q, %q, %v", m, state, base, err)
	}
}

// fakeRecords stands in for the gate's records in the state store.
type fakeRecords struct {
	round   int64
	stands  bool
	seen    [][]int64
	looks   int
	pending bool
	forgot  []int
	open    []int // GateSeen's
	fail    error
	// moved is what GateSee says of the base; passes are the commits
	// GatePassed keeps (repo#n@sha), and passFail what it fails with.
	moved    int
	passes   map[string]bool
	passFail error
}

func (f *fakeRecords) GateRound(context.Context) (int64, error) {
	f.round++
	return f.round, f.fail
}

func (f *fakeRecords) GateSee(_ context.Context, _ string, _ int, _, _ string, ids []int64, _ int64) (bool, int, error) {
	f.seen = append(f.seen, ids)
	return f.stands, f.moved, nil
}

func (f *fakeRecords) GateLook(_ context.Context, _ string, _ int, _, _ string, _ []int64) (bool, bool, int, error) {
	f.looks++
	return f.stands, f.pending, f.moved, nil
}

func (f *fakeRecords) GatePassed(_ context.Context, repo string, n int, sha string, pass bool) error {
	if f.passFail != nil {
		return f.passFail
	}
	if f.passes == nil {
		f.passes = map[string]bool{}
	}
	if key := fmt.Sprintf("%s#%d@%s", repo, n, sha); pass {
		f.passes[key] = true
	} else {
		delete(f.passes, key)
	}
	return nil
}

func (f *fakeRecords) GatePasses(_ context.Context, repo string) (map[int][]string, error) {
	out := map[int][]string{}
	for key := range f.passes {
		var n int
		var sha string
		if name, rest, _ := strings.Cut(key, "#"); name == repo {
			num, s, _ := strings.Cut(rest, "@")
			fmt.Sscan(num, &n)
			sha = s
			out[n] = append(out[n], sha)
		}
	}
	return out, nil
}

func (f *fakeRecords) GateSeen(context.Context, string) ([]int, error) { return f.open, nil }

func (f *fakeRecords) GateForget(_ context.Context, _ string, open []int) error {
	f.forgot = open
	return nil
}

func (f *fakeRecords) GateForgetRepos(context.Context, []string) error { return nil }

// The user's +1s, and only theirs, go to the records; one that stands
// passes a pull request that waited for the user, and the check says so.
func TestRoundTakesTheUsersPlusOne(t *testing.T) {
	ctx := context.Background()
	f, g := newFake(t, head)
	g.Reactions = true
	rec := &fakeRecords{stands: true}
	r := &Runner{Gate: newGate(t, project), GitHub: g, Repositories: []string{repo}, Log: discard(), Records: rec}
	if err := r.Round(ctx); err != nil {
		t.Fatal(err)
	}
	if len(rec.seen) != 1 || len(rec.seen[0]) != 1 || rec.seen[0][0] != 41 {
		t.Errorf("seen %v", rec.seen)
	}
	if len(rec.forgot) != 1 || rec.forgot[0] != 7 {
		t.Errorf("forgot all but %v", rec.forgot)
	}
	if len(f.runs) != 1 || f.runs[0]["conclusion"] != "success" {
		t.Fatalf("runs %v", f.runs)
	}
	out, _ := f.runs[0]["output"].(map[string]any)
	if s, _ := out["summary"].(string); !strings.Contains(s, "+1") {
		t.Errorf("summary %q", s)
	}
	// Without its records, the gate decides nothing: the pass is taken back.
	rec.fail, rec.seen = errors.New("locked"), nil
	if err := r.Round(ctx); err == nil {
		t.Error("a round without records succeeded")
	}
	if len(rec.seen) != 0 || f.runs[len(f.runs)-1]["conclusion"] == "success" {
		t.Errorf("seen %v, last run %v", rec.seen, f.runs[len(f.runs)-1])
	}
}

// A +1 that is there but stands for no head is told: the user adds it
// again.
func TestAnUnboundPlusOneIsTold(t *testing.T) {
	ctx := context.Background()
	f, g := newFake(t, head)
	g.Reactions = true
	r := &Runner{Gate: newGate(t, project), GitHub: g, Repositories: []string{repo}, Log: discard(), Records: &fakeRecords{}}
	if err := r.Round(ctx); err != nil {
		t.Fatal(err)
	}
	out, _ := f.runs[0]["output"].(map[string]any)
	if s, _ := out["summary"].(string); !strings.Contains(s, "remove it and add it again") {
		t.Errorf("summary %q", s)
	}
}
