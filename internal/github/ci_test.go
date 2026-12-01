package github

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/yagihash/cage/internal/gate"
	"github.com/yagihash/cage/internal/testenv"
)

func ciRun(name, status, conclusion, app, details string) map[string]any {
	return map[string]any{"name": name, "status": status, "conclusion": conclusion, "details_url": details, "app": map[string]any{"slug": app}}
}

func ciGitHub(t *testing.T, srv *httptest.Server) *Client {
	t.Helper()
	return New(&gate.GitHub{Base: srv.URL, Token: func(context.Context, string) (string, error) { return "t", nil }, HTTPClient: srv.Client(), CIApp: "github-actions", CICheck: "ci-ok"})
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
		want []CIFailure
	}{
		"failed":     {[]map[string]any{ciRun("ci-ok", "completed", "failure", "github-actions", run+"/job/9")}, []CIFailure{{RunURL: run, RunID: 55, FailedJobs: []string{"go", "regomark"}}}},
		"cancelled":  {[]map[string]any{ciRun("ci-ok", "completed", "cancelled", "github-actions", run+"/job/9")}, []CIFailure{{RunURL: run, RunID: 55, FailedJobs: []string{"go", "regomark"}}}},
		"timed out":  {[]map[string]any{ciRun("ci-ok", "completed", "timed_out", "github-actions", run+"/job/9")}, []CIFailure{{RunURL: run, RunID: 55, FailedJobs: []string{"go", "regomark"}}}},
		"no run url": {[]map[string]any{ciRun("ci-ok", "completed", "failure", "github-actions", "")}, []CIFailure{{}}},
		"passed":     {[]map[string]any{ciRun("ci-ok", "completed", "success", "github-actions", run)}, nil},
		"running":    {[]map[string]any{ciRun("ci-ok", "in_progress", "", "github-actions", run)}, nil},
		"queued":     {[]map[string]any{ciRun("ci-ok", "queued", "", "github-actions", run)}, nil},
		"none":       {nil, nil},
		"two runs": {[]map[string]any{ciRun("ci-ok", "completed", "failure", "github-actions", run+"/job/9"), ciRun("ci-ok", "completed", "cancelled", "github-actions", "https://github.com/o/r/actions/runs/99/job/9")},
			[]CIFailure{{RunURL: run, RunID: 55, FailedJobs: []string{"go", "regomark"}}, {RunURL: "https://github.com/o/r/actions/runs/99", RunID: 99, FailedJobs: []string{"go"}}}},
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

// CI tells pending (running, or no check yet) from passed and failed; a
// failure wins over a run that passed, and a run still going keeps it
// pending.
func TestCIState(t *testing.T) {
	testenv.NeedsPorts(t)
	const run = "https://github.com/o/r/actions/runs/55"
	for name, c := range map[string]struct {
		ciOK []map[string]any
		want CIState
	}{
		"none":        {nil, CIPending},
		"running":     {[]map[string]any{ciRun("ci-ok", "in_progress", "", "github-actions", run)}, CIPending},
		"passed":      {[]map[string]any{ciRun("ci-ok", "completed", "success", "github-actions", run)}, CIPassed},
		"failed":      {[]map[string]any{ciRun("ci-ok", "completed", "failure", "github-actions", run)}, CIFailed},
		"one running": {[]map[string]any{ciRun("ci-ok", "completed", "success", "github-actions", run), ciRun("ci-ok", "queued", "", "github-actions", run)}, CIPending},
		"one failed":  {[]map[string]any{ciRun("ci-ok", "completed", "success", "github-actions", run), ciRun("ci-ok", "completed", "cancelled", "github-actions", run)}, CIFailed},
		"another App": {[]map[string]any{ciRun("ci-ok", "completed", "success", "someone-else", run)}, CIPending},
		"skipped":     {[]map[string]any{ciRun("ci-ok", "completed", "skipped", "github-actions", run)}, CIFailed},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var out []map[string]any
			if r.URL.Query().Get("check_name") == "ci-ok" {
				out = c.ciOK
			}
			json.NewEncoder(w).Encode(map[string]any{"check_runs": out})
		}))
		got, err := ciGitHub(t, srv).CI(context.Background(), repo, head)
		srv.Close()
		if err != nil || got.State != c.want || (got.State == CIFailed) != (len(got.Failures) > 0) {
			t.Errorf("%s: %+v, %v; want state %d", name, got, err, c.want)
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
	pulls = []map[string]any{{"number": 7, "draft": true, "head": map[string]any{"sha": "abc"}}, {"number": 8, "head": map[string]any{"sha": "def"}}}
	var logged bytes.Buffer
	g.Log = slog.New(slog.NewTextHandler(&logged, nil))
	n, sha, err := g.OpenPullOfBranch(context.Background(), repo, "cage/x")
	if n != 7 || sha != "abc" || err != nil || query != "o:cage/x open" {
		t.Errorf("got %d %q %v, query %q", n, sha, err, query)
	}
	if !strings.Contains(logged.String(), "more than one open pull request") {
		t.Errorf("two pulls on one branch were not logged: %q", logged.String())
	}
	if _, _, err := g.OpenPullOfBranch(context.Background(), "norepo", "b"); err == nil {
		t.Error("a repository without an owner was accepted")
	}
}

func TestCheckRunsPaged(t *testing.T) {
	testenv.NeedsPorts(t)
	var pages []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pages = append(pages, r.URL.Query().Get("check_name")+"/"+r.URL.Query().Get("page"))
		n := 100
		if r.URL.Query().Get("page") == "2" {
			n = 3
		}
		runs := make([]map[string]any, n)
		for i := range runs {
			runs[i] = ciRun("go", "completed", "success", "github-actions", "")
		}
		json.NewEncoder(w).Encode(map[string]any{"check_runs": runs})
	}))
	defer srv.Close()
	g := ciGitHub(t, srv)
	for _, name := range []string{"", "ci-ok"} {
		pages = nil
		got, err := g.CheckRuns(context.Background(), repo, head, name)
		if err != nil || len(got) != 103 || !reflect.DeepEqual(pages, []string{name + "/1", name + "/2"}) {
			t.Errorf("name %q: %d runs, %v, pages %v", name, len(got), err, pages)
		}
	}
}
