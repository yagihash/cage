package dispatch

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/yagihash/cage/internal/gate"
	"github.com/yagihash/cage/internal/github"
	"github.com/yagihash/cage/internal/task"
	"github.com/yagihash/cage/internal/testenv"
)

// snapshotRig serves one task's pull request #7: its list entry, its CI
// check, its mergeable state and its timeline.
func snapshotRig(t *testing.T, pulls, checks, pull, timeline string) *rig {
	t.Helper()
	testenv.NeedsPorts(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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

// ADR-20261201T004307Z-c7a5e86a: the snapshot reads the pull request once:
// its head and draft, CI on the head, the conflict, what was said, without
// the dismissed reviews, and whether cage review gave up on the head.
func TestSnapshot(t *testing.T) {
	r := snapshotRig(t,
		`[{"number":7,"draft":false,"head":{"sha":"h1"}}]`,
		`{"check_runs":[{"name":"ci-ok","status":"completed","conclusion":"success","app":{"slug":"github-actions"}}]}`,
		`{"number":7,"mergeable":false,"mergeable_state":"dirty","base":{"ref":"main"}}`,
		`[{"event":"reviewed","id":1,"user":{"login":"rev[bot]"},"state":"changes_requested","commit_id":"h1","body":"fix"},
		  {"event":"review_dismissed","actor":{"login":"u"},"dismissed_review":{"review_id":1,"state":"changes_requested"}},
		  {"event":"reviewed","id":2,"user":{"login":"rev[bot]"},"state":"approved","commit_id":"h1","body":"ok"},
		  {"event":"commented","actor":{"login":"u"},"body":"hi"}]`)
	n := r.add(t, task.PROpen)
	// cage review gave up on the head (ADR-20261201T133514Z-6c4560b8).
	k, err := r.store.AddReview(ctx, task.ReviewTitle("o/r", 7), "")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.store.SetGaveUp(ctx, k.Name, "h1"); err != nil {
		t.Fatal(err)
	}
	tk, _ := r.store.Get(ctx, n)
	s, err := r.d.snapshot(ctx, tk)
	if err != nil {
		t.Fatal(err)
	}
	if s.Pull != (github.OpenPull{Number: 7, Head: "h1"}) || s.CI.State != github.CIPassed || !s.Conflict || s.Base != "main" || !s.ReviewerGaveUp {
		t.Errorf("snapshot = %+v", s)
	}
	if len(s.Talk) != 2 || s.Talk[0].ReviewID != 2 || s.Talk[1].Body != "hi" {
		t.Errorf("talk = %+v", s.Talk)
	}
}

// With no open pull request, nothing more is read.
func TestSnapshotWithNoPull(t *testing.T) {
	r := snapshotRig(t, `[]`, "", "", "")
	n := r.add(t, task.Running)
	tk, _ := r.store.Get(ctx, n)
	if s, err := r.d.snapshot(ctx, tk); err != nil || s.Pull.Number != 0 {
		t.Errorf("snapshot = %+v, %v", s, err)
	}
}

// With no open pull request, a merged or closed one says the task ended.
func TestSnapshotOfAnEndedTask(t *testing.T) {
	testenv.NeedsPorts(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("state") == "all" {
			w.Write([]byte(`[{"state":"closed","merged_at":"2026-01-01T00:00:00Z"}]`))
			return
		}
		w.Write([]byte(`[]`))
	}))
	t.Cleanup(srv.Close)
	r := newRig(t, 2)
	r.d.Repo = "o/r"
	r.d.GitHub = github.New(&gate.GitHub{Base: srv.URL, Token: func(context.Context, string) (string, error) { return "t", nil }, HTTPClient: srv.Client()})
	n := r.add(t, task.PROpen)
	tk, _ := r.store.Get(ctx, n)
	if s, err := r.d.snapshot(ctx, tk); err != nil || !s.Ended || s.Pull.Number != 0 {
		t.Errorf("snapshot = %+v, %v", s, err)
	}
}
