package dispatch

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/yagihash/cage/internal/gate"
	"github.com/yagihash/cage/internal/github"
	"github.com/yagihash/cage/internal/state"
	"github.com/yagihash/cage/internal/testenv"
)

// What the dispatcher reads of a timeline agrees with the gate: an approval
// from before a base change hides no give-up, and a request of the user's
// that an agent dismissed is not taken for a merge to come.
func TestTheTurnAgreesWithTheGateOnTheTimeline(t *testing.T) {
	testenv.NeedsPorts(t)
	review := func(id int, login, state string) map[string]any {
		return map[string]any{"event": "reviewed", "id": id, "user": map[string]any{"login": login}, "state": state, "commit_id": "h1"}
	}
	for name, c := range map[string]struct {
		events []map[string]any
		gaveUp bool
		want   Mover
	}{
		"approved, then the base changed": {[]map[string]any{review(1, "rev[bot]", "approved"), {"event": "automatic_base_change_succeeded"}}, true, Stuck},
		"the user's request dismissed by the developer": {[]map[string]any{review(1, "usr", "dismissed"), review(2, "rev[bot]", "approved"),
			{"event": "review_dismissed", "actor": map[string]any{"login": "dev[bot]"}, "dismissed_review": map[string]any{"review_id": 1, "state": "changes_requested"}}}, false, Developer},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { json.NewEncoder(w).Encode(c.events) }))
		gh := github.New(&gate.GitHub{Base: srv.URL, HTTPClient: srv.Client(), Token: func(context.Context, string) (string, error) { return "t", nil }})
		tl, err := gh.Timeline(context.Background(), "o/r", 7)
		srv.Close()
		if err != nil {
			t.Fatal(err)
		}
		s := Snapshot{Pull: github.OpenPull{Number: 7, Head: "h1"}, CI: github.CIResult{State: github.CIPassed}, Talk: tl.Live(), ReviewerGaveUp: c.gaveUp}
		if got, why := Turn(state.Task{ReadyHeads: map[int]string{7: "h1"}}, s, "rev[bot]", "dev[bot]", "usr"); got != c.want {
			t.Errorf("%s: turn = %s (%s), want %s", name, got, why, c.want)
		}
	}
}
