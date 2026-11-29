package gate

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/yagihash/cage/internal/testenv"
)

func TestTimeline(t *testing.T) {
	testenv.NeedsPorts(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/o/r/issues/7/timeline" {
			t.Errorf("unexpected %s", r.URL)
		}
		json.NewEncoder(w).Encode([]map[string]any{
			{"event": "reviewed", "id": 11, "user": map[string]any{"login": "rev[bot]"}, "state": "changes_requested", "commit_id": "abc", "body": "no"},
			{"event": "reviewed", "id": 12, "user": map[string]any{"login": "rev[bot]"}, "state": "pending"},
			{"event": "commented", "actor": map[string]any{"login": "me"}, "body": "hi"},
			{"event": "review_dismissed", "actor": map[string]any{"login": "me"}, "dismissed_review": map[string]any{"review_id": 11, "state": "changes_requested"}},
			{"event": "labeled"},
		})
	}))
	defer srv.Close()
	g := &GitHub{Base: srv.URL, Token: func(context.Context, string) (string, error) { return "t", nil }, HTTPClient: srv.Client()}
	got, err := g.Timeline(context.Background(), "o/r", 7)
	if err != nil {
		t.Fatal(err)
	}
	want := Timeline{
		Talk:       []Talk{{Login: "rev[bot]", State: "CHANGES_REQUESTED", CommitID: "abc", Body: "no", ReviewID: 11}, {Login: "me", Body: "hi"}},
		Dismissals: []Dismissal{{Actor: "me", ReviewID: 11, WasState: "changes_requested"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}
