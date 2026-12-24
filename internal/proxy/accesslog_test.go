package proxy

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/yagihash/cage/internal/testenv"
)

var testToken = "ghs_" + strings.Repeat("A1b2", 9)

// startLoggedProxy runs a proxy that allows upstream and logs to a file, and returns the log path.
func startLoggedProxy(t *testing.T, upstream *httptest.Server) (*fixture, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "logs", "access.jsonl")
	f := startProxyWith(t, upstream, Config{
		AllowInternal: []string{upstream.Listener.Addr().String()},
		Log:           &LogConfig{Path: path},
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

func TestAccessLogKeepsOnlyMetadata(t *testing.T) {
	testenv.NeedsPorts(t)
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Set-Cookie", "session=response-cookie-value")
		w.WriteHeader(http.StatusCreated)
		fmt.Fprint(w, `{"answer":"response-body-value"}`)
	}))
	defer upstream.Close()
	f, path := startLoggedProxy(t, upstream)

	reqBody := `{"title":"request-body-value"}`
	req, _ := http.NewRequest(http.MethodPost, upstream.URL+"/repos/o/r/pulls?access_token=query-value", strings.NewReader(reqBody))
	req.Header.Set("Authorization", "Bearer header-value")
	resp, err := f.client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()

	e := readEntries(t, path, 1)[0]
	if e.Kind != "request" || e.Outcome != OutcomeOK || e.Status != http.StatusCreated || e.Method != http.MethodPost || e.Path != "/repos/o/r/pulls" {
		t.Errorf("unexpected entry: %+v", e)
	}
	if e.Tunnel == "" || e.ID == "" || e.Scheme != "https" || e.Host != upstream.Listener.Addr().String() {
		t.Errorf("unexpected identity: %+v", e)
	}
	if e.ReqBytes != int64(len(reqBody)) || e.RespBytes != int64(len(`{"answer":"response-body-value"}`)) || e.Incomplete {
		t.Errorf("sizes = %d, %d (incomplete %v)", e.ReqBytes, e.RespBytes, e.Incomplete)
	}
	raw, _ := os.ReadFile(path)
	for _, leaked := range []string{"query-value", "header-value", "request-body-value", "response-body-value", "response-cookie-value", "access_token"} {
		if strings.Contains(string(raw), leaked) {
			t.Errorf("the log holds %q: it must keep no query, header or body", leaked)
		}
	}
	fi, err := os.Stat(path)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("log file mode = %v, %v; want 0600", fi.Mode().Perm(), err)
	}
}

func TestAccessLogRedactsPath(t *testing.T) {
	testenv.NeedsPorts(t)
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer upstream.Close()
	f, path := startLoggedProxy(t, upstream)
	resp, err := f.client().Get(upstream.URL + "/bot/" + testToken + "/sendMessage")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if e := readEntries(t, path, 1)[0]; e.Path != "/bot/[REDACTED]/sendMessage" {
		t.Errorf("path = %q", e.Path)
	}
}

func TestAccessLogRecordsRefusals(t *testing.T) {
	testenv.NeedsPorts(t)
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

	var sawInternal, sawTunnel bool
	for _, e := range readEntries(t, path, 2) {
		switch {
		case e.Kind == "request" && e.Outcome == OutcomeRefused && strings.Contains(e.Reason, "internal address"):
			sawInternal = true
			if e.Status != http.StatusForbidden || e.Status != resp.StatusCode {
				t.Errorf("logged status %d, client got %d", e.Status, resp.StatusCode)
			}
		case e.Kind == "tunnel" && e.Outcome == OutcomeRefused && e.Host == "example.com:22":
			sawTunnel = true
		}
	}
	if !sawInternal || !sawTunnel {
		t.Errorf("refusals not logged (internal=%v tunnel=%v)", sawInternal, sawTunnel)
	}
}

func TestAccessLogDoesNotHoldStreamsBack(t *testing.T) {
	testenv.NeedsPorts(t)
	release := make(chan struct{})
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		fmt.Fprint(w, "first\n")
		w.(http.Flusher).Flush()
		<-release
		fmt.Fprint(w, "second\n")
	}))
	defer upstream.Close()
	f, path := startLoggedProxy(t, upstream)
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
	if e := readEntries(t, path, 1)[0]; e.RespBytes != int64(len("first\nsecond\n")) || e.Outcome != OutcomeOK {
		t.Errorf("stream entry = %+v", e)
	}
}

func TestAccessLogMarksTransfersClosedEarly(t *testing.T) {
	testenv.NeedsPorts(t)
	release := make(chan struct{})
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		fmt.Fprint(w, "partial\n")
		w.(http.Flusher).Flush()
		<-release
	}))
	defer upstream.Close()
	defer close(release)
	f, path := startLoggedProxy(t, upstream)
	resp, err := f.client().Get(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	io.ReadFull(resp.Body, make([]byte, 3))
	resp.Body.Close() // the client hangs up in the middle
	// The reason depends on how the abort reaches the proxy (a canceled read, or a close before the end).
	if e := readEntries(t, path, 1)[0]; e.Outcome != OutcomeError || e.Reason == "" || !e.Incomplete {
		t.Errorf("an aborted transfer was logged as %+v", e)
	}
}

func TestAccessLogBodilessResponsesAreOK(t *testing.T) {
	testenv.NeedsPorts(t)
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/none" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		fmt.Fprint(w, "body")
	}))
	defer upstream.Close()
	f, path := startLoggedProxy(t, upstream)
	c := f.client()
	for _, req := range []*http.Request{
		mustRequest(t, http.MethodHead, upstream.URL+"/head"),
		mustRequest(t, http.MethodGet, upstream.URL+"/none"),
	} {
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
	for _, e := range readEntries(t, path, 2) {
		if e.Outcome != OutcomeOK || e.Incomplete {
			t.Errorf("%s %s: %+v", e.Method, e.Path, e)
		}
	}
}

