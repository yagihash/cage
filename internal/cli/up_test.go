package cli

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yagihash/cage/internal/config"
	"github.com/yagihash/cage/internal/events"
	"github.com/yagihash/cage/internal/gitcheck"
	"github.com/yagihash/cage/internal/project"
	"github.com/yagihash/cage/internal/state"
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
	log, err := os.ReadFile(filepath.Join(dir, "logs", "up.log"))
	if err != nil {
		t.Fatal(err)
	}
	// cage up logs as the parts do: logfmt on stderr, nothing on stdout.
	if out.Len() != 0 {
		t.Errorf("stdout = %q", out.String())
	}
	for _, want := range []string{"msg=project component=up repositories=yagihash/rivus", "parts_config=" + filepath.Join(dir, "state", "config"), "log=" + filepath.Join(dir, "logs", "up.log"), `msg="running the proxy`, "msg=stopped component=up"} {
		if !strings.Contains(errb.String(), want) {
			t.Errorf("stderr = %q, want it to contain %q", errb.String(), want)
		}
		if !strings.Contains(string(log), want) {
			t.Errorf("up.log = %q, want it to contain %q", log, want)
		}
	}
	if first, _, _ := strings.Cut(string(log), "\n"); !strings.HasPrefix(first, "time=") || !strings.Contains(first, `msg="cage up started" component=up version=`) || !strings.HasSuffix(first, fmt.Sprintf("project=rivus pid=%d", os.Getpid())) {
		t.Errorf("up.log does not start with the run's line: %q", first)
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
// the settings it needs, and nothing is left beside it.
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
	for k, want := range map[string]string{"gc.auto": "0", "gc.pruneExpire": "never", "maintenance.auto": "false"} {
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
	dir, port := writeProjectPorts(t)
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Skip(err)
	}
	defer ln.Close()
	data := t.TempDir()
	t.Setenv("XDG_DATA_HOME", data)
	env, _, errb := testEnv(dir)
	if code := Main(context.Background(), []string{"cage", "up"}, env); code != 1 || !strings.Contains(errb.String(), addr+" is in use") {
		t.Errorf("code %d, stderr %q", code, errb.String())
	}
	if _, ok := f.started("proxy"); ok {
		t.Error("the proxy started on a port in use")
	}
	// The other cage up's log and the configuration its parts read are
	// left as they are: nothing of the project is written.
	filepath.WalkDir(data, func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			t.Errorf("wrote %s", path)
		}
		return nil
	})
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
	if code := Main(ctx, []string{"cage", "up"}, env); code != 0 || !strings.Contains(errb.String(), "msg=stopped") {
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

// cage up starts nothing unless every check holds: undecided too stops it.
func TestUpRefusesTheGitHubSide(t *testing.T) {
	for _, s := range []project.State{project.Fails, project.Undecided} {
		f, _ := stubUp(t, nil, nil, nil)
		upCheck = func(context.Context, Env, *config.Workspace) ([]project.Result, error) {
			return []project.Result{{Repository: "o/r", Check: "x", State: project.Holds}, {Repository: "o/r", Check: "gate-required", State: s, Reason: "why"}}, nil
		}
		t.Setenv("XDG_DATA_HOME", t.TempDir())
		env, _, errb := testEnv(writeProject(t))
		if code := Main(context.Background(), []string{"cage", "up"}, env); code != 1 ||
			!strings.Contains(errb.String(), "state="+string(s)+" repository=o/r check=gate-required reason=why") || !strings.Contains(errb.String(), "set the project up again") {
			t.Errorf("%s: code %d, stderr %q", s, code, errb.String())
		}
		if _, ok := f.started("proxy"); ok {
			t.Errorf("%s: the proxy started", s)
		}
		// What went to stderr, and the error cage up ended with, are in the log.
		log, _ := os.ReadFile(filepath.Join(os.Getenv("XDG_DATA_HOME"), "cage", "projects", "rivus", "logs", "up.log"))
		if !strings.Contains(string(log), "state="+string(s)+" repository=o/r check=gate-required reason=why") || !strings.Contains(string(log), `msg="cage up ended" component=up err="the GitHub side does not hold`) {
			t.Errorf("%s: up.log = %q", s, log)
		}
	}
}

func TestRotatingLog(t *testing.T) {
	dir := t.TempDir()
	r, err := openUpLog(dir)
	if err != nil {
		t.Fatal(err)
	}
	r.max, r.keep = 10, 3
	path := filepath.Join(dir, "up.log")
	read := func(p string) string { b, _ := os.ReadFile(p); return string(b) }
	for _, line := range []string{"aaaa\n", "bbbb\n", "cccc\n", "dddd\n", "eeee\n", "ffff\n", "gggg\n", "hhhh\n", "iiii\n"} {
		if _, err := r.Write([]byte(line)); err != nil {
			t.Fatal(err)
		}
	}
	// Two lines a file; one write is never split; three old files are kept.
	for p, want := range map[string]string{path: "iiii\n", path + ".1": "gggg\nhhhh\n", path + ".2": "eeee\nffff\n", path + ".3": "cccc\ndddd\n"} {
		if got := read(p); got != want {
			t.Errorf("%s = %q, want %q", filepath.Base(p), got, want)
		}
	}
	if _, err := os.Stat(path + ".4"); !os.IsNotExist(err) {
		t.Errorf("up.log.4 is kept: %v", err)
	}
	// A line longer than the limit goes into a file of its own.
	r.Write([]byte("a line longer than ten\n"))
	if got := read(path); got != "a line longer than ten\n" {
		t.Errorf("long line: up.log = %q", got)
	}
	// Opening it again appends, and counts what is there.
	r.Close()
	r2, err := openUpLog(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer r2.Close()
	if r2.size != int64(len("a line longer than ten\n")) {
		t.Errorf("size after reopening = %d", r2.size)
	}
	if _, err := r.Write([]byte("x")); err == nil {
		t.Error("a write after Close")
	}
}

// With a header, each file a rotation makes starts with it.
func TestRotatingLogHeader(t *testing.T) {
	dir := t.TempDir()
	r, err := openUpLog(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	r.max, r.keep = 12, 3
	r.setHeader(func() []byte { return []byte("head\n") })
	for _, line := range []string{"aaaa\n", "bbbb\n", "cccc\n"} {
		r.Write([]byte(line))
	}
	path := filepath.Join(dir, "up.log")
	for p, want := range map[string]string{path + ".1": "aaaa\nbbbb\n", path: "head\ncccc\n"} {
		if b, _ := os.ReadFile(p); string(b) != want {
			t.Errorf("%s = %q, want %q", filepath.Base(p), b, want)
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
	// A linked worktree (herdr makes them) reads the origin from the common dir.
	main := repo(t, "https://github.com/o/cages.git")
	if out, err := exec.Command("git", "-C", main, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "--allow-empty", "-m", "x", "--quiet").CombinedOutput(); err != nil {
		t.Fatalf("git commit: %v %s", err, out)
	}
	wt := filepath.Join(t.TempDir(), "wt")
	if out, err := exec.Command("git", "-C", main, "worktree", "add", "--quiet", "-b", "wt", wt).CombinedOutput(); err != nil {
		t.Fatalf("git worktree add: %v %s", err, out)
	}
	if got, err := cagesRepository(context.Background(), wt); got != "o/cages" || err != nil {
		t.Errorf("a linked worktree: %q, %v; want o/cages", got, err)
	}
	// The same with a relative gitdir, and one with no commondir (a submodule).
	rel := t.TempDir()
	os.MkdirAll(filepath.Join(rel, "g"), 0o755)
	os.WriteFile(filepath.Join(rel, "g", "config"), []byte("[remote \"origin\"]\n\turl = https://github.com/o/cages\n"), 0o644)
	os.WriteFile(filepath.Join(rel, ".git"), []byte("gitdir: g\n"), 0o644)
	if got, err := cagesRepository(context.Background(), rel); got != "o/cages" || err != nil {
		t.Errorf("a relative gitdir: %q, %v; want o/cages", got, err)
	}
	stale := t.TempDir()
	os.WriteFile(filepath.Join(stale, ".git"), []byte("gitdir: /nonexistent/x\n"), 0o644)
	if _, err := cagesRepository(context.Background(), stale); err == nil {
		t.Error("a gitdir that does not exist was taken as known")
	}
	bad := t.TempDir()
	os.WriteFile(filepath.Join(bad, ".git"), []byte("not a gitdir file\n"), 0o644)
	if _, err := cagesRepository(context.Background(), bad); err == nil {
		t.Error("a .git file that names no gitdir was taken as known")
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
	if code := Main(ctx, []string{"cage", "up"}, env); code != 0 || !strings.Contains(errb.String(), "msg=stopped") || strings.Contains(errb.String(), "set the project up again") {
		t.Errorf("code %d, stdout %q, stderr %q", code, out.String(), errb.String())
	}
	if _, ok := f.started("proxy"); ok {
		t.Error("the proxy started")
	}
}

// The log is best effort: a rotation that keeps failing is said once and
// tried again only later; a log that cannot be opened is tried again.
func TestRotatingLogFailures(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "up.log")
	// up.log.1 cannot be replaced: a directory with something in it.
	if err := os.MkdirAll(filepath.Join(path+".1", "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	r, err := openUpLog(dir)
	if err != nil {
		t.Fatal(err)
	}
	r.max, r.keep = 10, 1
	for range 5 {
		if _, err := r.Write([]byte("aaaa\n")); err != nil {
			t.Fatalf("a write failed: %v", err)
		}
	}
	b, _ := os.ReadFile(path)
	// Two lines fill max; it fails at the third, and is tried again only
	// after another max bytes (at the fifth), not on every write.
	if n := strings.Count(string(b), "cannot rotate the log"); n != 2 {
		t.Errorf("the failure was said %d times in 5 writes: %q", n, b)
	}
	if strings.Count(string(b), "aaaa\n") != 5 {
		t.Errorf("lines were lost: %q", b)
	}
	r.Close()

	// A log that is not a regular file is not opened (a FIFO would block),
	// and is tried again on a later write.
	dir = t.TempDir()
	path = filepath.Join(dir, "up.log")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	r, err = openUpLog(dir)
	if err == nil {
		t.Fatal("a directory opened as the log")
	}
	if _, err := r.Write([]byte("lost\n")); err == nil {
		t.Error("a write to a log that is a directory")
	}
	os.Remove(path)
	if _, err := r.Write([]byte("kept\n")); err != nil {
		t.Errorf("the log was not opened again: %v", err)
	}
	r.Close()
	if b, _ := os.ReadFile(path); string(b) != "kept\n" {
		t.Errorf("up.log = %q", b)
	}
}

// cage up moves the state store of an older cage to its new name before
// any part starts.
func TestUpMovesTheOldStateStore(t *testing.T) {
	stubUp(t, map[string]error{"gate": errors.New("boom")}, nil, nil)
	data := t.TempDir()
	t.Setenv("XDG_DATA_HOME", data)
	st := filepath.Join(data, "cage", "projects", "rivus", "state")
	s, err := state.Open(st, filepath.Join(st, "tasks"))
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	if err := os.Rename(filepath.Join(st, state.DBFile), filepath.Join(st, "task-store.sqlite")); err != nil {
		t.Fatal(err)
	}
	env, _, errb := testEnv(writeProject(t))
	Main(context.Background(), []string{"cage", "up"}, env)
	if _, err := os.Stat(filepath.Join(st, state.DBFile)); err != nil {
		t.Errorf("not moved: %v; stderr %q", err, errb.String())
	}
}

// At a stop, the proxy stops last: the developers dispatch waits for reach
// the network through it.
func TestUpStopsTheProxyLast(t *testing.T) {
	stubUp(t, nil, nil, nil)
	var mu sync.Mutex
	var order []string
	upParts.proxy = func(ctx context.Context, _ Env, _ []string) error {
		<-ctx.Done()
		mu.Lock()
		order = append(order, "proxy")
		mu.Unlock()
		return nil
	}
	started := make(chan struct{})
	upParts.dispatch = func(ctx context.Context, _ Env, _ []string) error {
		close(started)
		<-ctx.Done()
		time.Sleep(200 * time.Millisecond) // waits for its developers
		mu.Lock()
		order = append(order, "dispatch")
		mu.Unlock()
		return nil
	}
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	env, _, _ := testEnv(writeProject(t))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int)
	go func() { done <- Main(ctx, []string{"cage", "up"}, env) }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("dispatch did not start")
	}
	cancel()
	<-done
	mu.Lock()
	defer mu.Unlock()
	if len(order) != 2 || order[0] != "dispatch" {
		t.Errorf("stopped in the order %v", order)
	}
}

// A second cage up of the project, with other ports, writes nothing: not
// the first one's log, nor the configuration its parts read again. When the
// first is gone, its lock is too.
func TestUpRefusesASecondOne(t *testing.T) {
	f, _ := stubUp(t, nil, nil, nil)
	data := t.TempDir()
	t.Setenv("XDG_DATA_HOME", data)
	first, _ := writeProjectPorts(t)
	second, _ := writeProjectPorts(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	env, _, firstErr := testEnv(first)
	done := make(chan int, 1)
	go func() { done <- Main(ctx, []string{"cage", "up"}, env) }()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, ok := f.started("dispatch"); ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the parts did not start")
		}
	}
	files := func() map[string]string {
		m := map[string]string{}
		filepath.WalkDir(data, func(path string, d fs.DirEntry, err error) error {
			if err == nil && d.Type().IsRegular() {
				b, _ := os.ReadFile(path)
				m[path] = string(b)
			}
			return nil
		})
		return m
	}
	before := files()
	stopped, stop := context.WithCancel(context.Background())
	stop() // were it let in, it would end at once
	env, _, errb := testEnv(second)
	if code := Main(stopped, []string{"cage", "up"}, env); code != 1 || !strings.Contains(errb.String(), "another cage up of the project rivus is running") {
		t.Errorf("code %d, stderr %q", code, errb.String())
	}
	if after := files(); !maps.Equal(before, after) {
		t.Error("the second cage up wrote into the project's data")
	}
	// A child that outlives cage up does not hold its lock.
	child := exec.Command("sleep", "30")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { child.Process.Kill(); child.Wait() }()
	cancel()
	if code := <-done; code != 0 {
		t.Fatalf("the first: code %d, stderr %q", code, firstErr.String())
	}
	env, _, errb = testEnv(second)
	if code := Main(stopped, []string{"cage", "up"}, env); code != 0 || !strings.Contains(errb.String(), "msg=stopped") {
		t.Errorf("after the first ended: code %d, stderr %q", code, errb.String())
	}
}

// The line of a cage up's end has its pid, by which cage watch tells whose
// end it is.
func TestUpEndHasThePid(t *testing.T) {
	stubUp(t, map[string]error{"gate": errors.New("boom")}, nil, nil)
	data := t.TempDir()
	t.Setenv("XDG_DATA_HOME", data)
	env, _, _ := testEnv(writeProject(t))
	Main(context.Background(), []string{"cage", "up"}, env)
	ended, stop := context.WithCancel(context.Background())
	stop()
	Main(ended, []string{"cage", "up"}, env)
	log, err := os.ReadFile(filepath.Join(data, "cage", "projects", "rivus", "logs", "up.log"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`msg="cage up ended" component=up err="gate: boom" pid=%d`, `msg=stopped component=up pid=%d`} {
		if want = fmt.Sprintf(want, os.Getpid()); !strings.Contains(string(log), want) {
			t.Errorf("up.log has no %q:\n%s", want, log)
		}
	}
}

// The gate, review and dispatch are given one hub of GitHub's events, and
// none where the project turned them off.
func TestUpSharesTheEvents(t *testing.T) {
	for _, off := range []bool{false, true} {
		stubUp(t, nil, nil, nil)
		got := make(chan *events.Hub, 3)
		take := func(ctx context.Context, env Env, _ []string) error {
			got <- env.events
			<-ctx.Done()
			return nil
		}
		upParts.gate, upParts.review, upParts.dispatch = take, take, take
		t.Setenv("XDG_DATA_HOME", t.TempDir())
		dir := writeProject(t)
		if off {
			f, err := os.OpenFile(filepath.Join(dir, "cage.yaml"), os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			f.WriteString("\nevents: false\n")
			f.Close()
		}
		env, _, errb := testEnv(dir)
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan int, 1)
		go func() { done <- Main(ctx, []string{"cage", "up"}, env) }()
		var hubs []*events.Hub
		for range 3 {
			select {
			case h := <-got:
				hubs = append(hubs, h)
			case <-time.After(5 * time.Second):
				t.Fatalf("a part did not start: %s", errb)
			}
		}
		cancel()
		<-done
		if (hubs[0] == nil) != off || hubs[0] != hubs[1] || hubs[1] != hubs[2] {
			t.Errorf("events off %v: hubs %v", off, hubs)
		}
		if !off && hubs[0].Repo != "yagihash/rivus" {
			t.Errorf("the hub's repository is %q", hubs[0].Repo)
		}
	}
}
