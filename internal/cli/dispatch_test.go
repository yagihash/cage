package cli

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yagihash/cage/internal/agent"
	"github.com/yagihash/cage/internal/dispatch"
	"github.com/yagihash/cage/internal/state"
)

func dispatchFixture(t *testing.T, developers string) string {
	t.Helper()
	dir := agentFixture(t, "/nonexistent/claude")
	os.WriteFile(filepath.Join(dir, "developer.md"), []byte("You are the developer.\n"), 0o600)
	os.WriteFile(filepath.Join(dir, "dispatch.yaml"), []byte("agent: agent.yaml\nprompt: developer.md\nrepository: o/r\nreviewer: yagihash-cage-reviewer\nuser: yagihash\ndevelopers: "+developers+"\n"), 0o600)
	for _, title := range []string{"one", "two", "three"} {
		if _, e, code := cageTask(t, dir, "", "add", title); code != 0 {
			t.Fatalf("add: %d %s", code, e)
		}
	}
	return dir
}

// cage dispatch --once --dry-run says what it would do and
// changes nothing, so it also runs beside a dispatcher.
func TestDispatchOnceDryRun(t *testing.T) {
	dir := dispatchFixture(t, "2")
	lock, err := dispatch.TakeLock(filepath.Join(dir, "state"))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	env, _, errb := testEnv(dir)
	if code := Main(context.Background(), []string{"cage", "dispatch", "--once", "--dry-run"}, env); code != 0 {
		t.Fatalf("code %d: %s", code, errb)
	}
	log := errb.String()
	if n := strings.Count(log, "would start the developer"); n != 2 || !strings.Contains(log, agent.TaskName(1)) || strings.Contains(log, agent.TaskName(3)) {
		t.Errorf("two developers were to start, on the oldest two:\n%s", log)
	}
	out, _, _ := cageTask(t, dir, "", "list")
	if strings.Count(out, "waiting") != 3 {
		t.Errorf("a dry run changed the tasks:\n%s", out)
	}
}

// #93: a dry run does not make the store, nor upgrade one of an older form.
func TestDispatchDryRunDoesNotTouchTheStore(t *testing.T) {
	dir := agentFixture(t, "/nonexistent/claude")
	os.WriteFile(filepath.Join(dir, "developer.md"), []byte("p\n"), 0o600)
	os.WriteFile(filepath.Join(dir, "dispatch.yaml"), []byte("agent: agent.yaml\nprompt: developer.md\nrepository: o/r\nreviewer: yagihash-cage-reviewer\nuser: yagihash\n"), 0o600)
	env, _, errb := testEnv(dir)
	if code := Main(context.Background(), []string{"cage", "dispatch", "--once", "--dry-run"}, env); code == 0 {
		t.Fatalf("a dry run with no store went on: %s", errb)
	}
	if _, err := os.Stat(filepath.Join(dir, "state", state.DBFile)); err == nil {
		t.Error("a dry run made the store")
	}
}

// One dispatcher runs at a time; a round of a real one gives the lock back.
func TestDispatchOnceTakesTheLock(t *testing.T) {
	dir := dispatchFixture(t, "1")
	// The cage that starts a developer is a script that ends at once: the
	// round fails (it never held the lock), and that is not what is tested.
	fake := filepath.Join(dir, "fake-cage")
	os.WriteFile(fake, []byte("#!/bin/sh\necho '{\"session_id\":\"s\"}'\n"), 0o700)
	env, _, errb := testEnv(dir)
	env.Cage = fake
	if code := Main(context.Background(), []string{"cage", "dispatch", "--once"}, env); code == 0 || !strings.Contains(errb.String(), "before it held the lock") {
		t.Fatalf("code %d: %s", code, errb)
	}
	lock, err := dispatch.TakeLock(filepath.Join(dir, "state"))
	if err != nil {
		t.Fatalf("the lock was not given back: %v", err)
	}
	env, _, errb = testEnv(dir)
	if code := Main(context.Background(), []string{"cage", "dispatch", "--once"}, env); code != 1 || !strings.Contains(errb.String(), "another cage dispatch is running") {
		t.Errorf("a second dispatcher: code %d: %s", code, errb)
	}
	lock.Release()
}

