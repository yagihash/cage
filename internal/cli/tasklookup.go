package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/yagihash/cage/internal/agent"
	"github.com/yagihash/cage/internal/proxy"
	"github.com/yagihash/cage/internal/state"
)

// The planner reads the tasks it is not given whole (their bodies, and the
// ones that ended long ago) with cage task show and cage task list in its
// sandbox. The sandbox cannot open the state store: SQLite in WAL mode
// writes its -shm file even to read, which would be a way to write the
// store. So the commands ask the planner's proxy, at proxy.LocalHost, and
// cage answers there with what the same commands say outside: read only,
// and only on the listener of a role that has tasks in proxy.yaml.
//
//	GET /tasks/NAME[?json=1]                          cage task show NAME
//	GET /tasks[?ended=1][&since=RFC3339][&grep=TEXT][&json=1]   cage task list

// maxTaskAnswer bounds what cage task show and list read from the proxy.
const maxTaskAnswer = 32 << 20

// taskAnswers answers the requests to proxy.LocalHost from the tasks of the
// state store in stateDir. The store is opened for each request, read only
// and under its current name, as other readers beside cage up do
// (state.OpenCurrentReadOnly).
func taskAnswers(stateDir string, logger *slog.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name, list, q, err := taskRequest(r.URL)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		asJSON := q.Get("json") == "1"
		var f taskFilter
		if list {
			f.Ended = q.Get("ended") == "1"
			f.Grep = q.Get("grep")
			if v := q.Get("since"); v != "" {
				// The command sends a time; a date or a duration is
				// read where the clock is the planner's.
				if f.Since, err = time.Parse(time.RFC3339, v); err != nil {
					http.Error(w, "since must be an RFC 3339 time", http.StatusBadRequest)
					return
				}
			}
		}
		s, err := state.OpenCurrentReadOnly(stateDir)
		if err != nil {
			logger.Error("cannot open the state store to answer the planner", "error", err)
			http.Error(w, "cage cannot read the tasks now", http.StatusServiceUnavailable)
			return
		}
		defer s.Close()
		if !list {
			// A name that is no task is the planner's mistake, not cage's.
			if _, err := s.Get(r.Context(), name); errors.Is(err, state.ErrNotFound) {
				http.Error(w, "no task "+name, http.StatusNotFound)
				return
			}
		}
		var out bytes.Buffer
		if list {
			err = listTasks(r.Context(), &out, io.Discard, s, asJSON, f, false)
		} else {
			err = showTask(r.Context(), &out, io.Discard, s, name, asJSON, "")
		}
		if err != nil {
			logger.Error("cannot read the tasks to answer the planner", "error", err)
			http.Error(w, "cage cannot read the tasks now", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		_, _ = w.Write(out.Bytes())
	})
}

// taskRequest checks a request's URL, which comes from the sandbox: a path
// that is /tasks or /tasks/ and a task's name, and only the queries that
// path takes, each once.
func taskRequest(u *url.URL) (name string, list bool, q url.Values, err error) {
	q, err = url.ParseQuery(u.RawQuery)
	if err != nil {
		return "", false, nil, errors.New("bad query")
	}
	allowed := map[string]bool{"json": true}
	switch {
	case u.Path == "/tasks":
		list = true
		for _, k := range []string{"ended", "since", "grep"} {
			allowed[k] = true
		}
	case strings.HasPrefix(u.Path, "/tasks/"):
		name = strings.TrimPrefix(u.Path, "/tasks/")
		if !agent.ValidTaskName(name) {
			return "", false, nil, errors.New("not a task's name")
		}
	default:
		return "", false, nil, errors.New("cage answers /tasks and /tasks/NAME only")
	}
	for k, vs := range q {
		if !allowed[k] || len(vs) != 1 {
			return "", false, nil, fmt.Errorf("bad query %q", printable(k))
		}
	}
	for _, k := range []string{"json", "ended"} {
		if v, ok := q[k]; ok && v[0] != "1" {
			return "", false, nil, fmt.Errorf("%s takes 1", k)
		}
	}
	if len(q.Get("grep")) > maxGrep {
		return "", false, nil, fmt.Errorf("grep is longer than %d bytes", maxGrep)
	}
	return name, list, q, nil
}

// remoteTasks is cage task show (name) or cage task list (no name) in the
// planner's sandbox: it asks the proxy at proxyURL, and writes the answer
// to w as the command writes it outside.
func remoteTasks(ctx context.Context, w io.Writer, proxyURL, name string, asJSON bool, f taskFilter) error {
	pu, err := url.Parse(proxyURL)
	if err != nil || pu.Scheme != "http" || pu.Host == "" {
		return fmt.Errorf("%s %q is not the proxy's http URL", agent.TaskProxyEnv, proxyURL)
	}
	if name != "" && !agent.ValidTaskName(name) {
		return fmt.Errorf("%q is not a task's name (like 00042-word-word)", name)
	}
	u := url.URL{Scheme: "http", Host: proxy.LocalHost, Path: "/tasks"}
	q := url.Values{}
	if name != "" {
		u.Path += "/" + name
	}
	if asJSON {
		q.Set("json", "1")
	}
	if f.Ended {
		q.Set("ended", "1")
	}
	if !f.Since.IsZero() {
		q.Set("since", f.Since.UTC().Format(time.RFC3339))
	}
	if f.Grep != "" {
		q.Set("grep", f.Grep)
	}
	u.RawQuery = q.Encode()
	client := &http.Client{
		Transport: &http.Transport{Proxy: http.ProxyURL(pu)},
		Timeout:   time.Minute,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errors.New("cage does not redirect")
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("cannot ask the proxy for the tasks: %w", err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxTaskAnswer+1))
	if err != nil {
		return fmt.Errorf("the proxy's answer: %w", err)
	}
	if len(b) > maxTaskAnswer {
		return fmt.Errorf("the proxy's answer is longer than %d bytes", maxTaskAnswer)
	}
	if resp.StatusCode != http.StatusOK {
		msg, _, _ := strings.Cut(strings.TrimSpace(string(b)), "\n")
		if len(msg) > 500 {
			msg = msg[:500]
		}
		return fmt.Errorf("the proxy answered %s: %s", resp.Status, printable(msg))
	}
	// The text was made printable where it was written; once more here,
	// as it reaches the agent's terminal.
	_, err = io.WriteString(w, printable(string(b)))
	return err
}
