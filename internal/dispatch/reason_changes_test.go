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
	"github.com/yagihash/cage/internal/testenv"
)

func rv(id int, login, state, commit, body string) map[string]any {
	return map[string]any{"event": "reviewed", "id": id, "user": map[string]any{"login": login}, "state": state, "commit_id": commit, "body": body}
}

func changesInput(t *testing.T, open bool, timeline []map[string]any) Input {
	t.Helper()
	testenv.NeedsPorts(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/o/r/pulls":
			if open {
				w.Write([]byte(`[{"number":7,"head":{"sha":"abcdef123"}}]`))
				return
			}
			w.Write([]byte(`[]`))
		case "/repos/o/r/issues/7/timeline":
			json.NewEncoder(w).Encode(timeline)
		case "/repos/o/r/pulls/7/reviews/21/comments":
			w.Write([]byte(`[{"path":"a/b.go","line":12,"body":"wrong"}]`))
		default:
			t.Errorf("unexpected %s", r.URL)
		}
	}))
	t.Cleanup(srv.Close)
	return Input{Repo: "o/r", Branch: "cage/t", GitHub: github.New(&gate.GitHub{
		Base: srv.URL, Token: func(context.Context, string) (string, error) { return "t", nil }, HTTPClient: srv.Client(),
	})}
}

func TestChangesRequested(t *testing.T) {
	const rev, head = "yagihash-cage-reviewer[bot]", "abcdef123"
	dismissed := map[string]any{"event": "review_dismissed", "actor": map[string]any{"login": "x"}, "dismissed_review": map[string]any{"review_id": 21, "state": "changes_requested"}}
	for name, c := range map[string]struct {
		open     bool
		timeline []map[string]any
		want     *Kind
		contains []string
	}{
		"requested on head": {true, []map[string]any{rv(21, rev, "changes_requested", head, "fix the thing")}, kindp(Fix),
			[]string{"#7", "pullrequestreview-21", "fix the thing", "a/b.go:12", "wrong", "Fixed in <sha>", "wait for CI", "Follow-ups"}},
		"requested, then approved": {true, []map[string]any{rv(21, rev, "changes_requested", head, ""), rv(22, rev, "approved", head, "")}, nil, nil},
		"older commit":             {true, []map[string]any{rv(21, rev, "changes_requested", "old", "")}, nil, nil},
		"no review":                {true, nil, nil, nil},
		"dismissed":                {true, []map[string]any{rv(21, rev, "changes_requested", head, ""), dismissed}, nil, nil},
		"no open pull":             {false, nil, nil, nil},
		"handed to the user": {true, []map[string]any{rv(21, rev, "changes_requested", head, ""), rv(22, rev, "commented", head, "<!-- cage:ask-user -->\nwhy")}, kindp(Waiting),
			[]string{"handed", "user"}},
		"user answered the hand-over": {true, []map[string]any{rv(21, rev, "changes_requested", head, ""), rv(22, rev, "commented", head, "<!-- cage:ask-user -->"),
			{"event": "commented", "actor": map[string]any{"login": "yagihash"}, "body": "go on"}}, kindp(Fix), nil},
		"user requested changes": {true, []map[string]any{rv(23, "yagihash", "changes_requested", head, "no")}, kindp(Waiting), []string{"yagihash", "requested changes"}},
		"user requested, dismissed": {true, []map[string]any{rv(23, "yagihash", "changes_requested", head, "no"),
			{"event": "review_dismissed", "actor": map[string]any{"login": "yagihash"}, "dismissed_review": map[string]any{"review_id": 23}}}, nil, nil},
		"user requested, then approved": {true, []map[string]any{rv(23, "yagihash", "changes_requested", head, ""), rv(24, "yagihash", "approved", head, "")}, nil, nil},
	} {
		f, err := ChangesRequested{}.Check(context.Background(), changesInput(t, c.open, c.timeline))
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if (f != nil) != (c.want != nil) {
			t.Errorf("%s: finding %+v, want kind %v", name, f, c.want)
			continue
		}
		if f == nil {
			continue
		}
		if f.Reason != "changes-requested" || f.Kind != *c.want {
			t.Errorf("%s: %+v", name, f)
		}
		for _, s := range c.contains {
			if !strings.Contains(f.Message, s) {
				t.Errorf("%s: message lacks %q: %s", name, s, f.Message)
			}
		}
	}
}

func kindp(k Kind) *Kind { return &k }
