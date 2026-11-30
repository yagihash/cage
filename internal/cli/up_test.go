package cli

import (
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yagihash/cage/internal/config"
	"github.com/yagihash/cage/internal/gitcheck"
	"github.com/yagihash/cage/internal/project"
)

// fakeParts stands in for the parts cage up runs: each records the config
// it was given and runs until ctx is done, or returns fail[name] at once.
type fakeParts struct {
	mu      sync.Mutex
	configs map[string]string
	fail    map[string]error
}

func (f *fakeParts) run(name string) func(context.Context, Env, []string) error {
	return func(ctx context.Context, _ Env, args []string) error {
		f.mu.Lock()
		f.configs[name] = strings.Join(args, " ")
		err := f.fail[name]
		f.mu.Unlock()
		if err != nil {
			return err
		}
		<-ctx.Done()
		return ctx.Err()
	}
}

func (f *fakeParts) started(name string) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.configs[name]
	return c, ok
}

// stubUp replaces what cage up runs for the test, and returns the fakes.
func stubUp(t *testing.T, fail map[string]error, ready error, base error) (*fakeParts, *[]string) {
	t.Helper()
	f := &fakeParts{configs: map[string]string{}, fail: fail}
	parts, eb, pr, uc := upParts, ensureBase, proxyReady, upCheck
	t.Cleanup(func() { upParts, ensureBase, proxyReady, upCheck = parts, eb, pr, uc })
	upCheck = func(context.Context, Env, *config.Workspace) ([]project.Result, error) {
		return []project.Result{{Check: "all", State: project.Holds}}, nil
	}
	upParts.proxy, upParts.gate, upParts.review, upParts.dispatch = f.run("proxy"), f.run("gate"), f.run("review"), f.run("dispatch")
	var bases []string
	ensureBase = func(_ context.Context, _ Env, repo, dir string) error {
		bases = append(bases, repo+" "+dir)
		return base
	}
	proxyReady = func(context.Context, []string) error { return ready }
	return f, &bases
}

func TestUpRunsTheParts(t *testing.T) {
	f, bases := stubUp(t, nil, nil, nil)
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	env, out, errb := testEnv(writeProject(t))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int)
	go func() { done <- Main(ctx, []string{"cage", "up"}, env) }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, ok := f.started("dispatch"); ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the parts did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("exit code = %d, stderr = %q", code, errb.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cage up did not stop after the context was cancelled")
	}
	dir := filepath.Join(os.Getenv("XDG_DATA_HOME"), "cage", "projects", "rivus")
	for name, file := range map[string]string{"proxy": "proxy.yaml", "gate": "gate.yaml", "review": "review.yaml", "dispatch": "dispatch.yaml"} {
		if c, _ := f.started(name); c != "--config "+filepath.Join(dir, "state", "config", file) {
			t.Errorf("%s started with %q", name, c)
		}
	}
	if len(*bases) != 1 || (*bases)[0] != "yagihash/rivus "+filepath.Join(dir, "repos", "yagihash", "rivus") {
		t.Errorf("base clones = %q", *bases)
	}
	for _, want := range []string{"project rivus (yagihash/rivus)", "the parts' configuration in", "running the proxy", "cage: stopped"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("stdout = %q, want it to contain %q", out.String(), want)
		}
	}
}

