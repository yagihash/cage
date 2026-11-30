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
		default:
			if strings.HasPrefix(r.URL.Path, "/repos/o/r/pulls/7/reviews/") && strings.HasSuffix(r.URL.Path, "/comments") {
				w.Write([]byte(`[{"path":"a/b.go","line":12,"body":"wrong"}]`))
				return
			}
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
		"requested, then approved": {true, []map[string]any{rv(21, rev, "changes_requested", head, ""), rv(22, rev, "approved", head, "")}, kindp(Mended), nil},
		"older commit":             {true, []map[string]any{rv(21, rev, "changes_requested", "old", "")}, nil, nil},
		"no review":                {true, nil, nil, nil},
		"dismissed":                {true, []map[string]any{rv(21, rev, "changes_requested", head, ""), dismissed}, kindp(Mended), nil},
		"no open pull":             {false, nil, nil, nil},
		"handed to the user":       {true, []map[string]any{rv(21, rev, "changes_requested", head, ""), rv(22, rev, "commented", head, "<!-- cage:ask-user -->\nwhy")}, kindp(Mended), nil},
		"user answered the hand-over": {true, []map[string]any{rv(21, rev, "changes_requested", head, ""), rv(22, rev, "commented", head, "<!-- cage:ask-user -->"),
			{"event": "commented", "actor": map[string]any{"login": "yagihash"}, "body": "go on"}}, kindp(Fix), nil},
		"user requested changes":         {true, []map[string]any{rv(21, "yagihash", "changes_requested", head, "no")}, kindp(Fix), []string{"The user's review", "pullrequestreview-21", "no", "a/b.go:12", "Fixed in <sha>"}},
		"user requested on older commit": {true, []map[string]any{rv(23, "yagihash", "changes_requested", "old", "no")}, kindp(Waiting), []string{"yagihash", "will look again"}},
		"both requested": {true, []map[string]any{rv(21, rev, "changes_requested", head, "r body"), rv(21, "yagihash", "changes_requested", head, "u body")}, kindp(Fix),
			[]string{"The reviewer's review", "r body", "The user's review", "u body"}},
		"reviewer on head, user on older": {true, []map[string]any{rv(23, "yagihash", "changes_requested", "old", "no"), rv(21, rev, "changes_requested", head, "r body")}, kindp(Fix),
			[]string{"The reviewer's review", "will look again"}},
		"user requested after the hand-over": {true, []map[string]any{rv(20, rev, "changes_requested", head, ""), rv(22, rev, "commented", head, "<!-- cage:ask-user -->"),
			rv(21, "yagihash", "changes_requested", head, "u body")}, kindp(Fix), []string{"The user's review", "u body"}},
		"user comment is none": {true, []map[string]any{{"event": "commented", "actor": map[string]any{"login": "yagihash"}, "body": "hm"}}, nil, nil},
		"user requested, dismissed": {true, []map[string]any{rv(23, "yagihash", "changes_requested", head, "no"),
			{"event": "review_dismissed", "actor": map[string]any{"login": "yagihash"}, "dismissed_review": map[string]any{"review_id": 23}}}, kindp(Mended), nil},
		"user's request dismissed, reviewer's on older stands": {true, []map[string]any{rv(20, rev, "changes_requested", "old", ""), rv(23, "yagihash", "changes_requested", head, "no"),
			{"event": "review_dismissed", "actor": map[string]any{"login": "yagihash"}, "dismissed_review": map[string]any{"review_id": 23}}}, nil, nil},
		"handed over, user's request on older stands": {true, []map[string]any{rv(23, "yagihash", "changes_requested", "old", "no"), rv(21, rev, "changes_requested", head, ""),
			rv(22, rev, "commented", head, "<!-- cage:ask-user -->")}, kindp(Waiting), []string{"will look again"}},
		"user requested, then approved": {true, []map[string]any{rv(23, "yagihash", "changes_requested", head, ""), rv(24, "yagihash", "approved", head, "")}, kindp(Mended), nil},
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
		if f.Kind == Mended && c.want != nil && *c.want == Mended {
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
