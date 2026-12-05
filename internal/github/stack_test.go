package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/yagihash/cage/internal/testenv"
)

// A task's branches are those of the one rule, and its open pull requests
// those of its branches, all of them (ADR-071).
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
			json.NewEncoder(w).Encode(map[string]any{"state": "closed", "merged_at": "2026-12-04T00:00:00Z"})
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
		`[{"number":5,"state":"closed","merged_at":"x"},{"number":3,"state":"closed"}]`: {Merged: 1, Closed: 1, Last: PullMerged},
		`[{"number":3,"state":"closed","merged_at":"x"},{"number":5,"state":"closed"}]`: {Merged: 1, Closed: 1, Last: PullClosed},
		`[]`: {},
	} {
		body = b
		if got, err := g.PullsOfBranch(context.Background(), repo, "cage/x"); got != want || err != nil {
			t.Errorf("%s: %+v, %v", b, got, err)
		}
	}
}
