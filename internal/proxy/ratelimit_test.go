package proxy

import (
	"bytes"
	"compress/gzip"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

// limitResponse is an answer of host as ModifyResponse sees it: the
// request's host is the target, with its port.
func limitResponse(host string, status int, header map[string]string, body string) *http.Response {
	req := &http.Request{URL: &url.URL{Scheme: "https", Host: host, Path: "/repos/o/r/git/blobs"}}
	req = req.WithContext(withRole(req.Context(), "dev"))
	resp := &http.Response{StatusCode: status, Header: http.Header{}, Request: req, Body: io.NopCloser(strings.NewReader(body))}
	for k, v := range header {
		resp.Header.Set(k, v)
	}
	return resp
}

func limitServer() (*Server, *bytes.Buffer, *time.Time) {
	var buf bytes.Buffer
	now := time.Unix(1796000000, 0)
	s := &Server{Logger: slog.New(slog.NewTextHandler(&buf, nil))}
	s.limits.now = func() time.Time { return now }
	return s, &buf, &now
}

const said = "rate limit is used up"

// A used-up rate limit is said once until it resets, with what the user
// needs to tell why the agents are slow.
func TestNoteRateLimit(t *testing.T) {
	s, buf, now := limitServer()
	used := map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Limit": "5000", "X-RateLimit-Resource": "core", "X-RateLimit-Reset": "1796000600"}
	for range 3 {
		s.noteRateLimit(limitResponse("api.github.com:443", http.StatusForbidden, used, ""))
	}
	if n := strings.Count(buf.String(), said); n != 1 {
		t.Fatalf("said %d times:\n%s", n, buf.String())
	}
	for _, want := range []string{"level=WARN", "role=dev", "host=api.github.com ", "resource=core", "limit=5000", "until="} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("no %q in %s", want, buf.String())
		}
	}
	// Once it has reset, a new refusal is a new limit used up.
	*now = now.Add(11 * time.Minute)
	s.noteRateLimit(limitResponse("api.github.com:443", http.StatusForbidden, used, ""))
	if n := strings.Count(buf.String(), said); n != 2 {
		t.Errorf("said %d times after the reset:\n%s", n, buf.String())
	}
}

// Without a reset, a used-up limit is still said, and once a minute at most.
func TestNoteRateLimitWithoutReset(t *testing.T) {
	s, buf, now := limitServer()
	used := map[string]string{"X-RateLimit-Remaining": "0"}
	s.noteRateLimit(limitResponse("api.github.com:443", http.StatusForbidden, used, ""))
	s.noteRateLimit(limitResponse("api.github.com:443", http.StatusForbidden, used, ""))
	*now = now.Add(2 * time.Minute)
	s.noteRateLimit(limitResponse("api.github.com:443", http.StatusForbidden, used, ""))
	if n := strings.Count(buf.String(), said); n != 2 {
		t.Errorf("said %d times:\n%s", n, buf.String())
	}
}

// A secondary limit is found by its Retry-After (seconds or a date), by a
// 429, or by its body alone; each time it comes back after it held, it is
// said again. The client still gets the whole body.
func TestNoteSecondaryRateLimit(t *testing.T) {
	s, buf, now := limitServer()
	after := map[string]string{"Retry-After": "60"}
	s.noteRateLimit(limitResponse("api.github.com:443", http.StatusForbidden, after, ""))
	s.noteRateLimit(limitResponse("api.github.com:443", http.StatusForbidden, after, ""))
	*now = now.Add(4 * time.Hour)
	s.noteRateLimit(limitResponse("api.github.com:443", http.StatusForbidden, after, ""))
	if n := strings.Count(buf.String(), "secondary "+said); n != 2 {
		t.Errorf("said %d times:\n%s", n, buf.String())
	}
	*now = now.Add(time.Hour)
	date := now.Add(5 * time.Minute).UTC().Format(http.TimeFormat)
	buf.Reset()
	s.noteRateLimit(limitResponse("api.github.com:443", http.StatusForbidden, map[string]string{"Retry-After": date}, ""))
	if want := now.Add(5 * time.Minute).Local().Format("2006-01-02 15:04:05"); !strings.Contains(buf.String(), want) {
		t.Errorf("no %q in %s", want, buf.String())
	}
	*now = now.Add(time.Hour)
	buf.Reset()
	body := `{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}`
	resp := limitResponse("api.github.com:443", http.StatusForbidden, map[string]string{"X-RateLimit-Remaining": "4200"}, body)
	s.noteRateLimit(resp)
	if !strings.Contains(buf.String(), "secondary "+said) {
		t.Errorf("not said for a body: %s", buf.String())
	}
	if got, _ := io.ReadAll(resp.Body); string(got) != body {
		t.Errorf("the client got %q", got)
	}
	*now = now.Add(time.Hour)
	buf.Reset()
	s.noteRateLimit(limitResponse("uploads.github.com:443", http.StatusTooManyRequests, nil, ""))
	if !strings.Contains(buf.String(), "secondary "+said) {
		t.Errorf("not said for a 429: %s", buf.String())
	}
}

// Other answers say nothing: a 403 with budget left, a 200 at zero, a 404,
// and any other host's limits.
func TestNoteRateLimitIgnores(t *testing.T) {
	s, buf, _ := limitServer()
	s.noteRateLimit(limitResponse("api.github.com:443", http.StatusForbidden, map[string]string{"X-RateLimit-Remaining": "12"}, `{"message":"Resource not accessible by integration"}`))
	s.noteRateLimit(limitResponse("api.github.com:443", http.StatusOK, map[string]string{"X-RateLimit-Remaining": "0"}, ""))
	s.noteRateLimit(limitResponse("api.github.com:443", http.StatusNotFound, nil, ""))
	s.noteRateLimit(limitResponse("api.anthropic.com:443", http.StatusTooManyRequests, map[string]string{"Retry-After": "30"}, "rate limit"))
	if buf.Len() != 0 {
		t.Errorf("said something: %s", buf.String())
	}
}

// gh and git ask for gzip, and the body goes through as GitHub sent it:
// a secondary rate limit that is said only there is read in a gzip body
// too, the client still gets the body byte for byte, and a body that only
// claims to be gzip says nothing.
func TestNoteSecondaryRateLimitInAGzipBody(t *testing.T) {
	text := `{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}`
	zip := func(s string) string {
		var b bytes.Buffer
		zw := gzip.NewWriter(&b)
		io.WriteString(zw, s)
		zw.Close()
		return b.String()
	}
	long := zip(text + strings.Repeat(" padding that does not compress well: "+text[20:60], 400))
	for name, c := range map[string]struct {
		body string
		said bool
	}{
		"a short body":               {zip(text), true},
		"a body longer than is read": {long, true},
		"another refusal":            {zip(`{"message":"Resource not accessible by integration"}`), false},
		"not gzip at all":            {text, false},
	} {
		s, buf, _ := limitServer()
		resp := limitResponse("api.github.com:443", http.StatusForbidden, map[string]string{"X-RateLimit-Remaining": "4200", "Content-Encoding": "gzip"}, c.body)
		s.noteRateLimit(resp)
		if got := strings.Contains(buf.String(), "secondary "+said); got != c.said {
			t.Errorf("%s: said = %v, want %v: %s", name, got, c.said, buf.String())
		}
		if got, _ := io.ReadAll(resp.Body); string(got) != c.body {
			t.Errorf("%s: the client got another body than GitHub sent", name)
		}
	}
}
