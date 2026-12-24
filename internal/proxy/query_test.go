package proxy

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/yagihash/cage/internal/testenv"
)

// The query goes upstream byte for byte: a ";" in a value, a "%" that
// escapes nothing and the order of the parameters are the client's, and a
// signature over the query (a presigned URL) holds only if they stay.
func TestTheQueryIsRelayedAsItCame(t *testing.T) {
	testenv.NeedsPorts(t)
	for _, q := range []string{
		"family=Roboto:wght@400;700&display=swap",
		"X-Amz-SignedHeaders=host;x-amz-date&X-Amz-Signature=abc",
		"z=1&a=2&pct=100%&m=3",
		"a=1&a=2&b=%2F%2f+x",
		"",
	} {
		for name, start := range map[string]func(http.Handler) *httptest.Server{"https": httptest.NewTLSServer, "http": httptest.NewServer} {
			got := make(chan string, 1)
			upstream := start(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { got <- r.URL.RawQuery }))
			f := startProxy(t, upstream)
			url := upstream.URL + "/x"
			if q != "" {
				url += "?" + q
			}
			resp, err := f.client().Get(url)
			if err != nil {
				t.Fatalf("%s %q: %v", name, q, err)
			}
			resp.Body.Close()
			if seen := <-got; seen != q {
				t.Errorf("%s: upstream got the query %q, want %q", name, seen, q)
			}
			upstream.Close()
		}
	}
}
