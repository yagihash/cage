package gate

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/yagihash/cage/internal/testenv"
)

// ciFake answers what PullRequest reads for #7 of o/r, with the check runs,
// the workflow runs and the jobs a case gives.
type ciFake struct {
	headRepo, headRef string
	checks            []map[string]any
	runs              []map[string]any
	jobs              map[string][]map[string]any // by run id
	noActions         bool                        // the token does not read Actions
}

func (f *ciFake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	switch {
	case path == "/repos/o/r/pulls/7":
		json.NewEncoder(w).Encode(map[string]any{
			"number": 7, "state": "open", "user": map[string]any{"login": "dev[bot]"},
			"base": map[string]any{"ref": "main", "repo": map[string]any{"full_name": "o/r", "default_branch": "main"}},
			"head": map[string]any{"sha": head, "ref": f.headRef, "repo": map[string]any{"full_name": f.headRepo}},
		})
	case strings.HasSuffix(path, "/check-runs"):
		json.NewEncoder(w).Encode(map[string]any{"check_runs": f.checks})
	case path == "/repos/o/r/actions/runs":
		if f.noActions {
			http.Error(w, `{"message":"Resource not accessible by integration"}`, http.StatusForbidden)
			return
		}
		if r.URL.Query().Get("head_sha") != head || r.URL.Query().Get("event") != "pull_request" {
			http.Error(w, "unexpected query "+r.URL.RawQuery, http.StatusBadRequest)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"total_count": len(f.runs), "workflow_runs": f.runs})
	case strings.HasPrefix(path, "/repos/o/r/actions/runs/") && strings.HasSuffix(path, "/jobs"):
		id := strings.TrimSuffix(strings.TrimPrefix(path, "/repos/o/r/actions/runs/"), "/jobs")
		json.NewEncoder(w).Encode(map[string]any{"total_count": len(f.jobs[id]), "jobs": f.jobs[id]})
	default:
		w.Write([]byte("[]")) // files, reviews, the timeline: nothing
	}
}

func ciCheckRun(id int, conclusion string) map[string]any {
	return map[string]any{"id": id, "name": "ci-ok", "status": "completed", "conclusion": conclusion, "app": map[string]any{"slug": "github-actions"}}
}

func ciRun(id int, path, event string, prs ...int) map[string]any {
	var of []map[string]any
	for _, n := range prs {
		of = append(of, map[string]any{"number": n})
	}
	return map[string]any{"id": id, "path": path, "event": event, "head_sha": head, "head_branch": "cage/x", "pull_requests": of, "head_repository": map[string]any{"full_name": "o/r"}}
}

// The CI check counts only as a job of a run of the CI workflow that a
// pull_request event of the pull request made: a check run of the same name
// and App that anything else made is not it.
func TestTheCICheckIsAJobOfThePullRequestsCIRun(t *testing.T) {
	testenv.NeedsPorts(t)
	const ci = ".github/workflows/ci.yml"
	job := func(id int, name string) []map[string]any { return []map[string]any{{"id": id, "name": name}} }
	for name, c := range map[string]struct {
		f    ciFake
		ok   bool
		fail bool
	}{
		"the job of the pull request's CI run": {
			f:  ciFake{checks: []map[string]any{ciCheckRun(91, "success")}, runs: []map[string]any{ciRun(500, ci, "pull_request", 7)}, jobs: map[string][]map[string]any{"500": job(91, "ci-ok")}},
			ok: true,
		},
		"a check run a workflow's token made (no job)": {
			f: ciFake{checks: []map[string]any{ciCheckRun(92, "success")}, runs: []map[string]any{ciRun(500, ci, "pull_request", 7)}, jobs: map[string][]map[string]any{"500": job(91, "ci-ok")}},
		},
		"a forged pass beside the real failure": {
			f: ciFake{checks: []map[string]any{ciCheckRun(92, "success"), ciCheckRun(91, "failure")}, runs: []map[string]any{ciRun(500, ci, "pull_request", 7)}, jobs: map[string][]map[string]any{"500": job(91, "ci-ok")}},
		},
		"a forged failure beside the real pass": {
			f:  ciFake{checks: []map[string]any{ciCheckRun(92, "failure"), ciCheckRun(91, "success")}, runs: []map[string]any{ciRun(500, ci, "pull_request", 7)}, jobs: map[string][]map[string]any{"500": job(91, "ci-ok")}},
			ok: true,
		},
		"a job of that name in another workflow": {
			f: ciFake{checks: []map[string]any{ciCheckRun(91, "success")}, runs: []map[string]any{ciRun(500, ".github/workflows/other.yml", "pull_request", 7)}, jobs: map[string][]map[string]any{"500": job(91, "ci-ok")}},
		},
		"a run of the CI workflow that a push made": {
			f: ciFake{checks: []map[string]any{ciCheckRun(91, "success")}, runs: []map[string]any{ciRun(500, ci, "push")}, jobs: map[string][]map[string]any{"500": job(91, "ci-ok")}},
		},
		"the CI run of another pull request with the same head": {
			f: ciFake{checks: []map[string]any{ciCheckRun(91, "success")}, runs: []map[string]any{ciRun(500, ci, "pull_request", 8)}, jobs: map[string][]map[string]any{"500": job(91, "ci-ok")}},
		},
		"another job of the CI run": {
			f: ciFake{checks: []map[string]any{ciCheckRun(91, "success")}, runs: []map[string]any{ciRun(500, ci, "pull_request", 7)}, jobs: map[string][]map[string]any{"500": job(91, "test")}},
		},
		"a fork's pull request: the run of its repository and branch": {
			f: ciFake{headRepo: "fork/r", headRef: "cage/x", checks: []map[string]any{ciCheckRun(91, "success")},
				runs: []map[string]any{{"id": 500, "path": ci, "event": "pull_request", "head_sha": head, "head_branch": "cage/x", "head_repository": map[string]any{"full_name": "fork/r"}}},
				jobs: map[string][]map[string]any{"500": job(91, "ci-ok")}},
			ok: true,
		},
		"a fork's pull request: a run of the repository's own": {
			f: ciFake{headRepo: "fork/r", headRef: "cage/x", checks: []map[string]any{ciCheckRun(91, "success")}, runs: []map[string]any{ciRun(500, ci, "pull_request", 7)}, jobs: map[string][]map[string]any{"500": job(91, "ci-ok")}},
		},
		"no check yet: Actions is not read": {
			f: ciFake{noActions: true},
		},
		"the token does not read Actions": {
			f:    ciFake{noActions: true, checks: []map[string]any{ciCheckRun(91, "success")}},
			fail: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := c.f
			if f.headRepo == "" {
				f.headRepo, f.headRef = "o/r", "cage/x"
			}
			srv := httptest.NewServer(&f)
			defer srv.Close()
			g := &GitHub{
				Base: srv.URL, Token: func(context.Context, string) (string, error) { return "t", nil }, HTTPClient: srv.Client(),
				App: "yagihash-cage-gate", CIApp: "github-actions", CICheck: "ci-ok", CIWorkflow: ci,
			}
			pr, err := g.PullRequest(context.Background(), repo, 7)
			if c.fail {
				if err == nil || !strings.Contains(err.Error(), "actions: read") {
					t.Fatalf("err = %v, want one that names actions: read", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if pr.CIOK != c.ok {
				t.Errorf("CIOK = %v, want %v", pr.CIOK, c.ok)
			}
		})
	}
}
