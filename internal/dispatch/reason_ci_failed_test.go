package dispatch

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/yagihash/cage/internal/gate"
	"github.com/yagihash/cage/internal/github"
	"github.com/yagihash/cage/internal/task"
	"github.com/yagihash/cage/internal/testenv"
)

func ciInput(t *testing.T, pulls []map[string]any, ciOK []map[string]any) Input {
	t.Helper()
	testenv.NeedsPorts(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/repos/o/r/pulls":
			json.NewEncoder(w).Encode(pulls)
		case r.URL.Query().Get("check_name") == "ci-ok":
			json.NewEncoder(w).Encode(map[string]any{"check_runs": ciOK})
		default:
			json.NewEncoder(w).Encode(map[string]any{"check_runs": []map[string]any{
				{"name": "go", "status": "completed", "conclusion": "failure", "details_url": "https://github.com/o/r/actions/runs/55/job/1", "app": map[string]any{"slug": "github-actions"}},
			}})
		}
	}))
	t.Cleanup(srv.Close)
	return Input{
		Task: task.Task{Name: "t"}, Repo: "o/r", Branch: "cage/t",
		GitHub: github.New(&gate.GitHub{Base: srv.URL, Token: func(context.Context, string) (string, error) { return "t", nil }, HTTPClient: srv.Client(), CIApp: "github-actions", CICheck: "ci-ok"}),
	}
}

func ciOK(status, conclusion string) []map[string]any {
	return []map[string]any{{"name": "ci-ok", "status": status, "conclusion": conclusion, "details_url": "https://github.com/o/r/actions/runs/55/job/9", "app": map[string]any{"slug": "github-actions"}}}
}

func TestCIFailedHolds(t *testing.T) {
	pull := []map[string]any{{"number": 7, "draft": true, "head": map[string]any{"sha": "abc123"}}}
	f, err := CIFailed{}.Check(context.Background(), ciInput(t, pull, ciOK("completed", "failure")))
	if err != nil || f == nil || f.Kind != Fix {
		t.Fatalf("got %+v, %v", f, err)
	}
	for _, want := range []string{"#7", "abc123", "https://github.com/o/r/actions/runs/55", "go", "do not just re-run", "push"} {
		if !strings.Contains(f.Message, want) {
			t.Errorf("message lacks %q: %s", want, f.Message)
		}
	}
}

func TestCIFailedDoesNotHold(t *testing.T) {
	pull := []map[string]any{{"number": 7, "head": map[string]any{"sha": "abc123"}}}
	for name, in := range map[string]Input{
		"running":  ciInput(t, pull, ciOK("in_progress", "")),
		"no check": ciInput(t, pull, nil),
		"no pull":  ciInput(t, nil, ciOK("completed", "failure")),
	} {
		if f, err := (CIFailed{}).Check(context.Background(), in); f != nil || err != nil {
			t.Errorf("%s: %+v, %v", name, f, err)
		}
	}
}

// A pass on the head is Mended, not just absent: the count of wakes is
// forgotten only then.
func TestCIFailedIsMendedWhenCIPassed(t *testing.T) {
	pull := []map[string]any{{"number": 7, "head": map[string]any{"sha": "abc123"}}}
	f, err := CIFailed{}.Check(context.Background(), ciInput(t, pull, ciOK("completed", "success")))
	if err != nil || f == nil || f.Kind != Mended {
		t.Errorf("got %+v, %v", f, err)
	}
}

func TestCIFailedNeedsGitHub(t *testing.T) {
	if _, err := (CIFailed{}).Check(context.Background(), Input{}); err == nil {
		t.Error("no GitHub: no error")
	}
}

func TestCIFailedNamesEachFailedRun(t *testing.T) {
	pull := []map[string]any{{"number": 7, "head": map[string]any{"sha": "abc123"}}}
	two := append(ciOK("completed", "failure"), map[string]any{"name": "ci-ok", "status": "completed", "conclusion": "timed_out", "details_url": "https://github.com/o/r/actions/runs/66/job/9", "app": map[string]any{"slug": "github-actions"}})
	f, err := CIFailed{}.Check(context.Background(), ciInput(t, pull, two))
	if err != nil || f == nil {
		t.Fatalf("got %+v, %v", f, err)
	}
	for _, want := range []string{"actions/runs/55", "actions/runs/66"} {
		if !strings.Contains(f.Message, want) {
			t.Errorf("message lacks %q: %s", want, f.Message)
		}
	}
}
