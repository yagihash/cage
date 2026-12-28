package gate

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

// GitHub refuses every token but "good". A request is sent again only with
// a token other than the refused one, and only once.
func TestARefusedTokenIsReplacedOnce(t *testing.T) {
	for _, tt := range []struct {
		name   string
		tokens []string // what Token gives, call by call; the last repeats
		hook   bool
		code   int // of the error; 0: none
		sent   []string
	}{
		{"a new token", []string{"old", "good"}, true, 0, []string{"old", "good"}},
		{"the same token", []string{"old"}, true, 401, []string{"old"}},
		{"a new token refused too", []string{"old", "older", "good"}, true, 401, []string{"old", "older"}},
		{"no hook", []string{"old", "good"}, false, 401, []string{"old"}},
	} {
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			t.Run(tt.name+" "+method, func(t *testing.T) {
				var sent, bodies, refused []string
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					b, _ := io.ReadAll(r.Body)
					tok := r.Header.Get("Authorization")[len("Bearer "):]
					sent, bodies = append(sent, tok), append(bodies, string(b))
					if tok != "good" {
						http.Error(w, "Bad credentials", http.StatusUnauthorized)
						return
					}
					w.Write([]byte(`{"n":1}`))
				}))
				defer srv.Close()
				calls := 0
				g := &GitHub{Base: srv.URL, HTTPClient: srv.Client(), Token: func(context.Context, string) (string, error) {
					calls++
					return tt.tokens[min(calls, len(tt.tokens))-1], nil
				}}
				if tt.hook {
					g.Refused = func(r, tok string) {
						if r != repo {
							t.Errorf("refused for %q", r)
						}
						refused = append(refused, tok)
					}
				}
				var body any
				want := ""
				if method == http.MethodPost {
					body, want = map[string]int{"a": 1}, `{"a":1}`
				}
				var out struct{ N int }
				err := g.Do(context.Background(), repo, method, "/x", body, &out)
				var s *StatusError
				switch {
				case tt.code == 0 && (err != nil || out.N != 1):
					t.Errorf("err = %v, out = %+v", err, out)
				case tt.code != 0 && (!errors.As(err, &s) || s.Code != tt.code):
					t.Errorf("err = %v, want %d", err, tt.code)
				}
				if !slices.Equal(sent, tt.sent) {
					t.Errorf("sent with %q, want %q", sent, tt.sent)
				}
				for _, b := range bodies {
					if b != want {
						t.Errorf("sent the body %q, want %q", b, want)
					}
				}
				if tt.hook && !slices.Equal(refused, []string{"old"}) || !tt.hook && calls != 1 {
					t.Errorf("refused %q, %d calls of Token", refused, calls)
				}
			})
		}
	}
}
