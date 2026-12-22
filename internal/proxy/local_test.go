package proxy

import (
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// recordingTransport stands for upstream: it records where requests went
// and fails them, as a name that resolves nowhere does.
type recordingTransport struct {
	mu    sync.Mutex
	hosts []string
}

func (r *recordingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.hosts = append(r.hosts, req.URL.Host)
	return nil, errors.New("no such host")
}

func (r *recordingTransport) relayed() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string{}, r.hosts...)
}

// cage answers http://cage.invalid/ itself on the listener of a role that
// has an answer, read only; on every other listener the host is relayed as
// any other is, and the answer is never reached.
func TestLocalHostIsAnsweredForItsRoleOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "logs", "access.jsonl")
	var mu sync.Mutex
	var seen []*http.Request
	answer := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r)
		mu.Unlock()
		io.WriteString(w, "task "+r.URL.Path)
	})
	up := &recordingTransport{}
	f := startProxySetUp(t, nil, Config{
		Log:   &LogConfig{Path: path},
		Roles: map[string]RoleConfig{"plan": {}, "dev": {}, "review": {}},
	}, func(s *Server) {
		s.Transport = up
		s.Local = map[string]http.Handler{"plan": answer}
	})

	req, _ := http.NewRequest(http.MethodGet, "http://cage.invalid/tasks/00001-a-b?json=1", nil)
	req.Header.Set("Authorization", "Bearer from-the-sandbox")
	resp, err := f.as(t, "plan").client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(b) != "task /tasks/00001-a-b" {
		t.Errorf("plan: %d %q", resp.StatusCode, b)
	}
	mu.Lock()
	if len(seen) != 1 || seen[0].Header.Get("Authorization") != "" || seen[0].URL.RawQuery != "json=1" {
		t.Errorf("the answer got %d requests, headers %v", len(seen), seen[0].Header)
	}
	mu.Unlock()

	// Nothing is written there: other methods are refused before the answer.
	for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		req, _ := http.NewRequest(m, "http://cage.invalid/tasks", strings.NewReader("x"))
		resp, err := f.as(t, "plan").client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusMethodNotAllowed {
			t.Errorf("%s: %d", m, resp.StatusCode)
		}
	}

	// Other roles, and the listener without one, are relayed as before.
	for _, g := range []*fixture{f.as(t, "dev"), f.as(t, "review"), f} {
		resp, err := g.client().Get("http://cage.invalid/tasks/00001-a-b")
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadGateway {
			t.Errorf("%s: %d, want the relay's failure", g.proxyURL, resp.StatusCode)
		}
	}
	mu.Lock()
	if len(seen) != 1 {
		t.Errorf("the answer got %d requests from other listeners", len(seen)-1)
	}
	mu.Unlock()
	if got := up.relayed(); len(got) != 3 || got[0] != "cage.invalid:80" {
		t.Errorf("relayed %v, want cage.invalid:80 three times", got)
	}

	// The planner's answers are in the access log, as relayed requests are.
	es := readEntries(t, path, 7)
	var ok, refused int
	for _, e := range es {
		if e.Role == "plan" && e.Host == "cage.invalid:80" {
			switch e.Outcome {
			case OutcomeOK:
				ok++
				if e.Status != http.StatusOK || e.RespBytes != int64(len("task /tasks/00001-a-b")) || e.Path != "/tasks/00001-a-b" {
					t.Errorf("entry = %+v", e)
				}
			case OutcomeRefused:
				refused++
			}
		}
	}
	if ok != 1 || refused != 3 {
		t.Errorf("logged %d answered and %d refused: %+v", ok, refused, es)
	}
}

// Over CONNECT, cage.invalid is a tunnel as any other: the answer is plain
// http only.
func TestLocalHostIsNotAnsweredInATunnel(t *testing.T) {
	called := false
	f := startProxySetUp(t, nil, Config{Roles: map[string]RoleConfig{"plan": {}}}, func(s *Server) {
		s.Transport = &recordingTransport{}
		s.Local = map[string]http.Handler{"plan": http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true })}
	})
	resp, err := f.as(t, "plan").client().Get("https://cage.invalid/tasks")
	if err == nil {
		resp.Body.Close()
	}
	if called {
		t.Error("answered in a tunnel")
	}
}

// roles.<role>.tasks is made absolute as the other paths are.
func TestRoleTasksInTheConfig(t *testing.T) {
	c, err := LoadConfig(writeConfig(t, "ca_dir: ca\nroles:\n  plan: {listen: 127.0.0.1:18083, tasks: agent-planner.yaml}\n  dev: {listen: 127.0.0.1:18081}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if p := c.Roles["plan"].Tasks; !filepath.IsAbs(p) || filepath.Base(p) != "agent-planner.yaml" {
		t.Errorf("tasks = %q", p)
	}
	if p := c.Roles["dev"].Tasks; p != "" {
		t.Errorf("dev tasks = %q", p)
	}
}
