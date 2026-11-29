package gate

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/yagihash/cage/internal/testenv"
)

func ciRun(name, status, conclusion, app, details string) map[string]any {
	return map[string]any{"name": name, "status": status, "conclusion": conclusion, "details_url": details, "app": map[string]any{"slug": app}}
}

func ciGitHub(t *testing.T, srv *httptest.Server) *GitHub {
	t.Helper()
	return &GitHub{Base: srv.URL, Token: func(context.Context, string) (string, error) { return "t", nil }, HTTPClient: srv.Client(), CIApp: "github-actions", CICheck: "ci-ok"}
}

func TestCIFailed(t *testing.T) {
	testenv.NeedsPorts(t)
	const run = "https://github.com/o/r/actions/runs/55"
	all := []map[string]any{
		ciRun("go", "completed", "failure", "github-actions", run+"/job/1"),
		ciRun("licenses", "completed", "success", "github-actions", run+"/job/2"),
		ciRun("regomark", "completed", "timed_out", "github-actions", run+"/job/3"),
		ciRun("go", "completed", "failure", "github-actions", "https://github.com/o/r/actions/runs/99/job/1"), // another run
		ciRun("lint", "completed", "failure", "someone-else", run+"/job/4"),
		ciRun("cage/gate", "in_progress", "", "yagihash-cage-gate", ""),
	}
	for name, c := range map[string]struct {
		ciOK []map[string]any
		want *CIFailure
	}{
		"failed":      {[]map[string]any{ciRun("ci-ok", "completed", "failure", "github-actions", run+"/job/9")}, &CIFailure{RunURL: run, RunID: 55, FailedJobs: []string{"go", "regomark"}}},
		"cancelled":   {[]map[string]any{ciRun("ci-ok", "completed", "cancelled", "github-actions", run+"/job/9")}, &CIFailure{RunURL: run, RunID: 55, FailedJobs: []string{"go", "regomark"}}},
		"timed out":   {[]map[string]any{ciRun("ci-ok", "completed", "timed_out", "github-actions", run+"/job/9")}, &CIFailure{RunURL: run, RunID: 55, FailedJobs: []string{"go", "regomark"}}},
		"no run url":  {[]map[string]any{ciRun("ci-ok", "completed", "failure", "github-actions", "")}, &CIFailure{}},
		"passed":      {[]map[string]any{ciRun("ci-ok", "completed", "success", "github-actions", run)}, nil},
		"running":     {[]map[string]any{ciRun("ci-ok", "in_progress", "", "github-actions", run)}, nil},
		"queued":      {[]map[string]any{ciRun("ci-ok", "queued", "", "github-actions", run)}, nil},
		"none":        {nil, nil},
		"another App": {[]map[string]any{ciRun("ci-ok", "completed", "failure", "someone-else", run)}, nil},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			out := all
			if r.URL.Query().Get("check_name") == "ci-ok" {
				out = c.ciOK
			} else if r.URL.Query().Get("page") != "" && r.URL.Query().Get("page") != "1" {
				out = nil
			}
			json.NewEncoder(w).Encode(map[string]any{"check_runs": out})
		}))
		got, err := ciGitHub(t, srv).CIFailed(context.Background(), repo, head)
		srv.Close()
		if err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %+v, %v; want %+v", name, got, err, c.want)
		}
	}
}

func TestOpenPullOfBranch(t *testing.T) {
	testenv.NeedsPorts(t)
	var query string
	var pulls []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query = r.URL.Query().Get("head") + " " + r.URL.Query().Get("state")
		json.NewEncoder(w).Encode(pulls)
	}))
	defer srv.Close()
	g := ciGitHub(t, srv)
	if n, sha, err := g.OpenPullOfBranch(context.Background(), repo, "cage/x"); n != 0 || sha != "" || err != nil {
		t.Errorf("none: %d %q %v", n, sha, err)
	}
	pulls = []map[string]any{{"number": 7, "draft": true, "head": map[string]any{"sha": "abc"}}}
	n, sha, err := g.OpenPullOfBranch(context.Background(), repo, "cage/x")
	if n != 7 || sha != "abc" || err != nil || query != "o:cage/x open" {
		t.Errorf("got %d %q %v, query %q", n, sha, err, query)
	}
	if _, _, err := g.OpenPullOfBranch(context.Background(), "norepo", "b"); err == nil {
		t.Error("a repository without an owner was accepted")
	}
}
