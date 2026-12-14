package github

import (
	"context"
	"encoding/json"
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

// CI tells a pending check whose CI was made and has not completed (its
// workflow run queued for a runner, or running, before the check that
// needs the other jobs is there) from one with no CI at all. Only the CI
// workflow's runs count, and they are read only when the check is pending.
func TestCIRunning(t *testing.T) {
	testenv.NeedsPorts(t)
	const run = "https://github.com/o/r/actions/runs/55"
	wf := func(path, status string) map[string]any { return map[string]any{"path": path, "status": status} }
	const ci = ".github/workflows/ci.yml"
	for name, c := range map[string]struct {
		ciOK, runs []map[string]any
		code       int
		state      CIState
		running    bool
		reads      int
	}{
		"nothing":            {nil, nil, 0, CIPending, false, 2},
		"queued":             {nil, []map[string]any{wf(ci, "queued")}, 0, CIPending, true, 2},
		"in progress":        {nil, []map[string]any{wf(ci, "in_progress")}, 0, CIPending, true, 2},
		"waiting":            {nil, []map[string]any{wf(ci, "waiting")}, 0, CIPending, true, 2},
		"pending, with @ref": {nil, []map[string]any{wf(ci+"@refs/heads/x", "pending")}, 0, CIPending, true, 2},
		"completed":          {nil, []map[string]any{wf(ci, "completed")}, 0, CIPending, false, 2},
		"another workflow":   {nil, []map[string]any{wf(".github/workflows/auto-merge.yml", "queued")}, 0, CIPending, false, 2},
		"one of two runs":    {nil, []map[string]any{wf(ci, "completed"), wf(ci, "queued")}, 0, CIPending, true, 2},
		"cannot read":        {nil, nil, http.StatusForbidden, CIPending, false, 2},
		"the check queued":   {[]map[string]any{ciRun("ci-ok", "queued", "", "github-actions", run)}, nil, 0, CIPending, true, 1},
		"passed":             {[]map[string]any{ciRun("ci-ok", "completed", "success", "github-actions", run)}, []map[string]any{wf(ci, "queued")}, 0, CIPassed, false, 1},
	} {
		reads := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			reads++
			if strings.HasSuffix(r.URL.Path, "/actions/runs") {
				if r.URL.Query().Get("head_sha") != head {
					t.Errorf("%s: runs read for %q", name, r.URL.Query().Get("head_sha"))
				}
				if c.code != 0 {
					w.WriteHeader(c.code)
					return
				}
				json.NewEncoder(w).Encode(map[string]any{"workflow_runs": c.runs})
				return
			}
			var out []map[string]any
			if r.URL.Query().Get("check_name") == "ci-ok" {
				out = c.ciOK
			}
			json.NewEncoder(w).Encode(map[string]any{"check_runs": out})
		}))
		g := ciGitHub(t, srv)
		g.CIWorkflow = ci
		got, err := g.CI(context.Background(), repo, head)
		srv.Close()
		if err != nil || got.State != c.state || got.Running != c.running || reads != c.reads {
			t.Errorf("%s: %+v, %v, %d reads; want state %d, running %v, %d reads", name, got, err, reads, c.state, c.running, c.reads)
		}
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

// The CI workflow is gate.ci_workflow, a glob matched as the gate matches
// it: * does not cross a /.
func TestCIRunningWorkflowGlob(t *testing.T) {
	testenv.NeedsPorts(t)
	for name, c := range map[string]struct {
		workflow, path string
		running        bool
	}{
		"the path":          {".github/workflows/test.yml", ".github/workflows/test.yml", true},
		"not the default":   {".github/workflows/test.yml", ".github/workflows/ci.yml", false},
		"a glob":            {".github/workflows/ci-*.yml", ".github/workflows/ci-go.yml", true},
		"a glob, not a dir": {".github/workflows/*.yml", ".github/workflows/x/ci.yml", false},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/actions/runs") {
				json.NewEncoder(w).Encode(map[string]any{"workflow_runs": []map[string]any{{"path": c.path, "status": "queued"}}})
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"check_runs": []map[string]any{}})
		}))
		g := ciGitHub(t, srv)
		g.CIWorkflow = c.workflow
		got, err := g.CI(context.Background(), repo, head)
		srv.Close()
		if err != nil || got.Running != c.running {
			t.Errorf("%s: %+v, %v; want running %v", name, got, err, c.running)
		}
	}
}