func TestDispatchRefusesABadConfig(t *testing.T) {
	dir := dispatchFixture(t, "2")
	os.WriteFile(filepath.Join(dir, "dispatch.yaml"), []byte("agent: agent.yaml\nprompt: nope.md\nrepository: o/r\nreviewer: yagihash-cage-reviewer\nuser: yagihash\n"), 0o600)
	env, _, errb := testEnv(dir)
	if code := Main(context.Background(), []string{"cage", "dispatch", "--once", "--dry-run"}, env); code != 1 || !strings.Contains(errb.String(), "nope.md") {
		t.Errorf("code %d: %s", code, errb)
	}
}

// A developer runs in a task while its lock is held.
func TestDeveloperRunsWhileTheTaskIsLocked(t *testing.T) {
	dir := agentFixture(t, "/nonexistent/claude")
	ac, err := agent.LoadConfig(filepath.Join(dir, "agent.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	name := agent.TaskName(1)
	if busy, err := developerRuns(ac, name); busy || err != nil {
		t.Fatalf("a task with no claim: %v, %v", busy, err)
	}
	if err := ac.EnsureClaim(name); err != nil {
		t.Fatal(err)
	}
	if busy, err := developerRuns(ac, name); busy || err != nil {
		t.Fatalf("a free task: %v, %v", busy, err)
	}
	f, err := ac.LockTask(name)
	if err != nil {
		t.Fatal(err)
	}
	if busy, err := developerRuns(ac, name); !busy || err != nil {
		t.Errorf("a locked task: %v, %v", busy, err)
	}
	f.Close()
	if busy, _ := developerRuns(ac, name); busy {
		t.Error("the lock was not given back")
	}

}

// One round makes no event subscription: nothing would wait for its events,
// or delete it.
func TestDispatchOnceSubscribesToNothing(t *testing.T) {
	dir := dispatchFixture(t, "0")
	st, err := state.Open(filepath.Join(dir, "state"), filepath.Join(dir, "state", "tasks"))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Start(context.Background(), agent.TaskName(1)); err != nil {
		t.Fatal(err)
	}
	st.Close()
	env, _, errb := testEnv(dir)
	env.HTTPClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		body, code := "{}", http.StatusNotFound
		if branch, ok := strings.CutPrefix(r.URL.Path, "/repos/o/r/git/matching-refs/heads/"); ok {
			body, code = `[{"ref":"refs/heads/`+branch+`/1","object":{"sha":"h1"}}]`, http.StatusOK
		} else if r.URL.Path == "/repos/o/r/pulls" {
			body, code = `[{"number":7,"head":{"sha":"h1"},"base":{"ref":"main"}}]`, http.StatusOK
		}
		return &http.Response{StatusCode: code, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	})}
	var subscribed atomic.Bool
	env.GH = func(_ context.Context, args ...string) ([]byte, error) {
		if args[0] == "event" {
			subscribed.Store(true)
			return []byte("sub_1\n"), nil
		}
		return []byte("t\n"), nil
	}
	env.GHStream = func(ctx context.Context, _ func(string), _ ...string) error { <-ctx.Done(); return ctx.Err() }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	Main(ctx, []string{"cage", "dispatch", "--once"}, env)
	pulls, err := state.ReadOpenPulls(filepath.Join(dir, "state"))
	if err != nil || len(pulls.Pulls) != 1 {
		t.Fatalf("the round read no pull request: %+v, %v\n%s", pulls, err, errb)
	}
	time.Sleep(200 * time.Millisecond) // a subscription is made beside the round
	if subscribed.Load() {
		t.Error("a round of --once made an event subscription")
	}
}