func TestOpenAccessLogRefusesUnsafePlaces(t *testing.T) {
	dir := t.TempDir()

	readable := filepath.Join(dir, "readable.jsonl")
	if err := os.WriteFile(readable, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenAccessLog(readable); err == nil || !strings.Contains(err.Error(), "accessible only by its owner") {
		t.Errorf("readable file: err = %v", err)
	}

	link := filepath.Join(dir, "link.jsonl")
	if err := os.Symlink(filepath.Join(dir, "elsewhere"), link); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenAccessLog(link); err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Errorf("symlink: err = %v", err)
	}

	shared := filepath.Join(dir, "shared")
	if err := os.Mkdir(shared, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(shared, 0o777); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenAccessLog(filepath.Join(shared, "access.jsonl")); err == nil || !strings.Contains(err.Error(), "must not be able to write") {
		t.Errorf("world-writable directory: err = %v", err)
	}
	// Under it, the log's own directory can be swapped by others.
	if _, err := OpenAccessLog(filepath.Join(shared, "logs", "access.jsonl")); err == nil || !strings.Contains(err.Error(), "could replace the access log's directory") {
		t.Errorf("swappable ancestor: err = %v", err)
	}
	// With the sticky bit, others cannot rename what they do not own.
	if err := os.Chmod(shared, 0o777|os.ModeSticky); err != nil {
		t.Fatal(err)
	}
	if l, err := OpenAccessLog(filepath.Join(shared, "logs2", "access.jsonl")); err != nil {
		t.Errorf("a sticky ancestor was refused: %v", err)
	} else {
		l.Close()
	}

	// A directory others can only read is fine: the file itself is 0600.
	l, err := OpenAccessLog(filepath.Join(dir, "ok.jsonl"))
	if err != nil {
		t.Fatalf("a 0600 file in a readable directory was refused: %v", err)
	}
	l.Close()
}

func TestOwnedByMe(t *testing.T) {
	mine, err := os.Stat(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := ownedByMe(mine); err != nil {
		t.Errorf("own directory refused: %v", err)
	}
	if os.Getuid() == 0 {
		t.Skip("running as root: everything is owned by this user")
	}
	root, err := os.Stat("/")
	if err != nil {
		t.Fatal(err)
	}
	if err := ownedByMe(root); err == nil {
		t.Error("a directory owned by root was accepted")
	}
}

func TestAccessLogReportsWriteFailuresOnce(t *testing.T) {
	l, err := OpenAccessLog(filepath.Join(t.TempDir(), "access.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var errs int
	l.OnError = func(error) { errs++ }
	l.f.Close() // every write fails from now on, without Close marking the log closed
	for range 3 {
		_ = l.write(&Entry{ID: "x"})
	}
	if errs != 1 {
		t.Errorf("OnError called %d times for three failed writes, want once", errs)
	}
}

// Past its size the log moves to .1, only so many old ones are kept, and no
// entry is split or lost between two files.
func TestAccessLogRotates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "access.jsonl")
	l, err := OpenAccessLog(path)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	l.max = 1 // every entry goes past it: one a file
	l.OnRotateError = func(err error) { t.Error(err) }
	for i := range accessLogKeep + 3 {
		if err := l.write(&Entry{ID: strconv.Itoa(i)}); err != nil {
			t.Fatal(err)
		}
	}
	for i := range accessLogKeep + 1 {
		p := path
		if i > 0 {
			p += "." + strconv.Itoa(i)
		}
		want := strconv.Itoa(accessLogKeep + 2 - i)
		if es := readEntries(t, p, 1); len(es) != 1 || es[0].ID != want {
			t.Errorf("%s holds %+v, want entry %s alone", filepath.Base(p), es, want)
		}
		if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != 0o600 {
			t.Errorf("%s: mode %v, %v", p, fi.Mode(), err)
		}
	}
	if _, err := os.Stat(path + "." + strconv.Itoa(accessLogKeep+1)); !os.IsNotExist(err) {
		t.Errorf("more than %d old logs are kept: %v", accessLogKeep, err)
	}
}

// A log that cannot be rotated keeps its entries, and is not tried on each.
func TestAccessLogKeepsWritingWhenItCannotRotate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "access.jsonl")
	l, err := OpenAccessLog(path)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	// A directory in the way of the oldest rename.
	last := path + "." + strconv.Itoa(accessLogKeep)
	if err := os.MkdirAll(filepath.Join(last, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+"."+strconv.Itoa(accessLogKeep-1), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	l.max = 300 // two or so entries
	failed := 0
	l.OnRotateError = func(error) { failed++ }
	for range 4 {
		if err := l.write(&Entry{ID: "x"}); err != nil {
			t.Fatal(err)
		}
	}
	if es := readEntries(t, path, 4); len(es) != 4 || failed != 1 {
		t.Errorf("%d entries and %d reports, want 4 and 1", len(es), failed)
	}
}

func TestAccessLogDropsEntriesAfterClose(t *testing.T) {
	l, err := OpenAccessLog(filepath.Join(t.TempDir(), "access.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var errs int
	l.OnError = func(error) { errs++ }
	l.Close()
	if err := l.write(&Entry{ID: "late"}); err != nil || errs != 0 {
		t.Errorf("a write after Close returned %v and reported %d errors; it should be dropped quietly", err, errs)
	}
}

func mustRequest(t *testing.T, method, url string) *http.Request {
	t.Helper()
	req, err := http.NewRequest(method, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	return req
}
