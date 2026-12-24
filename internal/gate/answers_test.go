package gate

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/yagihash/cage/internal/testenv"
)

// An answer larger than the gate reads is an error, and is not kept for a
// conditional request: a kept part would be all that the next reads get,
// for as long as GitHub answers 304.
func TestAnAnswerThatIsTooLargeIsNotKept(t *testing.T) {
	testenv.NeedsPorts(t)
	large := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-None-Match") != "" {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"v1"`)
		if large {
			fmt.Fprintf(w, `[{"body":"%s"}]`, strings.Repeat("a", maxAnswer))
			return
		}
		w.Write([]byte(`[{"body":"small"}]`))
	}))
	defer srv.Close()
	g := &GitHub{Base: srv.URL, Token: func(context.Context, string) (string, error) { return "t", nil }, HTTPClient: srv.Client()}
	var out []struct{ Body string }
	err := g.Do(context.Background(), repo, http.MethodGet, "/repos/o/r/issues/7/comments", nil, &out)
	if err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Fatalf("a large answer: %v", err)
	}
	large = false
	if err := g.Do(context.Background(), repo, http.MethodGet, "/repos/o/r/issues/7/comments", nil, &out); err != nil || len(out) != 1 || out[0].Body != "small" {
		t.Errorf("the next read: %v, %+v", err, out)
	}
}

// The answers kept for conditional requests are bounded: their URLs name
// pull requests and commits, which come and go for as long as cage runs.
func TestTheKeptAnswersAreBounded(t *testing.T) {
	testenv.NeedsPorts(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"`+r.URL.Path+`"`)
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	g := &GitHub{Base: srv.URL, Token: func(context.Context, string) (string, error) { return "t", nil }, HTTPClient: srv.Client()}
	for i := 0; i < maxCached+50; i++ {
		if err := g.Do(context.Background(), repo, http.MethodGet, fmt.Sprintf("/repos/o/r/commits/%d", i), nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	if len(g.etags) != maxCached {
		t.Errorf("%d answers are kept, want %d", len(g.etags), maxCached)
	}
}
