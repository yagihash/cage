package dispatch

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/yagihash/cage/internal/agent"
	"github.com/yagihash/cage/internal/gate"
	"github.com/yagihash/cage/internal/github"
	"github.com/yagihash/cage/internal/state"
	"github.com/yagihash/cage/internal/testenv"
)

// snapshotRig serves one task's branch cage/<name>/1, at h1, and its pull
// request #7: its list entry, its CI check, its mergeable state and its
// timeline.
func snapshotRig(t *testing.T, pulls, checks, pull, timeline string) *rig {
	t.Helper()
	testenv.NeedsPorts(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if branch, ok := strings.CutPrefix(r.URL.Path, "/repos/o/r/git/matching-refs/heads/"); ok {
			if pulls == "[]" {
				w.Write([]byte(`[]`))
				return
			}
			fmt.Fprintf(w, `[{"ref":"refs/heads/%s/1","object":{"sha":"h1"}}]`, branch)
			return
		}
		switch r.URL.Path {
		case "/repos/o/r/pulls":
			w.Write([]byte(pulls))
		case "/repos/o/r/commits/h1/check-runs":
			w.Write([]byte(checks))
		case "/repos/o/r/pulls/7":
			w.Write([]byte(pull))
		case "/repos/o/r/issues/7/timeline":
			w.Write([]byte(timeline))
		default:
			t.Errorf("unexpected %s", r.URL)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	r := newRig(t, 2)
	r.d.Repo = "o/r"
	r.d.GitHub = github.New(&gate.GitHub{
		Base: srv.URL, Token: func(context.Context, string) (string, error) { return "t", nil }, HTTPClient: srv.Client(),
		CIApp: "github-actions", CICheck: "ci-ok",
	})
	return r
}

// The snapshot reads the pull request once:
// its head and draft, CI on the head, the conflict, what was said, without
// the dismissed reviews, and whether cage review gave up on the head.
func TestSnapshot(t *testing.T) {
	r := snapshotRig(t,
		`[{"number":7,"draft":false,"head":{"sha":"h1"},"base":{"ref":"main"}}]`,
		`{"check_runs":[{"name":"ci-ok","status":"completed","conclusion":"success","app":{"slug":"github-actions"}}]}`,
		`{"number":7,"mergeable":false,"mergeable_state":"dirty","base":{"ref":"main"}}`,
		`[{"event":"reviewed","id":1,"user":{"login":"rev[bot]"},"state":"changes_requested","commit_id":"h1","body":"fix"},
		  {"event":"review_dismissed","actor":{"login":"u"},"dismissed_review":{"review_id":1,"state":"changes_requested"}},
		  {"event":"reviewed","id":2,"user":{"login":"rev[bot]"},"state":"approved","commit_id":"h1","body":"ok"},
		  {"event":"commented","actor":{"login":"u"},"body":"hi"}]`)
	n := r.add(t, state.PROpen)
	// cage review gave up on the head.
	k, err := r.store.Reviews().Add(ctx, "o/r", 7)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.store.Reviews().SetGaveUp(ctx, k.Name, "h1"); err != nil {
		t.Fatal(err)
	}
	tk, _ := r.store.Get(ctx, n)
	ts, err := r.d.snapshot(ctx, tk)
	if err != nil {
		t.Fatal(err)
	}
	if len(ts.Pulls) != 1 || ts.Heads() != "h1" {
		t.Fatalf("snapshot = %+v", ts)
	}
	s := ts.Pulls[0]
	if s.Pull != (github.OpenPull{Number: 7, Head: "h1"}) || s.CI.State != github.CIPassed || !s.Conflict || s.Base != "main" || !s.ReviewerGaveUp || s.BaseEnded {
		t.Errorf("snapshot = %+v", s)
	}
	if len(s.Talk) != 2 || s.Talk[0].ReviewID != 2 || s.Talk[1].Body != "hi" {
		t.Errorf("talk = %+v", s.Talk)
	}
	if seen, _ := r.store.Pulls(ctx, n); len(seen) != 1 || seen[0].Number != 7 || seen[0].Branch != agent.StackBranch(n, 1) {
		t.Errorf("seen = %+v", seen)
	}
}

// With no open pull request, nothing more is read.
func TestSnapshotWithNoPull(t *testing.T) {
	r := snapshotRig(t, `[]`, "", "", "")
	n := r.add(t, state.Running)
	tk, _ := r.store.Get(ctx, n)
	if s, err := r.d.snapshot(ctx, tk); err != nil || len(s.Pulls) != 0 || s.Ended {
		t.Errorf("snapshot = %+v, %v", s, err)
	}
}

// With no open pull request, a merged or closed one says the task ended.
func TestSnapshotOfAnEndedTask(t *testing.T) {
	testenv.NeedsPorts(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("state") == "all" {
			w.Write([]byte(`[{"state":"closed","merged_at":"2026-01-01T00:00:00Z","base":{"ref":"main","repo":{"default_branch":"main"}}}]`))
			return
		}
		w.Write([]byte(`[]`))
	}))
	t.Cleanup(srv.Close)
	r := newRig(t, 2)
	r.d.Repo = "o/r"
	r.d.GitHub = github.New(&gate.GitHub{Base: srv.URL, Token: func(context.Context, string) (string, error) { return "t", nil }, HTTPClient: srv.Client()})
	n := r.add(t, state.PROpen)
	tk, _ := r.store.Get(ctx, n)
	if s, err := r.d.snapshot(ctx, tk); err != nil || !s.Ended || len(s.Pulls) != 0 {
		t.Errorf("snapshot = %+v, %v", s, err)
	}
}

