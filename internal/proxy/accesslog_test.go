package proxy

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var testToken = "ghs_" + strings.Repeat("A1b2", 9)

// startLoggedProxy runs a proxy that allows upstream and logs to a file, and returns the log path.
func startLoggedProxy(t *testing.T, upstream *httptest.Server, maxBody int) (*fixture, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "logs", "access.jsonl")
	f := startProxyWith(t, upstream, Config{
		AllowInternal: []string{upstream.Listener.Addr().String()},
		Log:           &LogConfig{Path: path, Bodies: BodiesAll, MaxBodyBytes: &maxBody},
	})
	return f, path
}

// readEntries waits until the log has n entries and returns them.
func readEntries(t *testing.T, path string, n int) []Entry {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		b, _ := os.ReadFile(path)
		var entries []Entry
		sc := bufio.NewScanner(bytes.NewReader(b))
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		for sc.Scan() {
			var e Entry
			if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
				t.Fatalf("a log line is not JSON: %v\n%s", err, sc.Text())
			}
			entries = append(entries, e)
		}
		if len(entries) >= n {
			return entries
		}
		if time.Now().After(deadline) {
			t.Fatalf("the log has %d entries, want %d:\n%s", len(entries), n, b)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestAccessLogRecordsAndRedacts(t *testing.T) {
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Set-Cookie", "session=s3cr3t-session-value")
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":"%s","name":"ok"}`, testToken)
	}))
	defer upstream.Close()
	f, path := startLoggedProxy(t, upstream, 1024)

	req, _ := http.NewRequest(http.MethodPost, upstream.URL+"/repos/o/r/pulls?per_page=5&access_token=plain-query-secret", strings.NewReader(`{"title":"héllo","auth":"`+testToken+`"}`))
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set("X-Request-Note", "keep me")
	resp, err := f.client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()

	e := readEntries(t, path, 1)[0]
	raw, _ := os.ReadFile(path)
	for _, leaked := range []string{testToken, "s3cr3t-session-value", "plain-query-secret"} {
		if strings.Contains(string(raw), leaked) {
			t.Errorf("the log leaks %q", leaked)
		}
	}
	if e.Kind != "request" || e.Outcome != OutcomeOK || e.Status != http.StatusCreated || e.Method != http.MethodPost || e.Path != "/repos/o/r/pulls" {
		t.Errorf("unexpected entry: %+v", e)
	}
	if e.Tunnel == "" || e.ID == "" || e.Scheme != "https" || e.Host != upstream.Listener.Addr().String() {
		t.Errorf("unexpected identity: %+v", e)
	}
	if !strings.Contains(e.Query, "per_page=5") || !strings.Contains(e.Query, "access_token=[REDACTED]") {
		t.Errorf("query = %q", e.Query)
	}
	if got := e.Request.Headers["Authorization"]; len(got) != 1 || got[0] != "Bearer [REDACTED]" {
		t.Errorf("Authorization = %v", got)
	}
	if got := e.Request.Headers["X-Request-Note"]; len(got) != 1 || got[0] != "keep me" {
		t.Errorf("X-Request-Note = %v", got)
	}
	if want := `{"title":"héllo","auth":"[REDACTED]"}`; e.Request.Body != want {
		t.Errorf("request body = %q, want %q", e.Request.Body, want)
	}
	if want := `{"token":"[REDACTED]","name":"ok"}`; e.Response.Body != want {
		t.Errorf("response body = %q, want %q", e.Response.Body, want)
	}
	fi, err := os.Stat(path)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("log file mode = %v, %v; want 0600", fi.Mode().Perm(), err)
	}
}

func TestAccessLogTruncatesBodies(t *testing.T) {
	body := strings.Repeat("あ", 10) // 30 bytes of UTF-8
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, body) }))
	defer upstream.Close()
	f, path := startLoggedProxy(t, upstream, 10)
	resp, err := f.client().Get(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(got) != body {
		t.Fatalf("the client got %q: logging changed the response", got)
	}
	m := readEntries(t, path, 1)[0].Response
	// 10 bytes cut the fourth character; the partial one is dropped so the body stays text.
	if m.Body != "あああ" || m.BodyBytes != 30 || !m.BodyTruncated || m.BodyEncoding != "" {
		t.Errorf("response = %+v", m)
	}
}

func TestAccessLogWithoutBodies(t *testing.T) {
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "secret-ish body") }))
	defer upstream.Close()
	f, path := startLoggedProxy(t, upstream, 0)
	resp, err := f.client().Get(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	m := readEntries(t, path, 1)[0].Response
	if m.Body != "" || m.BodyBytes != int64(len("secret-ish body")) {
		t.Errorf("response = %+v", m)
	}
}

