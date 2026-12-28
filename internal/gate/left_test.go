package gate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/yagihash/cage/internal/testenv"
)

// movingFake is GitHub for one pull request, #7 of o/r, whose head and
// state a test moves. It keeps the gate's check runs by commit.
type movingFake struct {
	mu     sync.Mutex
	head   string
	state  string // open, closed or merged
	runs   map[string][]map[string]any
	nextID int
	// failOn refuses a new check run on this commit.
	failOn string
	// events is the pull request's timeline, and approvedAt when the
	// reviewer's approval was submitted (RFC 3339).
	events     []map[string]any
	approvedAt string
}

func (f *movingFake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	path := r.URL.Path
	switch {
	case r.Method == http.MethodGet && path == "/repos/o/r/pulls":
		if f.state != "open" || r.URL.Query().Get("page") != "1" {
			w.Write([]byte("[]"))
			return
		}
		json.NewEncoder(w).Encode([]map[string]any{{"number": 7}})
	case r.Method == http.MethodGet && path == "/repos/o/r/pulls/7":
		state := f.state
		if state == "merged" {
			state = "closed"
		}
		json.NewEncoder(w).Encode(map[string]any{
			"number": 7, "state": state, "merged": f.state == "merged", "user": map[string]any{"login": dev},
			"base": map[string]any{"ref": "main", "repo": map[string]any{"full_name": "o/r", "default_branch": "main"}},
			"head": map[string]any{"sha": f.head, "ref": "cage/x", "repo": map[string]any{"full_name": "o/r"}},
		})
	case path == "/repos/o/r/pulls/7/reviews":
		if r.URL.Query().Get("page") != "1" {
			w.Write([]byte("[]"))
			return
		}
		// The reviewer approved every head.
		review := map[string]any{"id": 1, "user": map[string]any{"login": reviewer}, "state": "APPROVED", "commit_id": f.head}
		if f.approvedAt != "" {
			review["submitted_at"] = f.approvedAt
		}
		json.NewEncoder(w).Encode([]map[string]any{review})
	case path == "/repos/o/r/issues/7/timeline" && r.URL.Query().Get("page") == "1" && f.events != nil:
		json.NewEncoder(w).Encode(f.events)
	case r.Method == http.MethodGet && strings.HasSuffix(path, "/check-runs"):
		sha := strings.TrimSuffix(strings.TrimPrefix(path, "/repos/o/r/commits/"), "/check-runs")
		var out []map[string]any
		switch r.URL.Query().Get("check_name") {
		case "ci-ok":
			out = []map[string]any{{"id": 1, "name": "ci-ok", "status": "completed", "conclusion": "success", "app": map[string]any{"slug": "github-actions"}}}
		case CheckName:
			for i := len(f.runs[sha]) - 1; i >= 0; i-- { // the latest first
				out = append(out, f.runs[sha][i])
			}
		}
		json.NewEncoder(w).Encode(map[string]any{"check_runs": out})
	case r.Method == http.MethodPost && path == "/repos/o/r/check-runs":
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		sha, _ := body["head_sha"].(string)
		if sha == f.failOn {
			http.Error(w, "no", http.StatusBadGateway)
			return
		}
		f.nextID++
		body["id"] = float64(100 + f.nextID)
		body["app"] = map[string]any{"slug": "yagihash-cage-gate"}
		if f.runs == nil {
			f.runs = map[string][]map[string]any{}
		}
		f.runs[sha] = append(f.runs[sha], body)
		w.WriteHeader(http.StatusCreated)
		w.Write([]byte("{}"))
	case r.Method == http.MethodPatch && strings.HasPrefix(path, "/repos/o/r/check-runs/"):
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		for _, runs := range f.runs {
			for _, run := range runs {
				if path == "/repos/o/r/check-runs/"+strconv.FormatFloat(run["id"].(float64), 'f', -1, 64) {
					for k, v := range body {
						run[k] = v
					}
				}
			}
		}
		w.Write([]byte("{}"))
	default:
		w.Write([]byte("[]")) // files, the timeline: nothing
	}
}

// latest is the gate's latest check on sha: "pass", "waiting: <title>" or "".
func (f *movingFake) latest(sha string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	runs := f.runs[sha]
	if len(runs) == 0 {
		return ""
	}
	run := runs[len(runs)-1]
	if run["status"] == "completed" && run["conclusion"] == "success" {
		return "pass"
	}
	out, _ := run["output"].(map[string]any)
	title, _ := out["title"].(string)
	return "waiting: " + title
}

func (f *movingFake) set(head, state string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.head, f.state = head, state
}

func newMoving(t *testing.T) (*movingFake, *Runner) {
	t.Helper()
	testenv.NeedsPorts(t)
	f := &movingFake{head: "aaa", state: "open"}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	g := &GitHub{
		Base: srv.URL, Token: func(context.Context, string) (string, error) { return "t", nil }, HTTPClient: srv.Client(),
		App: "yagihash-cage-gate", CIApp: "github-actions", CICheck: "ci-ok",
	}
	return f, &Runner{Gate: newGate(t, project), GitHub: g, Repositories: []string{repo}, Log: discard(), Out: io.Discard}
}