// One part that stops stops cage up, and the rest with it.
func TestUpStopsWhenAPartStops(t *testing.T) {
	f, _ := stubUp(t, map[string]error{"gate": errors.New("boom")}, nil, nil)
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	env, _, errb := testEnv(writeProject(t))
	done := make(chan int)
	go func() { done <- Main(context.Background(), []string{"cage", "up"}, env) }()
	select {
	case code := <-done:
		if code != 1 || !strings.Contains(errb.String(), "gate: boom") {
			t.Errorf("code %d, stderr %q", code, errb.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cage up did not stop when the gate stopped")
	}
	if _, ok := f.started("proxy"); !ok {
		t.Error("the proxy was not started")
	}
}

func TestUpWaitsForTheProxy(t *testing.T) {
	f, _ := stubUp(t, nil, errors.New("not listening"), nil)
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	env, _, errb := testEnv(writeProject(t))
	if code := Main(context.Background(), []string{"cage", "up"}, env); code != 1 || !strings.Contains(errb.String(), "the proxy did not start") {
		t.Errorf("code %d, stderr %q", code, errb.String())
	}
	for _, name := range []string{"gate", "review", "dispatch"} {
		if _, ok := f.started(name); ok {
			t.Errorf("%s started without the proxy", name)
		}
	}
}

func TestUpNeedsTheBaseClone(t *testing.T) {
	f, _ := stubUp(t, nil, nil, errors.New("no access"))
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	env, _, errb := testEnv(writeProject(t))
	if code := Main(context.Background(), []string{"cage", "up"}, env); code != 1 || !strings.Contains(errb.String(), "base clone of yagihash/rivus: no access") {
		t.Errorf("code %d, stderr %q", code, errb.String())
	}
	if _, ok := f.started("proxy"); ok {
		t.Error("the proxy started without a base clone")
	}
}

func TestWaitListening(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	defer ln.Close()
	if err := waitListening(context.Background(), []string{ln.Addr().String()}); err != nil {
		t.Errorf("listening: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	// Port 0 never takes a connection.
	if err := waitListening(ctx, []string{"127.0.0.1:0"}); err == nil || !strings.Contains(err.Error(), "127.0.0.1:0") {
		t.Errorf("nobody listening: %v", err)
	}
}

// A base clone that is there already is checked, not made again.
func TestCloneBaseKeepsOne(t *testing.T) {
	base := filepath.Join(t.TempDir(), "r")
	if out, err := exec.Command("git", "init", "--quiet", base).CombinedOutput(); err != nil {
		t.Skipf("git init: %v %s", err, out)
	}
	env, _, _ := testEnv(base)
	env.GH = func(context.Context, ...string) ([]byte, error) { return nil, errors.New("gh must not be asked") }
	if err := cloneBase(context.Background(), env, "o/r", base); err != nil {
		t.Errorf("cloneBase of a plain clone: %v", err)
	}
	if err := os.WriteFile(filepath.Join(base, ".git", "hooks", "pre-commit"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := cloneBase(context.Background(), env, "o/r", base); err == nil {
		t.Error("cloneBase took a base clone with a hook")
	}
}

// gitRepo makes a repository with one commit on main, to clone from.
func gitRepo(t *testing.T) string {
	t.Helper()
	src := filepath.Join(t.TempDir(), "src")
	for _, args := range [][]string{
		{"init", "--quiet", "-b", "main", src},
		{"-C", src, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "--quiet", "--allow-empty", "-m", "first"},
		{"-C", src, "tag", "v1"},
	} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Skipf("git %v: %v %s", args, err, out)
		}
	}
	return src
}

// The base clone cage up makes is one gitcheck takes as a base clone, with
// the settings ADR-028 asks for, and nothing is left beside it.
func TestCloneBaseMakesOne(t *testing.T) {
	src := gitRepo(t)
	old := baseRemote
	t.Cleanup(func() { baseRemote = old })
	baseRemote = func(string) (string, []string) { return src, []string{"-c", "protocol.file.allow=always"} }
	parent := t.TempDir()
	base := filepath.Join(parent, "o", "r")
	env, _, errb := testEnv(parent)
	env.GH = func(context.Context, ...string) ([]byte, error) {
		return nil, errors.New("gh must not be asked for a local clone")
	}
	if err := cloneBase(context.Background(), env, "o/r", base); err != nil {
		t.Fatalf("cloneBase: %v", err)
	}
	if err := gitcheck.CheckBase(base); err != nil {
		t.Error(err)
	}
	for k, want := range map[string]string{"gc.auto": "0", "gc.pruneExpire": "never"} {
		out, err := exec.Command("git", "-C", base, "config", "--local", k).Output()
		if err != nil || strings.TrimSpace(string(out)) != want {
			t.Errorf("%s = %q, %v", k, out, err)
		}
	}
	entries, _ := os.ReadDir(filepath.Join(parent, "o"))
	if len(entries) != 1 {
		t.Errorf("beside the base clone: %v", entries)
	}
	if !strings.Contains(errb.String(), "made the base clone") {
		t.Errorf("stderr = %q", errb.String())
	}
}

// A clone that fails leaves nothing, and never removes a base clone that
// is not its own.
func TestCloneBaseFailureLeavesNothing(t *testing.T) {
	old := baseRemote
	t.Cleanup(func() { baseRemote = old })
	baseRemote = func(string) (string, []string) {
		return filepath.Join(t.TempDir(), "none"), []string{"-c", "protocol.file.allow=always"}
	}
	parent := t.TempDir()
	base := filepath.Join(parent, "o", "r")
	env, _, _ := testEnv(parent)
	if err := cloneBase(context.Background(), env, "o/r", base); err == nil {
		t.Fatal("cloneBase of nothing succeeded")
	}
	entries, _ := os.ReadDir(filepath.Join(parent, "o"))
	if len(entries) != 0 {
		t.Errorf("left behind: %v", entries)
	}
}

func TestUpRefusesPortsInUse(t *testing.T) {
	f, _ := stubUp(t, nil, nil, nil)
	ln, err := net.Listen("tcp", "127.0.0.1:18201")
	if err != nil {
		t.Skip(err)
	}
	defer ln.Close()
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	env, _, errb := testEnv(writeProject(t))
	if code := Main(context.Background(), []string{"cage", "up"}, env); code != 1 || !strings.Contains(errb.String(), "127.0.0.1:18201 is in use") {
		t.Errorf("code %d, stderr %q", code, errb.String())
	}
	if _, ok := f.started("proxy"); ok {
		t.Error("the proxy started on a port in use")
	}
}

// Ctrl-C while cage up starts is a stop, not a failure.
func TestUpStoppedWhileStarting(t *testing.T) {
	_, _ = stubUp(t, nil, nil, nil)
	ctx, cancel := context.WithCancel(context.Background())
	proxyReady = func(ctx context.Context, _ []string) error {
		cancel()
		<-ctx.Done()
		return ctx.Err()
	}
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	env, out, errb := testEnv(writeProject(t))
	if code := Main(ctx, []string{"cage", "up"}, env); code != 0 || !strings.Contains(out.String(), "cage: stopped") {
		t.Errorf("code %d, stdout %q, stderr %q", code, out.String(), errb.String())
	}
}

// The proxy's own error is told once.
func TestUpProxyErrorOnce(t *testing.T) {
	_, _ = stubUp(t, map[string]error{"proxy": errors.New("no CA")}, nil, nil)
	proxyReady = waitListening
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	env, _, errb := testEnv(writeProject(t))
	if code := Main(context.Background(), []string{"cage", "up"}, env); code != 1 || strings.Count(errb.String(), "no CA") != 1 {
		t.Errorf("code %d, stderr %q", code, errb.String())
	}
}

func TestLockBase(t *testing.T) {
	base := filepath.Join(t.TempDir(), "r")
	a, err := lockBase(context.Background(), base)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if _, err := lockBase(ctx, base); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("second lock while held: %v", err)
	}
	a.Close()
	b, err := lockBase(context.Background(), base)
	if err != nil {
		t.Errorf("lock after release: %v", err)
	} else {
		b.Close()
	}
}

// cage up starts nothing unless every check holds: undecided too stops it
// (ADR-20261130T110923Z-060bf48f).
func TestUpRefusesTheGitHubSide(t *testing.T) {
	for _, s := range []project.State{project.Fails, project.Undecided} {
		f, _ := stubUp(t, nil, nil, nil)
		upCheck = func(context.Context, Env, *config.Workspace) ([]project.Result, error) {
			return []project.Result{{Repository: "o/r", Check: "x", State: project.Holds}, {Repository: "o/r", Check: "gate-required", State: s, Reason: "why"}}, nil
		}
		t.Setenv("XDG_DATA_HOME", t.TempDir())
		env, _, errb := testEnv(writeProject(t))
		if code := Main(context.Background(), []string{"cage", "up"}, env); code != 1 ||
			!strings.Contains(errb.String(), string(s)+" o/r gate-required: why") || !strings.Contains(errb.String(), "set the project up again") {
			t.Errorf("%s: code %d, stderr %q", s, code, errb.String())
		}
		if _, ok := f.started("proxy"); ok {
			t.Errorf("%s: the proxy started", s)
		}
	}
}

func TestGitHubRemote(t *testing.T) {
	for url, want := range map[string]string{
		"https://github.com/yagihash/cages.git":  "yagihash/cages",
		"https://github.com/yagihash/cages":      "yagihash/cages",
		"git@github.com:yagihash/cages.git":      "yagihash/cages",
		"ssh://git@github.com/yagihash/cages":    "yagihash/cages",
		"https://example.com/yagihash/cages":     "",
		"https://user@GitHub.com/yagihash/cages": "yagihash/cages",
		"/srv/cages":                             "",
	} {
		got := ""
		if m := githubRemote.FindStringSubmatch(url); m != nil {
			got = m[1]
		}
		if got != want {
			t.Errorf("%s: %q, want %q", url, got, want)
		}
	}
}

func TestCagesRepository(t *testing.T) {
	repo := func(t *testing.T, origin string) string {
		t.Helper()
		root := t.TempDir()
		if out, err := exec.Command("git", "init", "--quiet", root).CombinedOutput(); err != nil {
			t.Skipf("git init: %v %s", err, out)
		}
		if origin != "" {
			if out, err := exec.Command("git", "-C", root, "remote", "add", "origin", origin).CombinedOutput(); err != nil {
				t.Fatalf("git remote add: %v %s", err, out)
			}
		}
		return root
	}
	for _, c := range []struct {
		name, origin, want string
		err                bool
	}{
		{"github", "https://github.com/o/cages.git", "o/cages", false},
		{"no origin", "", "", false},
		{"a local origin", "/srv/cages", "", false},
		{"an ssh alias", "git@github-work:o/cages.git", "", true},
		{"another host", "https://example.com/o/cages", "", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := cagesRepository(context.Background(), repo(t, c.origin))
			if got != c.want || (err != nil) != c.err {
				t.Errorf("%q, %v; want %q, error %v", got, err, c.want, c.err)
			}
		})
	}
	if got, err := cagesRepository(context.Background(), t.TempDir()); got != "" || err != nil {
		t.Errorf("not a repository: %q, %v", got, err)
	}
	wt := t.TempDir()
	os.WriteFile(filepath.Join(wt, ".git"), []byte("gitdir: /elsewhere\n"), 0o644)
	if _, err := cagesRepository(context.Background(), wt); err == nil {
		t.Error("a worktree's origin was taken as known")
	}
}

// Ctrl-C while checking is a stop: the check's answers are then not the
// GitHub side's.
func TestUpStoppedWhileChecking(t *testing.T) {
	f, _ := stubUp(t, nil, nil, nil)
	ctx, cancel := context.WithCancel(context.Background())
	upCheck = func(context.Context, Env, *config.Workspace) ([]project.Result, error) {
		cancel()
		return []project.Result{{Check: "x", State: project.Undecided, Reason: "context canceled"}}, nil
	}
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	env, out, errb := testEnv(writeProject(t))
	if code := Main(ctx, []string{"cage", "up"}, env); code != 0 || !strings.Contains(out.String(), "cage: stopped") || strings.Contains(errb.String(), "set the project up again") {
		t.Errorf("code %d, stdout %q, stderr %q", code, out.String(), errb.String())
	}
	if _, ok := f.started("proxy"); ok {
		t.Error("the proxy started")
	}
}