func TestAccessLogKeepsNoBodiesByDefault(t *testing.T) {
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		fmt.Fprint(w, "response body")
	}))
	defer upstream.Close()
	path := filepath.Join(t.TempDir(), "access.jsonl")
	f := startProxyWith(t, upstream, Config{
		AllowInternal: []string{upstream.Listener.Addr().String()},
		Log:           &LogConfig{Path: path}, // no bodies setting
	})
	resp, err := f.client().Post(upstream.URL, "text/plain", strings.NewReader("request body"))
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	e := readEntries(t, path, 1)[0]
	if e.Request.Body != "" || e.Response.Body != "" {
		t.Errorf("bodies were logged by default: %+v %+v", e.Request, e.Response)
	}
	if e.Request.BodyBytes != int64(len("request body")) || e.Response.BodyBytes != int64(len("response body")) {
		t.Errorf("body sizes = %d, %d", e.Request.BodyBytes, e.Response.BodyBytes)
	}
}

func TestAccessLogDecodesGzipAndKeepsBinaryAsBase64(t *testing.T) {
	binary := []byte{0xff, 0xfe, 0x00, 0x01}
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/bin" {
			w.Write(binary)
			return
		}
		w.Header().Set("Content-Encoding", "gzip")
		zw := gzip.NewWriter(w)
		fmt.Fprint(zw, `{"compressed":true}`)
		zw.Close()
	}))
	defer upstream.Close()
	f, path := startLoggedProxy(t, upstream, 1024)
	c := f.client()
	c.Transport.(*http.Transport).DisableCompression = true // the client asks for nothing; upstream compresses anyway
	for _, p := range []string{"/gz", "/bin"} {
		resp, err := c.Get(upstream.URL + p)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
	entries := readEntries(t, path, 2)
	byPath := map[string]*Message{}
	for _, e := range entries {
		byPath[e.Path] = e.Response
	}
	if m := byPath["/gz"]; m.Body != `{"compressed":true}` || m.ContentEncoding != "gzip" {
		t.Errorf("gzip response = %+v", m)
	}
	if m := byPath["/bin"]; m.BodyEncoding != "base64" || m.Body != base64.StdEncoding.EncodeToString(binary) {
		t.Errorf("binary response = %+v", m)
	}
}

func TestAccessLogRecordsRefusals(t *testing.T) {
	upstream := httptest.NewTLSServer(http.NotFoundHandler())
	defer upstream.Close()
	path := filepath.Join(t.TempDir(), "access.jsonl")
	f := startProxyWith(t, upstream, Config{Log: &LogConfig{Path: path}}) // upstream is loopback and not allowed

	resp, err := f.client().Get(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	c := f.connect(t, "example.com:22")
	fmt.Fprint(c, "SSH-2.0-OpenSSH_9.9\r\n")

	entries := readEntries(t, path, 2)
	var sawInternal, sawTunnel bool
	for _, e := range entries {
		switch {
		case e.Kind == "request" && e.Outcome == OutcomeRefused && strings.Contains(e.Reason, "internal address"):
			sawInternal = true
		case e.Kind == "tunnel" && e.Outcome == OutcomeRefused && e.Host == "example.com:22":
			sawTunnel = true
		}
	}
	if !sawInternal || !sawTunnel {
		t.Errorf("refusals not logged (internal=%v tunnel=%v): %+v", sawInternal, sawTunnel, entries)
	}
}

func TestAccessLogDoesNotHoldStreamsBack(t *testing.T) {
	release := make(chan struct{})
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		fmt.Fprint(w, "first\n")
		w.(http.Flusher).Flush()
		<-release
		fmt.Fprint(w, "second\n")
	}))
	defer upstream.Close()
	f, path := startLoggedProxy(t, upstream, 1024)
	resp, err := f.client().Get(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	r := bufio.NewReader(resp.Body)
	line := make(chan string, 1)
	go func() { l, _ := r.ReadString('\n'); line <- l }()
	select {
	case got := <-line:
		if got != "first\n" {
			t.Errorf("first line = %q", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the access log holds the stream back")
	}
	close(release)
	io.Copy(io.Discard, r)
	if m := readEntries(t, path, 1)[0].Response; m.Body != "first\nsecond\n" {
		t.Errorf("logged stream = %q", m.Body)
	}
}

func TestOpenAccessLogRefusesUnsafePlaces(t *testing.T) {
	dir := t.TempDir()

	readable := filepath.Join(dir, "readable.jsonl")
	if err := os.WriteFile(readable, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenAccessLog(readable, 0); err == nil || !strings.Contains(err.Error(), "accessible only by its owner") {
		t.Errorf("readable file: err = %v", err)
	}

	link := filepath.Join(dir, "link.jsonl")
	if err := os.Symlink(filepath.Join(dir, "elsewhere"), link); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenAccessLog(link, 0); err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Errorf("symlink: err = %v", err)
	}

	shared := filepath.Join(dir, "shared")
	if err := os.Mkdir(shared, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(shared, 0o777); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenAccessLog(filepath.Join(shared, "access.jsonl"), 0); err == nil || !strings.Contains(err.Error(), "must not be able to write") {
		t.Errorf("world-writable directory: err = %v", err)
	}

	// A directory others can only read is fine: the file itself is 0600.
	l, err := OpenAccessLog(filepath.Join(dir, "ok.jsonl"), 0)
	if err != nil {
		t.Fatalf("a 0600 file in a readable directory was refused: %v", err)
	}
	l.Close()
}
