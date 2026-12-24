package gate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/yagihash/cage/internal/testenv"
)

func contentsURL(path, commit string) string {
	return "https://api.github.com/repos/o/r/contents/" + path + "?ref=" + commit
}

// with serves f, with the answers of over (by path) in place of its own on
// the first page, and nothing on the later ones.
func with(t *testing.T, f http.Handler, over map[string]any) *GitHub {
	t.Helper()
	testenv.NeedsPorts(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		v, ok := over[r.URL.Path]
		switch {
		case !ok:
			f.ServeHTTP(w, r)
		case r.URL.Query().Get("page") > "1":
			w.Write([]byte("[]"))
		default:
			json.NewEncoder(w).Encode(v)
		}
	}))
	t.Cleanup(srv.Close)
	return &GitHub{
		Base: srv.URL, Token: func(context.Context, string) (string, error) { return "t", nil }, HTTPClient: srv.Client(),
		App: "yagihash-cage-gate", CIApp: "github-actions", CICheck: "ci-ok", CIWorkflow: DefaultCIWorkflow,
	}
}

func ranAt(run map[string]any, at string) map[string]any {
	run["created_at"] = at
	return run
}

// A CI run is of the merge into the base the pull request had when the run
// was made. One that may be of another base does not count, and the check
// says why it waits.
func TestCIOfAnotherBaseDoesNotCount(t *testing.T) {
	const ci = DefaultCIWorkflow
	changed := []map[string]any{{"event": "base_ref_changed", "created_at": "2026-12-01T10:00:00Z"}}
	other := func(closed any) []map[string]any {
		return []map[string]any{{"number": 7, "created_at": "2026-12-01T07:00:00Z"}, {"number": 8, "created_at": "2026-12-01T09:00:00Z", "closed_at": closed}}
	}
	early, late := ranAt(ciRun(500, ci, "pull_request", 7), "2026-12-01T09:30:00Z"), ranAt(ciRun(501, ci, "pull_request", 7), "2026-12-01T10:00:02Z")
	otherBranch := ranAt(ciRun(500, ci, "pull_request", 7), "2026-12-01T09:30:00Z")
	otherBranch["head_branch"] = "cage/y"
	for name, c := range map[string]struct {
		events, pulls, runs []map[string]any
		checks              []map[string]any
		ok                  bool
		why                 string
	}{
		"no change of the base":                    {nil, nil, []map[string]any{early}, nil, true, ""},
		"it ran before the change":                 {changed, nil, []map[string]any{early}, nil, false, "CI ran before the base was changed to main"},
		"it ran after the change":                  {changed, nil, []map[string]any{late}, nil, true, ""},
		"it ran in the second of the change":       {changed, nil, []map[string]any{ranAt(ciRun(500, ci, "pull_request", 7), "2026-12-01T10:00:00Z")}, nil, false, "CI ran before"},
		"it failed before, and passed after":       {changed, nil, []map[string]any{early, late}, []map[string]any{ciCheckRun(500, "failure"), ciCheckRun(501, "success")}, true, ""},
		"it passed before, and failed after":       {changed, nil, []map[string]any{early, late}, []map[string]any{ciCheckRun(500, "success"), ciCheckRun(501, "failure")}, false, ""},
		"another open pull request of the branch":  {nil, other(nil), []map[string]any{early}, nil, false, "may be of #8, which has the same branch and may have another base: close #8 and push"},
		"another, closed since":                    {nil, other("2026-12-01T09:40:00Z"), []map[string]any{early}, nil, false, "may be of #8, which has the same branch and may have another base: push"},
		"another, closed just before the run":      {nil, other("2026-12-01T09:29:58Z"), []map[string]any{early}, nil, false, "may be of #8"},
		"another, closed long before the run":      {nil, other("2026-12-01T09:10:00Z"), []map[string]any{early}, nil, true, ""},
		"another, opened after the run":            {nil, other(nil), []map[string]any{ranAt(ciRun(500, ci, "pull_request", 8, 7), "2026-12-01T08:00:00Z")}, nil, true, ""},
		"a run of another branch at the same head": {nil, nil, []map[string]any{otherBranch}, nil, false, ""},
	} {
		t.Run(name, func(t *testing.T) {
			f := &ciFake{headRepo: "o/r", headRef: "cage/x", checks: c.checks, runs: c.runs, jobs: map[string][]map[string]any{}}
			for _, r := range c.runs {
				f.jobs[fmt.Sprint(r["id"])] = []map[string]any{{"id": r["id"], "name": "ci-ok"}}
				if c.checks == nil {
					f.checks = append(f.checks, ciCheckRun(r["id"].(int), "success"))
				}
			}
			g := with(t, f, map[string]any{"/repos/o/r/issues/7/timeline": c.events, "/repos/o/r/pulls": c.pulls})
			pr, err := g.PullRequest(context.Background(), repo, 7)
			if err != nil {
				t.Fatal(err)
			}
			if pr.CIOK != c.ok || (c.why == "") != (pr.OldCI == "") || !strings.Contains(pr.OldCI, c.why) {
				t.Errorf("CIOK = %v, OldCI = %q; want %v, %q", pr.CIOK, pr.OldCI, c.ok, c.why)
			}
			d := decide(t, newGate(t, nil), pr)
			if c.why != "" && !slices.Contains(d.Missing, pr.OldCI) {
				t.Errorf("the check does not say why: %q", d.Missing)
			}
		})
	}
}