// A pull request whose base is a branch of the task with no open pull
// request was left on it when the one below ended: it is the developer's turn, once that
// one merged.
func TestSnapshotOfAStackWhoseBaseEnded(t *testing.T) {
	testenv.NeedsPorts(t)
	below := `[{"state":"closed","merged_at":"2026-12-04T00:00:00Z","base":{"ref":"main","repo":{"default_branch":"main"}}}]`
	r := newRig(t, 2)
	n := r.add(t, state.PROpen)
	b1, b2 := agent.StackBranch(n, 1), agent.StackBranch(n, 2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch {
		case req.URL.Path == "/repos/o/r/git/matching-refs/heads/"+agent.TaskBranch(n):
			fmt.Fprintf(w, `[{"ref":"refs/heads/%s","object":{"sha":"h1"}},{"ref":"refs/heads/%s","object":{"sha":"h2"}}]`, b1, b2)
		case req.URL.Path == "/repos/o/r/pulls" && req.URL.Query().Get("head") == "o:"+b2:
			fmt.Fprintf(w, `[{"number":8,"head":{"sha":"h2"},"base":{"ref":"%s"}}]`, b1)
		case req.URL.Path == "/repos/o/r/pulls" && req.URL.Query().Get("state") == "all":
			w.Write([]byte(below)) // what became of #7 of b1
		case req.URL.Path == "/repos/o/r/pulls":
			w.Write([]byte(`[]`))
		case req.URL.Path == "/repos/o/r/commits/h2/check-runs":
			w.Write([]byte(`{"check_runs":[]}`))
		case req.URL.Path == "/repos/o/r/pulls/8":
			fmt.Fprintf(w, `{"number":8,"mergeable":true,"base":{"ref":"%s"}}`, b1)
		case req.URL.Path == "/repos/o/r/issues/8/timeline":
			w.Write([]byte(`[]`))
		default:
			t.Errorf("unexpected %s", req.URL)
			http.NotFound(w, req)
		}
	}))
	t.Cleanup(srv.Close)
	r.d.Repo = "o/r"
	r.d.GitHub = github.New(&gate.GitHub{
		Base: srv.URL, Token: func(context.Context, string) (string, error) { return "t", nil }, HTTPClient: srv.Client(),
		CIApp: "github-actions", CICheck: "ci-ok",
	})
	tk, _ := r.store.Get(ctx, n)
	ts, err := r.d.snapshot(ctx, tk)
	if err != nil || len(ts.Pulls) != 1 || !ts.Pulls[0].BaseEnded || ts.Heads() != b1+"=h1 "+b2+"=h2" {
		t.Fatalf("snapshot = %+v, %v", ts, err)
	}
	if m, why := TaskTurn(tk, ts, "rev[bot]", "dev[bot]", "usr"); m != Developer || !strings.Contains(why, "#8") {
		t.Errorf("turn = %s (%s)", m, why)
	}
	if g := Goal(tk, ts, "x", "o/r", "rev[bot]", "dev[bot]", "usr"); !strings.Contains(g, "gh pr edit 8 --base") {
		t.Errorf("goal:\n%s", g)
	}
	// Closed without a merge (to be opened again) leaves the base as it is.
	below = `[{"state":"closed"}]`
	if ts, err := r.d.snapshot(ctx, tk); err != nil || ts.Pulls[0].BaseEnded {
		t.Errorf("with the one below closed: %+v, %v", ts, err)
	}
}
