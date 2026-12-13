package github

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/yagihash/cage/internal/testenv"
)

// fakeIssues is a repository's issues, and whether pinning is allowed.
type fakeIssues struct {
	issues   []map[string]any
	pinned   bool
	canPin   bool
	patched  []string
	created  int
	pinCalls int
}

func (f *fakeIssues) handler(t *testing.T) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/issues":
			if r.URL.Query().Get("creator") != "bot[bot]" || r.URL.Query().Get("state") != "open" {
				t.Errorf("listed with %v", r.URL.Query())
			}
			json.NewEncoder(w).Encode(f.issues)
		case r.Method == http.MethodPost && r.URL.Path == "/repos/o/r/issues":
			f.created++
			json.NewEncoder(w).Encode(map[string]any{"number": 7, "html_url": "https://github.com/o/r/issues/7", "node_id": "N7"})
		case r.Method == http.MethodPatch && r.URL.Path == "/repos/o/r/issues/3":
			var b map[string]string
			json.NewDecoder(r.Body).Decode(&b)
			f.patched = append(f.patched, b["body"])
		case r.Method == http.MethodPost && r.URL.Path == "/graphql":
			var b struct{ Query string }
			json.NewDecoder(r.Body).Decode(&b)
			switch {
			case strings.Contains(b.Query, "isPinned"):
				json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"node": map[string]any{"isPinned": f.pinned}}})
			case !f.canPin:
				json.NewEncoder(w).Encode(map[string]any{"errors": []map[string]any{{"message": "Resource not accessible by integration"}}})
			default:
				f.pinCalls++
				f.pinned = true
				json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{}})
			}
		default:
			http.Error(w, "unexpected "+r.Method+" "+r.URL.String(), http.StatusTeapot)
		}
	})
}

// The issue is found by its title and its author, written when its body
// differs, and pinned once.
func TestPublishIssue(t *testing.T) {
	testenv.NeedsPorts(t)
	f := &fakeIssues{canPin: true, issues: []map[string]any{
		{"number": 1, "title": "report", "html_url": "u1", "body": "x", "node_id": "N1", "pull_request": map[string]any{}},
		{"number": 2, "title": "other", "html_url": "u2", "body": "x", "node_id": "N2"},
		{"number": 3, "title": "report", "html_url": "https://github.com/o/r/issues/3", "body": "old", "node_id": "N3"},
	}}
	srv := httptest.NewServer(f.handler(t))
	defer srv.Close()
	g := ciGitHub(t, srv)
	is, err := g.PublishIssue(t.Context(), repo, "bot[bot]", "report", "new")
	if err != nil || is.Number != 3 || !is.Pinned || len(f.patched) != 1 || f.patched[0] != "new" || f.created != 0 || f.pinCalls != 1 {
		t.Fatalf("issue = %+v, %v; %+v", is, err, f)
	}
	// The same body again: nothing is written, and the pin is kept.
	f.issues[2]["body"] = "new"
	if is, err = g.PublishIssue(t.Context(), repo, "bot[bot]", "report", "new"); err != nil || len(f.patched) != 1 || f.pinCalls != 1 || !is.Pinned {
		t.Errorf("again: %+v, %v; %+v", is, err, f)
	}
}

// With no issue, one is opened; a pin that fails is reported with the issue.
func TestPublishIssueCreatesAndReportsAPinFailure(t *testing.T) {
	testenv.NeedsPorts(t)
	f := &fakeIssues{}
	srv := httptest.NewServer(f.handler(t))
	defer srv.Close()
	g := ciGitHub(t, srv)
	is, err := g.PublishIssue(t.Context(), repo, "bot[bot]", "report", "body")
	var pe *PinError
	if !errors.As(err, &pe) || is.Number != 7 || is.Pinned || f.created != 1 {
		t.Errorf("issue = %+v, %v; %+v", is, err, f)
	}
	if _, err := g.PublishIssue(t.Context(), repo, "bot[bot]", "report", strings.Repeat("x", MaxIssueBody+1)); err == nil {
		t.Error("a body GitHub refuses was sent")
	}
}

// A full page without the report is an error, not a second issue; a body that
// differs only in line endings is not written again.
func TestPublishIssueFullPageAndLineEndings(t *testing.T) {
	testenv.NeedsPorts(t)
	f := &fakeIssues{canPin: true, pinned: true}
	for i := range pageMax {
		f.issues = append(f.issues, map[string]any{"number": 100 + i, "title": "t", "node_id": "N"})
	}
	srv := httptest.NewServer(f.handler(t))
	defer srv.Close()
	g := ciGitHub(t, srv)
	if _, err := g.PublishIssue(t.Context(), repo, "bot[bot]", "report", "b"); err == nil || f.created != 0 {
		t.Errorf("err = %v, created %d", err, f.created)
	}
	f.issues = []map[string]any{{"number": 3, "title": "report ", "html_url": "u", "body": "a\r\nb", "node_id": "N3"}}
	if is, err := g.PublishIssue(t.Context(), repo, "bot[bot]", "report", "a\nb\n"); err != nil || is.Number != 3 || len(f.patched) != 0 || f.pinCalls != 0 {
		t.Errorf("issue = %+v, %v; %+v", is, err, f)
	}
}