// The check is a commit's, and GitHub merges on the head's: a pass must
// not stay on a commit the pull request has left, or a push back to that
// commit would merge before the gate looked at it again.
func TestThePassIsTakenBackFromACommitThatIsNoLongerTheHead(t *testing.T) {
	ctx := context.Background()
	f, r := newMoving(t)
	if err := r.Round(ctx); err != nil {
		t.Fatal(err)
	}
	if got := f.latest("aaa"); got != "pass" {
		t.Fatalf("the first head: %q", got)
	}
	f.set("bbb", "open")
	if err := r.Round(ctx); err != nil {
		t.Fatal(err)
	}
	if got := f.latest("aaa"); !strings.Contains(got, "no longer the head") {
		t.Errorf("the commit the pull request left: %q", got)
	}
	if got := f.latest("bbb"); got != "pass" {
		t.Errorf("the new head: %q", got)
	}
	// Back on the first commit: it is decided on again, and passes anew.
	f.set("aaa", "open")
	if err := r.Round(ctx); err != nil {
		t.Fatal(err)
	}
	if got := f.latest("aaa"); got != "pass" {
		t.Errorf("the head again: %q", got)
	}
	if got := f.latest("bbb"); !strings.Contains(got, "no longer the head") {
		t.Errorf("the commit in between: %q", got)
	}
}

// A check that cannot be set is tried again the next round, and the head
// is decided on all the same.
func TestTakingAPassBackIsTriedAgain(t *testing.T) {
	ctx := context.Background()
	f, r := newMoving(t)
	if err := r.Round(ctx); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.head, f.failOn = "bbb", "aaa"
	f.mu.Unlock()
	if err := r.Round(ctx); err != nil {
		t.Fatal(err)
	}
	if f.latest("aaa") != "pass" || f.latest("bbb") != "pass" {
		t.Fatalf("aaa %q, bbb %q", f.latest("aaa"), f.latest("bbb"))
	}
	f.mu.Lock()
	f.failOn = ""
	f.mu.Unlock()
	if err := r.Round(ctx); err != nil {
		t.Fatal(err)
	}
	if got := f.latest("aaa"); !strings.Contains(got, "no longer the head") {
		t.Errorf("after the retry: %q", got)
	}
}

// A pull request that was closed without a merge may be opened again: its
// pass is taken back. A merged one keeps the check it merged on.
func TestThePassIsTakenBackFromAClosedPullRequest(t *testing.T) {
	ctx := context.Background()
	for state, want := range map[string]string{"closed": "waiting: Waiting: the pull request was closed", "merged": "pass"} {
		f, r := newMoving(t)
		if err := r.Round(ctx); err != nil {
			t.Fatal(err)
		}
		f.set("aaa", state)
		if err := r.Round(ctx); err != nil {
			t.Fatal(err)
		}
		if got := f.latest("aaa"); got != want {
			t.Errorf("%s: %q, want %q", state, got, want)
		}
		if len(r.passed) != 0 {
			t.Errorf("%s: still remembered: %v", state, r.passed)
		}
	}
}

// A round that does not decide leaves no pass on a commit the pull request
// is not known to be at: a push back to it would merge.
func TestARoundThatDoesNotDecideTakesThePassBack(t *testing.T) {
	ctx := context.Background()
	t.Run("the round fails", func(t *testing.T) {
		f, r := newMoving(t)
		rec := &fakeRecords{}
		r.Records = rec
		if err := r.Round(ctx); err != nil || f.latest("aaa") != "pass" {
			t.Fatalf("the first head: %v, %q", err, f.latest("aaa"))
		}
		f.set("bbb", "open")
		rec.moved = 1 // and the timeline does not tell of it
		if err := r.Round(ctx); err == nil {
			t.Error("the round says nothing of it")
		}
		if got := f.latest("aaa"); !strings.Contains(got, "no longer the head") {
			t.Errorf("the commit it left: %q", got)
		}
		if len(rec.passes) != 0 {
			t.Errorf("still recorded: %v", rec.passes)
		}
	})
	t.Run("the head moves during every round", func(t *testing.T) {
		f, r := newMoving(t)
		if err := r.Round(ctx); err != nil || f.latest("aaa") != "pass" {
			t.Fatalf("the first head: %v, %q", err, f.latest("aaa"))
		}
		pushes := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
			if q.Method == http.MethodGet && q.URL.Path == "/repos/o/r/pulls/7" {
				pushes++
				f.set(fmt.Sprint("push", pushes), "open")
			}
			f.ServeHTTP(w, q)
		}))
		defer srv.Close()
		r.GitHub.Base, r.GitHub.HTTPClient = srv.URL, srv.Client()
		if err := r.Round(ctx); err != nil {
			t.Fatal(err)
		}
		if got := f.latest("aaa"); !strings.HasPrefix(got, "waiting") {
			t.Errorf("the commit it left: %q", got)
		}
	})
}

