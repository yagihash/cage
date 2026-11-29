package dispatch

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/yagihash/cage/internal/gate"
	"github.com/yagihash/cage/internal/testenv"
)

func conflictInput(t *testing.T, list, pull string, compareOK bool) Input {
	t.Helper()
	testenv.NeedsPorts(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/o/r/pulls":
			if r.URL.Query().Get("state") == "closed" {
				w.Write([]byte(`[{"number":9,"title":"add x","merged_at":"2026-01-03T00:00:00Z"}]`))
				return
			}
			w.Write([]byte(list))
		case "/repos/o/r/pulls/7":
			w.Write([]byte(pull))
		case "/repos/o/r/compare/main...cage/t":
			if !compareOK {
				http.Error(w, "no", http.StatusInternalServerError)
				return
			}
			w.Write([]byte(`{"merge_base_commit":{"commit":{"committer":{"date":"2026-01-02T00:00:00Z"}}}}`))
		default:
			t.Errorf("unexpected %s", r.URL)
		}
	}))
	t.Cleanup(srv.Close)
	return Input{Repo: "o/r", Branch: "cage/t", GitHub: &gate.GitHub{
		Base: srv.URL, Token: func(context.Context, string) (string, error) { return "t", nil }, HTTPClient: srv.Client(),
	}}
}

func TestConflictReason(t *testing.T) {
	const open = `[{"number":7}]`
	for name, c := range map[string]struct {
		list, pull string
		compareOK  bool
		hold       bool
		contains   []string
		without    string
	}{
		"conflict": {open, `{"number":7,"mergeable":false,"mergeable_state":"dirty"}`, true, true,
			[]string{"#7", "conflicts with main", "#9 add x", "step 6"}, ""},
		"conflict, merged list unreadable": {open, `{"number":7,"mergeable":false,"mergeable_state":"dirty"}`, false, true,
			[]string{"#7", "step 6"}, "#9"},
		"not computed yet": {open, `{"number":7,"mergeable":null,"mergeable_state":"unknown"}`, true, false, nil, ""},
		"behind only":      {open, `{"number":7,"mergeable":true,"mergeable_state":"behind"}`, true, false, nil, ""},
		"clean":            {open, `{"number":7,"mergeable":true,"mergeable_state":"clean"}`, true, false, nil, ""},
		"no open pull":     {`[]`, ``, true, false, nil, ""},
	} {
		f, err := Conflict{}.Check(context.Background(), conflictInput(t, c.list, c.pull, c.compareOK))
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if (f != nil) != c.hold {
			t.Errorf("%s: finding %+v, want hold=%v", name, f, c.hold)
			continue
		}
		if f == nil {
			continue
		}
		if f.Reason != "conflict" || f.Kind != Fix {
			t.Errorf("%s: %+v", name, f)
		}
		for _, s := range c.contains {
			if !strings.Contains(f.Message, s) {
				t.Errorf("%s: message lacks %q: %s", name, s, f.Message)
			}
		}
		if c.without != "" && strings.Contains(f.Message, c.without) {
			t.Errorf("%s: message has %q", name, c.without)
		}
	}
}

func TestConflictReasonReturnsReadErrors(t *testing.T) {
	in := conflictInput(t, `oops`, ``, true)
	if f, err := (Conflict{}).Check(context.Background(), in); err == nil || f != nil {
		t.Errorf("got %+v, %v; want an error", f, err)
	}
}
