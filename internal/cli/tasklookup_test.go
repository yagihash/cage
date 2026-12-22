package cli

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yagihash/cage/internal/agent"
	"github.com/yagihash/cage/internal/proxy"
	"github.com/yagihash/cage/internal/testenv"
)

// startTaskProxy serves the proxy with the tasks of the project in dir
// answered on the plan listener, and a dev listener without them, as cage
// proxy does with the proxy.yaml cage up writes. It returns the listeners'
// URLs.
func startTaskProxy(t *testing.T, dir string) (plan, dev string) {
	t.Helper()
	testenv.NeedsPorts(t)
	c, err := agent.LoadConfig(filepath.Join(dir, "agent.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	ca, err := proxy.LoadOrCreateCA(filepath.Join(t.TempDir(), "ca"))
	if err != nil {
		t.Fatal(err)
	}
	s, err := proxy.NewServer(ca, proxy.Config{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	s.Local = map[string]http.Handler{"plan": taskAnswers(c.StateDir(), slog.New(slog.DiscardHandler))}
	var lns []proxy.Listener
	for _, role := range []string{"plan", "dev"} {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		lns = append(lns, proxy.Listener{Listener: ln, Role: role})
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- proxy.Serve(ctx, s, lns...) }()
	t.Cleanup(func() { cancel(); <-done })
	return "http://" + lns[0].Addr().String(), "http://" + lns[1].Addr().String()
}

// In the planner's sandbox, cage task show and cage task list say what they
// say outside, read through the planner's proxy; the store is out of reach
// there, and nothing else of cage task runs.
func TestTaskCommandsInThePlannersSandbox(t *testing.T) {
	dir := agentFixture(t, "/nonexistent/claude")
	body := filepath.Join(t.TempDir(), "body.md")
	os.WriteFile(body, []byte("Do the thing.\n\x1b[31mred\x1b[0m\n"), 0o600)
	for _, title := range []string{"first task", "second", "third"} {
		if _, e, code := cageTask(t, dir, "", "add", title, "--body", body); code != 0 {
			t.Fatalf("add: %s", e)
		}
	}
	for _, n := range []int{1, 3} {
		if _, e, code := cageTask(t, dir, "", "cancel", agent.TaskName(n)); code != 0 {
			t.Fatalf("cancel: %s", e)
		}
	}
	outside := func(args ...string) string {
		t.Helper()
		out, e, code := cageTask(t, dir, "", args...)
		if code != 0 {
			t.Fatalf("%v outside: %s", args, e)
		}
		return out
	}
	want := map[string][]string{
		"show":         {"show", agent.TaskName(1)},
		"show json":    {"show", agent.TaskName(2), "--json"},
		"list":         {"list"},
		"list ended":   {"list", "--ended"},
		"list grep":    {"list", "--grep", "SECOND"},
		"list since":   {"list", "--ended", "--since", "1h", "--json"},
		"list nothing": {"list", "--since", "2999-01-01"},
	}
	wantOut := map[string]string{}
	for k, args := range want {
		wantOut[k] = outside(args...)
	}

	plan, dev := startTaskProxy(t, dir)
	sandbox := t.TempDir() // no agent.yaml, no store: as the planner's clone
	t.Setenv(agent.TaskProxyEnv, plan)
	for k, args := range want {
		out, e, code := cageTask(t, sandbox, "", args...)
		if code != 0 || out != wantOut[k] {
			t.Errorf("%s in the sandbox: %d %q, stderr %q; outside %q", k, code, out, e, wantOut[k])
		}
	}
	if strings.Contains(wantOut["show"], "\x1b") {
		t.Errorf("show passes an escape: %q", wantOut["show"])
	}
	if got := wantOut["list ended"]; got != "-\t"+agent.TaskName(3)+"\tcancelled\tthird\n-\t"+agent.TaskName(1)+"\tcancelled\tfirst task\n" {
		t.Errorf("list --ended = %q, want the latest first", got)
	}
	if got := wantOut["list grep"]; got != "1\t"+agent.TaskName(2)+"\twaiting\tsecond\n" {
		t.Errorf("list --grep = %q", got)
	}

	for _, tt := range []struct {
		args []string
		want string
	}{
		{[]string{"add", "x"}, "is not run"},
		{[]string{"cancel", agent.TaskName(2)}, "is not run"},
		{[]string{"show", "../state"}, "not a task's name"},
		{[]string{"show", "00099-no-task"}, "no task 00099-no-task"},
		{[]string{"list", "--grep", strings.Repeat("x", maxGrep+1)}, "longer than"},
	} {
		out, e, code := cageTask(t, sandbox, "", tt.args...)
		if code == 0 || out != "" || !strings.Contains(e, tt.want) {
			t.Errorf("%v: %d %q %q, want an error with %q", tt.args, code, out, e, tt.want)
		}
	}

	// Another role's proxy does not answer.
	t.Setenv(agent.TaskProxyEnv, dev)
	if out, e, code := cageTask(t, sandbox, "", "show", agent.TaskName(1)); code == 0 || out != "" {
		t.Errorf("the dev proxy answered: %d %q %q", code, out, e)
	}
}

// The answer takes only the paths and queries cage task show and list
// send, and only reads.
func TestTaskAnswersCheckTheRequest(t *testing.T) {
	dir := agentFixture(t, "/nonexistent/claude")
	if _, e, code := cageTask(t, dir, "", "add", "first"); code != 0 {
		t.Fatal(e)
	}
	c, err := agent.LoadConfig(filepath.Join(dir, "agent.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	h := taskAnswers(c.StateDir(), slog.New(slog.DiscardHandler))
	get := func(target string) (int, string) {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "http://cage.invalid"+target, nil))
		b, _ := io.ReadAll(w.Result().Body)
		return w.Code, string(b)
	}
	if code, body := get("/tasks/" + agent.TaskName(1)); code != http.StatusOK || !strings.HasPrefix(body, "name: "+agent.TaskName(1)+"\n") {
		t.Errorf("show: %d %q", code, body)
	}
	if code, body := get("/tasks?json=1"); code != http.StatusOK || !strings.Contains(body, `"name": "`+agent.TaskName(1)+`"`) {
		t.Errorf("list: %d %q", code, body)
	}
	for target, want := range map[string]int{
		"/":                      http.StatusBadRequest,
		"/tasks/":                http.StatusBadRequest,
		"/tasks/..%2Fstate":      http.StatusBadRequest,
		"/tasks/review-00001":    http.StatusBadRequest,
		"/tasks?json=2":          http.StatusBadRequest,
		"/tasks?ended=1&ended=1": http.StatusBadRequest,
		"/tasks?since=yesterday": http.StatusBadRequest,
		"/tasks?body=1":          http.StatusBadRequest,
		"/tasks/" + agent.TaskName(1) + "?ended=1":      http.StatusBadRequest,
		"/tasks?grep=" + strings.Repeat("x", maxGrep+1): http.StatusBadRequest,
		"/tasks/00099-no-task":                          http.StatusNotFound,
	} {
		if code, body := get(target); code != want {
			t.Errorf("%s: %d %q, want %d", target, code, body, want)
		}
	}
}

// cage up gives the planner cage on its PATH and its proxy's URL, and its
// proxy the project's tasks; the other agents have neither.
func TestTaskLookupIsThePlannersOnly(t *testing.T) {
	dir := agentFixture(t, "/nonexistent/claude")
	os.WriteFile(filepath.Join(dir, "proxy.yaml"), []byte("ca_dir: ca\nroles:\n  dev: {listen: 127.0.0.1:18091}\n  plan: {listen: 127.0.0.1:18093, tasks: planner.yaml}\n"), 0o600)
	os.WriteFile(filepath.Join(dir, "planner.yaml"), []byte("proxy: proxy.yaml\nworktree: work\nclaude: /nonexistent/claude\ntask_lookup: true\ndata_dir: data\n"), 0o600)
	run := func(config, role string) string {
		t.Helper()
		env, out, errb := testEnv(dir)
		if code := Main(context.Background(), []string{"cage", "agent", "run", "--config", config, "--role", role, "--dry-run"}, env); code != 0 {
			t.Fatalf("%s: %s", config, errb.String())
		}
		// The settings, where the Bash commands' environment is.
		first, _, _ := strings.Cut(out.String(), "\n")
		b, err := os.ReadFile(strings.TrimPrefix(first, "settings: "))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	plan := run("planner.yaml", "plan")
	if !strings.Contains(plan, agent.TaskProxyEnv+`": "http://127.0.0.1:18093"`) {
		t.Errorf("the planner's settings lack %s:\n%s", agent.TaskProxyEnv, plan)
	}
	real, _ := filepath.EvalSymlinks(dir)
	if fi, err := os.Lstat(filepath.Join(real, "data", "agent", "plan", "bin", agent.CageCommand)); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("no cage on the planner's PATH: %v", err)
	}
	devOut := run("agent.yaml", "dev")
	if strings.Contains(devOut, agent.TaskProxyEnv) {
		t.Errorf("the developer has %s:\n%s", agent.TaskProxyEnv, devOut)
	}
	if _, err := os.Lstat(filepath.Join(real, "agent", "dev", "bin", agent.CageCommand)); err == nil {
		t.Error("cage is on the developer's PATH")
	}
	// A planner whose proxy does not answer the tasks is refused.
	os.WriteFile(filepath.Join(dir, "planner.yaml"), []byte("proxy: proxy.yaml\nworktree: work\nclaude: /nonexistent/claude\ntask_lookup: true\n"), 0o600)
	env, _, errb := testEnv(dir)
	if code := Main(context.Background(), []string{"cage", "agent", "run", "--config", "planner.yaml", "--role", "dev", "--dry-run"}, env); code == 0 || !strings.Contains(errb.String(), "has no tasks") {
		t.Errorf("task_lookup with a role without tasks: %d %s", code, errb.String())
	}
}
