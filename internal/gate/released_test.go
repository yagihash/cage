package gate

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

// Of the pull requests that were open at an earlier round and are not now,
// the release that merged is told of, and only that. One that could not be
// read or told of, or is open after all, is kept for the next round.
func TestTheReleaseThatMergedIsTold(t *testing.T) {
	pull := func(state string, merged bool, ref, from string) map[string]any {
		return map[string]any{"state": state, "merged": merged, "title": "Release for v1.2.3", "head": map[string]any{"ref": ref, "repo": map[string]any{"full_name": from}}}
	}
	pulls := map[string]any{
		"1": pull("closed", true, "tagpr-from-v1.2.2", repo),
		"2": pull("closed", false, "tagpr-from-v1.2.1", repo),
		"3": pull("closed", true, "cage/00001-able-otter", repo),
		"4": pull("closed", true, "tagpr-from-v1.2.2", "mallory/fork"),
		"5": pull("open", false, "tagpr-from-v1.2.3", repo),
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		if q.URL.Path == "/repos/"+repo+"/pulls" {
			w.Write([]byte("[]"))
			return
		}
		p, ok := pulls[strings.TrimPrefix(q.URL.Path, "/repos/"+repo+"/pulls/")]
		if !ok {
			http.Error(w, "{}", http.StatusBadGateway)
			return
		}
		json.NewEncoder(w).Encode(p)
	}))
	defer srv.Close()
	g := &GitHub{Base: srv.URL, Token: func(context.Context, string) (string, error) { return "t", nil }, HTTPClient: srv.Client()}
	rec := &fakeRecords{open: []int{1, 2, 3, 4, 5, 6}}
	var told []Merged
	var fail error
	r := &Runner{Gate: newGate(t, project), GitHub: g, Repositories: []string{repo}, Log: discard(), Records: rec,
		Released: func(_ context.Context, _ string, m Merged) error {
			told = append(told, m)
			return fail
		}}
	if err := r.Round(context.Background()); err == nil || !strings.Contains(err.Error(), "#6") {
		t.Errorf("a pull request that cannot be read: %v", err)
	}
	if want := (Merged{Number: 1, Title: "Release for v1.2.3", Release: true}); len(told) != 1 || told[0] != want {
		t.Errorf("told %+v", told)
	}
	if !slices.Equal(rec.forgot, []int{5, 6}) {
		t.Errorf("kept %v, want 5 and 6", rec.forgot)
	}
	fail = errors.New("disk full")
	rec.open = []int{1}
	if err := r.Round(context.Background()); err == nil || !slices.Equal(rec.forgot, []int{1}) {
		t.Errorf("a notice not written: %v, kept %v", err, rec.forgot)
	}
	// An event's round leaves it to the interval's.
	told, fail = nil, nil
	if err := r.round(context.Background(), false); err != nil || len(told) != 0 {
		t.Errorf("an event's round: %v, told %v", err, told)
	}
}