// A pull request that merges after the list was read keeps the check it
// merged on: GitHub no longer ties CI's runs to it, and a check that waits
// would stay on the merged commit. Whenever in the round it merges, and
// whatever else goes wrong, no check is set on it. A commit it had left
// before is not what merged: its pass is taken back.
func TestAPullRequestThatMergesDuringTheRoundKeepsItsCheck(t *testing.T) {
	ctx := context.Background()
	for name, c := range map[string]struct {
		mergeAt int    // the read of the pull request that first says it merged
		head    string // its head from then on
		// moved and failRound make the records fail: the pull request's, and the round's.
		moved     int
		failRound error
		fails     bool // the round returns an error
	}{
		"before it is read":                      {mergeAt: 1, head: "aaa"},
		"while it is read":                       {mergeAt: 2, head: "aaa"},
		"while it is read, after a push":         {mergeAt: 2, head: "bbb"},
		"before it is read, after a push":        {mergeAt: 1, head: "bbb"},
		"and it cannot be decided, after a push": {mergeAt: 1, head: "bbb", moved: 1, fails: true},
		"and it cannot be decided":               {mergeAt: 1, head: "aaa", moved: 1, fails: true},
		"and no round can be started":            {mergeAt: 1, head: "aaa", failRound: errors.New("disk full"), fails: true},
		"after it could not be decided":          {mergeAt: 3, head: "aaa", moved: 1, fails: true},
	} {
		t.Run(name, func(t *testing.T) {
			f, r := newMoving(t)
			rec := &fakeRecords{}
			r.Records = rec
			if err := r.Round(ctx); err != nil || f.latest("aaa") != "pass" {
				t.Fatalf("while it was open: %v, %q", err, f.latest("aaa"))
			}
			// From here on CI is not found once it merged, as GitHub has it.
			reads := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
				if q.Method == http.MethodGet && q.URL.Path == "/repos/o/r/pulls/7" {
					if reads++; reads == c.mergeAt {
						f.set(c.head, "merged")
					}
				}
				if q.URL.Query().Get("check_name") == "ci-ok" && (reads >= c.mergeAt || c.mergeAt == 2) {
					w.Write([]byte(`{"check_runs":[]}`))
					return
				}
				f.ServeHTTP(w, q)
			}))
			defer srv.Close()
			r.GitHub.Base, r.GitHub.HTTPClient = srv.URL, srv.Client()
			rec.moved, rec.fail = c.moved, c.failRound
			if err := r.Round(ctx); (err != nil) != c.fails {
				t.Errorf("the round: %v", err)
			}
			if reads < c.mergeAt {
				t.Fatalf("read %d times: it never merged", reads)
			}
			kept := func(when string) {
				t.Helper()
				got := f.latest("aaa")
				if c.head == "aaa" && (got != "pass" || len(f.runs["aaa"]) != 1) {
					t.Errorf("%s: the check it merged on: %q, runs %v", when, got, f.runs)
				}
				if c.head != "aaa" && (!strings.Contains(got, "no longer the head") || len(f.runs[c.head]) != 0) {
					t.Errorf("%s: the commit it left: %q, runs %v", when, got, f.runs)
				}
			}
			kept("the round")
			// The next round forgets the pass, and sets no check.
			rec.moved, rec.fail = 0, nil
			if err := r.Round(ctx); err != nil {
				t.Fatal(err)
			}
			kept("the round after")
			if len(r.passed) != 0 || len(rec.passes) != 0 {
				t.Errorf("still kept %v, %v", r.passed, rec.passes)
			}
		})
	}
}

// The first round that sees a pull request records it even when it merged
// meanwhile: the next one tells of a release by that record.
func TestAPullRequestThatMergesDuringItsFirstRoundIsRecorded(t *testing.T) {
	f, r := newMoving(t)
	rec := &fakeRecords{}
	r.Records = rec
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		if q.URL.Path == "/repos/o/r/pulls/7" {
			f.set("aaa", "merged")
		}
		f.ServeHTTP(w, q)
	}))
	defer srv.Close()
	r.GitHub.Base, r.GitHub.HTTPClient = srv.URL, srv.Client()
	if err := r.Round(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(rec.seen) != 1 || len(f.runs) != 0 {
		t.Errorf("recorded %d times, runs %v; want once, and no check", len(rec.seen), f.runs)
	}
}

// Neither does the start of the gate take back the pass of one that merged
// since the list was read.
func TestThePassOfAMergedPullRequestIsNotWithdrawnAtStart(t *testing.T) {
	ctx := context.Background()
	f, r := newMoving(t)
	if err := r.Round(ctx); err != nil || f.latest("aaa") != "pass" {
		t.Fatalf("while it was open: %v, %q", err, f.latest("aaa"))
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		if q.URL.Path == "/repos/o/r/pulls/7" {
			f.set("aaa", "merged")
		}
		f.ServeHTTP(w, q)
	}))
	defer srv.Close()
	r.GitHub.Base, r.GitHub.HTTPClient = srv.URL, srv.Client()
	if err := r.Withdraw(ctx); err != nil {
		t.Fatal(err)
	}
	if got := f.latest("aaa"); got != "pass" {
		t.Errorf("the check it merged on: %q", got)
	}
}
