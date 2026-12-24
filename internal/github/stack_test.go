package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/yagihash/cage/internal/testenv"
)

// A task's branches are those of the one rule, and its open pull requests
// those of its branches, all of them.
func TestTaskBranchesAndPulls(t *testing.T) {
	testenv.NeedsPorts(t)
	const name = "00042-brave-otter"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/repos/o/r/git/matching-refs/heads/cage/"+name:
			json.NewEncoder(w).Encode([]map[string]any{
				{"ref": "refs/heads/cage/" + name + "/1", "object": map[string]any{"sha": "a1"}},
				{"ref": "refs/heads/cage/" + name + "/2", "object": map[string]any{"sha": "a2"}},
				{"ref": "refs/heads/cage/" + name + "-x", "object": map[string]any{"sha": "zz"}},
				{"ref": "refs/heads/cage/" + name + "/2/x", "object": map[string]any{"sha": "zz"}},
			})
		case r.URL.Path == "/repos/o/r/pulls" && r.URL.Query().Get("head") == "o:cage/"+name+"/1" && r.URL.Query().Get("state") == "open":
			json.NewEncoder(w).Encode([]map[string]any{{"number": 9, "title": "first", "html_url": "https://github.com/o/r/pull/9", "head": map[string]any{"sha": "a1"}, "base": map[string]any{"ref": "main"}}})
		case r.URL.Path == "/repos/o/r/pulls" && r.URL.Query().Get("head") == "o:cage/"+name+"/2":
			json.NewEncoder(w).Encode([]map[string]any{{"number": 10, "title": "second", "html_url": "https://github.com/o/r/pull/10", "draft": true, "head": map[string]any{"sha": "a2"}, "base": map[string]any{"ref": "cage/" + name + "/1"}}})
		case r.URL.Path == "/repos/o/r/pulls/9":
			json.NewEncoder(w).Encode(map[string]any{"state": "closed", "merged_at": "2026-12-04T00:00:00Z", "base": map[string]any{"ref": "main", "repo": map[string]any{"default_branch": "main"}}})
		case r.URL.Path == "/repos/o/r/pulls/10":
			json.NewEncoder(w).Encode(map[string]any{"state": "closed", "merged_at": nil})
		case r.URL.Path == "/repos/o/r/pulls/11":
			json.NewEncoder(w).Encode(map[string]any{"state": "open"})
		default:
			http.Error(w, "unexpected "+r.URL.String(), http.StatusTeapot)
		}
	}))
	defer srv.Close()
	g := ciGitHub(t, srv)
	ctx := context.Background()
	branches, err := g.TaskBranches(ctx, repo, name)
	if err != nil || !reflect.DeepEqual(branches, map[string]string{"cage/" + name + "/1": "a1", "cage/" + name + "/2": "a2"}) {
		t.Fatalf("branches = %v, %v", branches, err)
	}
	if _, err := g.TaskBranches(ctx, repo, "../x"); err == nil {
		t.Error("a name that is not a task's was read")
	}
	pulls, err := g.OpenTaskPulls(ctx, repo, []string{"cage/" + name + "/2", "cage/" + name + "/1", "cage/" + name + "/2"})
	want := []TaskPull{
		{OpenPull{Number: 9, Head: "a1", Title: "first", URL: "https://github.com/o/r/pull/9"}, "cage/" + name + "/1", "main"},
		{OpenPull{Number: 10, Head: "a2", Draft: true, Title: "second", URL: "https://github.com/o/r/pull/10"}, "cage/" + name + "/2", "cage/" + name + "/1"},
	}
	if err != nil || !reflect.DeepEqual(pulls, want) {
		t.Errorf("pulls = %+v, %v", pulls, err)
	}
	for n, want := range map[int]PullEnd{9: PullMerged, 10: PullClosed, 11: PullOpen} {
		if got, err := g.PullEndOf(ctx, repo, n); got != want || err != nil {
			t.Errorf("#%d: %v, %v; want %v", n, got, err, want)
		}
	}
}