// The head may leave and come back between the two reads of it: the list of
// files tells which commit it is of.
func TestFilesOfAnotherCommitAreNotTheHeads(t *testing.T) {
	file := func(name, status, commit string) map[string]any {
		return map[string]any{"filename": name, "status": status, "contents_url": contentsURL(name, commit)}
	}
	many := make([]map[string]any, maxCompareFiles)
	for i := range many {
		many[i] = file(fmt.Sprint(i), "removed", "base")
	}
	for name, c := range map[string]struct {
		files, compare []map[string]any
		want           []string
		fail           string
	}{
		"of the head":                             {[]map[string]any{file("a.go", "modified", head), file("b.go", "removed", "base")}, nil, []string{"a.go", "b.go"}, ""},
		"of another commit":                       {[]map[string]any{file("docs/a.md", "modified", "away")}, nil, nil, "not at the head commit"},
		"it does not tell":                        {[]map[string]any{{"filename": "a.go", "status": "added"}}, nil, nil, "not at the head commit"},
		"removed files only":                      {[]map[string]any{file("docs/a.md", "removed", "base")}, []map[string]any{file(".github/x.yml", "removed", "base")}, []string{".github/x.yml"}, ""},
		"removed files only, too many to compare": {[]map[string]any{file("docs/a.md", "removed", "base")}, many, nil, "cannot tell which commit"},
	} {
		t.Run(name, func(t *testing.T) {
			g := with(t, &ciFake{headRepo: "o/r", headRef: "cage/x"}, map[string]any{
				"/repos/o/r/pulls/7/files":          c.files,
				"/repos/o/r/compare/main..." + head: map[string]any{"files": c.compare},
			})
			pr, err := g.PullRequest(context.Background(), repo, 7)
			if c.fail != "" {
				if err == nil || !strings.Contains(err.Error(), c.fail) {
					t.Fatalf("err = %v, want %q", err, c.fail)
				}
				return
			}
			if err != nil || !slices.Equal(pr.Files, c.want) {
				t.Errorf("files %q, err %v; want %q", pr.Files, err, c.want)
			}
		})
	}
}

// What was read is of the base at the first read: another base at the
// second one is a pull request that moved.
func TestABaseThatChangesDuringTheReadIsReadAgain(t *testing.T) {
	reads := 0
	f := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/o/r/pulls/7" {
			(&ciFake{}).ServeHTTP(w, r)
			return
		}
		base := []string{"main", "other"}[min(reads, 1)]
		reads++
		json.NewEncoder(w).Encode(map[string]any{"number": 7, "state": "open",
			"base": map[string]any{"ref": base, "repo": map[string]any{"full_name": "o/r", "default_branch": "main"}}, "head": map[string]any{"sha": head}})
	})
	if _, err := with(t, f, nil).PullRequest(context.Background(), repo, 7); !errors.Is(err, errMoved) {
		t.Errorf("err = %v, want errMoved", err)
	}
}
