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

// ClosePull closes, then comments; with no comment it only closes.
func TestClosePull(t *testing.T) {
	testenv.NeedsPorts(t)
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		json.NewDecoder(r.Body).Decode(&body)
		got = append(got, r.Method+" "+r.URL.Path+" "+body["body"]+body["state"])
		w.Write([]byte("{}"))
	}))
	defer srv.Close()
	g := ciGitHub(t, srv)
	ctx := context.Background()
	if err := g.ClosePull(ctx, repo, 9, "cancelled"); err != nil {
		t.Fatal(err)
	}
	if err := g.ClosePull(ctx, repo, 10, ""); err != nil {
		t.Fatal(err)
	}
	want := []string{"PATCH /repos/o/r/pulls/9 closed", "POST /repos/o/r/issues/9/comments cancelled", "PATCH /repos/o/r/pulls/10 closed"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("requests = %q", got)
	}
}