// The newest pull request of a branch is what became of it: one opened
// again remakes the one closed before.
func TestPullsOfBranchLast(t *testing.T) {
	testenv.NeedsPorts(t)
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(body)) }))
	defer srv.Close()
	g := ciGitHub(t, srv)
	for b, want := range map[string]BranchPulls{
		`[{"number":5,"state":"closed","merged_at":"x","base":{"ref":"main","repo":{"default_branch":"main"}}},{"number":3,"state":"closed"}]`: {Merged: 1, Closed: 1, Last: PullMerged},
		`[{"number":3,"state":"closed","merged_at":"x","base":{"ref":"main","repo":{"default_branch":"main"}}},{"number":5,"state":"closed"}]`: {Merged: 1, Closed: 1, Last: PullClosed},
		`[]`: {},
	} {
		body = b
		if got, err := g.PullsOfBranch(context.Background(), repo, "cage/x"); got != want || err != nil {
			t.Errorf("%s: %+v, %v", b, got, err)
		}
	}
}

// A merge into another branch than the default one ends nothing by itself:
// what counts is whether that branch then came to the default one.
func TestAMergeIntoAnotherBranchIsFollowed(t *testing.T) {
	testenv.NeedsPorts(t)
	pull := func(n int, base, merged string) map[string]any {
		state := "closed"
		var at any = merged
		switch merged {
		case "open":
			state, at = "open", nil
		case "":
			at = nil
		}
		return map[string]any{"number": n, "state": state, "merged_at": at, "merge_commit_sha": "m", "base": map[string]any{"ref": base, "repo": map[string]any{"default_branch": "main"}}}
	}
	const t1, t2, t3 = "2026-12-01T01:00:00Z", "2026-12-01T02:00:00Z", "2026-12-01T03:00:00Z"
	for name, c := range map[string]struct {
		pull  map[string]any
		from  map[string][]map[string]any // by head branch
		ahead any
		want  PullEnd
		fails bool
	}{
		"into the default branch":                   {pull: pull(1, "main", t1), want: PullMerged},
		"into a branch with no pull request":        {pull: pull(1, "x", t1), ahead: 2, want: PullClosed},
		"and merged from there by hand":             {pull: pull(1, "x", t1), ahead: 0, want: PullMerged},
		"and the branch merged later (squashed)":    {pull: pull(1, "x", t1), from: map[string][]map[string]any{"x": {pull(2, "main", t2)}}, ahead: 2, want: PullMerged},
		"and the branch had merged before":          {pull: pull(1, "x", t2), from: map[string][]map[string]any{"x": {pull(2, "main", t1)}}, ahead: 2, want: PullClosed},
		"and the branch's is open":                  {pull: pull(1, "x", t1), from: map[string][]map[string]any{"x": {pull(2, "main", "open")}}, ahead: 2, want: PullOpen},
		"and the branch's was closed":               {pull: pull(1, "x", t1), from: map[string][]map[string]any{"x": {pull(2, "main", "")}}, ahead: 2, want: PullClosed},
		"down two branches":                         {pull: pull(1, "x", t1), from: map[string][]map[string]any{"x": {pull(2, "y", t2)}, "y": {pull(3, "main", t3)}}, ahead: 2, want: PullMerged},
		"in a circle":                               {pull: pull(1, "x", t1), from: map[string][]map[string]any{"x": {pull(2, "y", t1)}, "y": {pull(3, "x", t1)}}, ahead: 2, fails: true},
		"and the comparison tells nothing":          {pull: pull(1, "x", t1), fails: true},
		"closed without a merge, on another branch": {pull: pull(1, "x", ""), want: PullClosed},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/repos/o/r/pulls/1":
				json.NewEncoder(w).Encode(c.pull)
			case "/repos/o/r/pulls":
				list := c.from[strings.TrimPrefix(r.URL.Query().Get("head"), "o:")]
				if r.URL.Query().Get("head") == "o:cage/x" {
					list = []map[string]any{c.pull}
				}
				if list == nil {
					list = []map[string]any{}
				}
				json.NewEncoder(w).Encode(list)
			case "/repos/o/r/compare/main...m":
				json.NewEncoder(w).Encode(map[string]any{"ahead_by": c.ahead})
			default:
				http.Error(w, "unexpected "+r.URL.String(), http.StatusTeapot)
			}
		}))
		g := ciGitHub(t, srv)
		got, err := g.PullEndOf(context.Background(), repo, 1)
		if (err != nil) != c.fails || !c.fails && got != c.want {
			t.Errorf("%s: %v, %v; want %v (an error: %v)", name, got, err, c.want, c.fails)
		}
		st, err := g.PullsOfBranch(context.Background(), repo, "cage/x")
		if (err != nil) != c.fails || !c.fails && (st.Last != c.want || st.Open+st.Merged+st.Closed != 1) {
			t.Errorf("%s: of the branch %+v, %v", name, st, err)
		}
		srv.Close()
	}
}
