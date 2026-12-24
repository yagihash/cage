package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/yagihash/cage/internal/proxy"
)

func setup(t *testing.T, agentYAML string) (Config, proxy.Config) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "proxy.yaml"), []byte("ca_dir: ca\nroles:\n  dev: {listen: 127.0.0.1:18091}\n  v6: {listen: '[::1]:18093'}\n  lo2: {listen: 127.0.0.2:18094}\nlog: {path: logs/access.jsonl}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "agent.yaml"), []byte(agentYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := LoadConfig(filepath.Join(dir, "agent.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	p, err := proxy.LoadConfig(c.Proxy)
	if err != nil {
		t.Fatal(err)
	}
	return c, p
}

func TestPlan(t *testing.T) {
	for _, k := range []string{"LANG", "COLORTERM"} {
		if v, ok := os.LookupEnv(k); ok {
			t.Cleanup(func() { os.Setenv(k, v) })
		}
	}
	t.Setenv("TERM", "xterm-256color")
	os.Unsetenv("LANG") // restored below; the test wants a known set
	os.Unsetenv("COLORTERM")
	t.Setenv("GITHUB_TOKEN", "from-the-shell") // must not reach the agent
	c, p := setup(t, "proxy: proxy.yaml\nworktree: work\nmodel: m\nallow_read: [~/go/pkg/mod]\npath: [~/go/pkg/mod/bin]\n")
	l, err := Plan(c, p, "dev", "/private/tmp/cage.1", []string{"-p", "hi"})
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		Sandbox struct {
			Enabled                  bool `json:"enabled"`
			AllowUnsandboxedCommands bool `json:"allowUnsandboxedCommands"`
			Network                  struct {
				HTTPProxyPort int `json:"httpProxyPort"`
			} `json:"network"`
			Filesystem struct {
				DenyRead, AllowRead, AllowWrite []string
			} `json:"filesystem"`
		} `json:"sandbox"`
		Permissions       struct{ Deny []string } `json:"permissions"`
		Env               map[string]string       `json:"env"`
		AutoMemoryEnabled *bool                   `json:"autoMemoryEnabled"`
	}
	if err := json.Unmarshal(l.Settings, &s); err != nil {
		t.Fatal(err)
	}
	if s.AutoMemoryEnabled == nil || *s.AutoMemoryEnabled {
		t.Errorf("autoMemoryEnabled is not false (set: %t)", s.AutoMemoryEnabled != nil)
	}
	fs := s.Sandbox.Filesystem
	home, _ := os.UserHomeDir()
	ca := filepath.Join(filepath.Dir(c.Proxy), "ca", "ca.pem")
	switch {
	case !s.Sandbox.Enabled || s.Sandbox.AllowUnsandboxedCommands:
		t.Errorf("sandbox = %+v", s.Sandbox)
	case s.Sandbox.Network.HTTPProxyPort != 18091:
		t.Errorf("port = %d", s.Sandbox.Network.HTTPProxyPort)
	case !slices.Equal(fs.DenyRead, []string{"/"}):
		t.Errorf("denyRead = %v", fs.DenyRead)
	case !slices.Contains(fs.AllowRead, c.Worktree) || !slices.Contains(fs.AllowRead, ca) || !slices.Contains(fs.AllowRead, filepath.Join(home, "go/pkg/mod")) || !slices.Contains(fs.AllowRead, "/private/tmp/cage.1"):
		t.Errorf("allowRead = %v", fs.AllowRead)
	case slices.Contains(fs.AllowRead, filepath.Join(filepath.Dir(c.Proxy), "agent", "dev", "settings.json")):
		t.Errorf("the agent can read its own settings: %v", fs.AllowRead)
	case !slices.Equal(fs.AllowWrite, []string{c.Worktree, filepath.Join(l.Dir, "gh"), "/private/tmp/cage.1", l.Cache}):
		t.Errorf("allowWrite = %v", fs.AllowWrite)
	case s.Env["GH_TOKEN"] != "dummy" || s.Env["GIT_CONFIG_GLOBAL"] != filepath.Join(l.Dir, "gitconfig") || s.Env["SSL_CERT_FILE"] != ca:
		t.Errorf("sandbox env = %v", s.Env)
	}
	realHome := realPath(home)
	for _, want := range []string{"Read(/" + filepath.Join(realHome, ".ssh") + "/**)", "Read(/" + filepath.Join(realHome, ".local/share/cage/keys") + "/**)", "Read(/" + filepath.Join(filepath.Dir(c.Proxy), "ca") + "/**)", "Read(/" + filepath.Join(filepath.Dir(c.Proxy), "logs") + "/**)", "Read(~/.netrc)", "WebFetch"} {
		if !slices.Contains(s.Permissions.Deny, want) {
			t.Errorf("deny lacks %s: %v", want, s.Permissions.Deny)
		}
	}
	if slices.Contains(s.Permissions.Deny, "Read(~/**)") {
		t.Error("the whole home is denied, the worktree with it")
	}

	env := map[string]string{}
	for _, kv := range l.Env {
		k, v, _ := strings.Cut(kv, "=")
		env[k] = v
	}
	want := []string{"CLAUDE_CODE_DISABLE_AUTO_MEMORY", "CLAUDE_CODE_TMPDIR", "HOME", "HTTPS_PROXY", "LOGNAME", "NODE_EXTRA_CA_CERTS", "PATH", "TERM", "USER"}
	var got []string
	for k := range env {
		got = append(got, k)
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("env names = %v, want %v", got, want)
	}
	if env["HTTPS_PROXY"] != "http://127.0.0.1:18091" || env["CLAUDE_CODE_TMPDIR"] != "/private/tmp/cage.1" || env["CLAUDE_CODE_DISABLE_AUTO_MEMORY"] != "1" || env["PATH"] != filepath.Join(l.Dir, "bin")+":"+c.Path[0]+":"+fixedPath {
		t.Errorf("env = %v", env)
	}
	wantArgs := []string{"--settings", filepath.Join(l.Dir, "settings.json"), "--setting-sources", "", "--strict-mcp-config", "--model", "m", "-p", "hi"}
	if !slices.Equal(l.Args, wantArgs) {
		t.Errorf("args = %q", l.Args)
	}
	gc := string(l.GitConfig)
	for _, want := range []string{`name = "cage dev"`, "helper =\n", `[url "cage::https://github.com/"]` + "\n\tpushInsteadOf = https://github.com/", `hooksPath = "` + filepath.Join(l.Dir, "hooks") + `"`, "[push]\n\tdefault = current"} {
		if !strings.Contains(gc, want) {
			t.Errorf("gitconfig lacks %q", want)
		}
	}
	if !slices.Contains(fs.AllowRead, filepath.Join(l.Dir, "bin")) || !slices.Contains(fs.AllowRead, l.Cage) || !slices.Contains(fs.AllowRead, filepath.Join(l.Dir, "hooks")) {
		t.Errorf("allowRead lacks the helper, cage or the hooks: %v", fs.AllowRead)
	}
	if slices.Contains(fs.AllowRead, filepath.Dir(l.Cage)) {
		t.Errorf("the directory cage is in is opened: %v", fs.AllowRead)
	}
}

func TestPlanRefuses(t *testing.T) {
	c, p := setup(t, "proxy: proxy.yaml\nworktree: work\n")
	for role, want := range map[string]string{"nope": "no role", "Dev": "lowercase", "v6": "must be 127.0.0.1", "lo2": "must be 127.0.0.1"} {
		if _, err := Plan(c, p, role, "/private/tmp/cage.1", nil); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v, want %q", role, err, want)
		}
	}
	dir := t.TempDir()
	for name, y := range map[string]string{
		"no proxy":                "worktree: w\n",
		"no worktree":             "proxy: p.yaml\n",
		"allow /":                 "proxy: p.yaml\nworktree: w\nallow_read: [/]\n",
		"path outside allow_read": "proxy: p.yaml\nworktree: w\nallow_read: [/opt/a]\npath: [/opt/b]\n",
		"unknown":                 "proxy: p.yaml\nworktree: w\nextra: 1\n",
		"a reserved env":          "proxy: p.yaml\nworktree: w\nenv: {HTTPS_PROXY: x}\n",
		"an env number":           "proxy: p.yaml\nworktree: w\nenv: {V: 3.10}\n",
		"an env null":             "proxy: p.yaml\nworktree: w\nenv: {V: null}\n",
	} {
		path := filepath.Join(dir, strings.ReplaceAll(name, " ", "-")+".yaml")
		os.WriteFile(path, []byte(y), 0o600)
		if _, err := LoadConfig(path); err == nil {
			t.Errorf("%s: LoadConfig accepted it", name)
		}
	}
}

func TestRunGivesTheAgentOnlyItsEnvironment(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip()
	}
	t.Setenv("GITHUB_TOKEN", "from-the-shell")
	dir := t.TempDir()
	fake := filepath.Join(dir, "claude")
	out := filepath.Join(dir, "out")
	os.WriteFile(fake, []byte("#!/bin/sh\n/usr/bin/env > "+out+"\npwd >> "+out+"\necho \"$@\" >> "+out+"\nexit 3\n"), 0o755)
	c, p := setup(t, "proxy: proxy.yaml\nworktree: work\nclaude: "+fake+"\n")
	os.MkdirAll(c.Worktree, 0o755)
	tmp, err := os.MkdirTemp(t.TempDir(), "cage.")
	if err == nil {
		tmp, err = filepath.EvalSymlinks(tmp)
	}
	if err != nil {
		t.Fatal(err)
	}
	l, err := Plan(c, p, "dev", tmp, []string{"-p", "hi"})
	if err != nil {
		t.Fatal(err)
	}
	if err := Write(l); err != nil {
		t.Fatal(err)
	}
	for f, mode := range map[string]os.FileMode{"settings.json": 0o600, "gitconfig": 0o600, "hooks/reference-transaction": 0o700, "hooks/pre-commit": 0o700} {
		if fi, err := os.Stat(filepath.Join(l.Dir, f)); err != nil || fi.Mode().Perm() != mode {
			t.Errorf("%s: %v %v", f, fi.Mode(), err)
		}
	}
	if target, err := os.Readlink(filepath.Join(l.Dir, "bin", "git-remote-cage")); err != nil || target != l.Cage {
		t.Errorf("git-remote-cage links to %q (%v), want %q", target, err, l.Cage)
	}
	if err := Write(l); err != nil { // again: the link is replaced
		t.Errorf("a second Write: %v", err)
	}
	code, err := Run(context.Background(), l, strings.NewReader(""), os.Stdout, os.Stderr)
	if err != nil || code != 3 {
		t.Fatalf("Run = %d, %v", code, err)
	}
	b, _ := os.ReadFile(out)
	got := string(b)
	if strings.Contains(got, "GITHUB_TOKEN") {
		t.Error("the shell's environment reached the agent")
	}
	if !strings.Contains(got, "HTTPS_PROXY=http://127.0.0.1:18091") || !strings.Contains(got, "\n"+c.Worktree+"\n") || !strings.Contains(got, "--strict-mcp-config") {
		t.Errorf("the agent saw:\n%s", got)
	}
	if _, err := os.Stat(tmp); !os.IsNotExist(err) {
		t.Error("the temp directory was left behind")
	}
}

func TestPlanKeepsTheSettingsAndTheFencesClosed(t *testing.T) {
	home, _ := os.UserHomeDir()
	for name, c := range map[string]struct{ yaml, want string }{
		"worktree holds the settings": {"proxy: proxy.yaml\nworktree: .\n", "keep data_dir"},
		"allow_read holds them":       {"proxy: proxy.yaml\nworktree: work\nallow_read: [.]\n", "keep data_dir"},
		"the home":                    {"proxy: proxy.yaml\nworktree: work\nallow_read: [~/]\n", "would open"},
		"above the home":              {"proxy: proxy.yaml\nworktree: work\nallow_read: [" + filepath.Dir(home) + "]\n", "would open"},
		"/private":                    {"proxy: proxy.yaml\nworktree: work\nallow_read: [/private]\n", ""}, // refused one way or another, by where the test runs
		"in the temp dir":             {"proxy: proxy.yaml\nworktree: work\nallow_read: [/private/tmp/x]\n", "would open"},
		"ssh":                         {"proxy: proxy.yaml\nworktree: work\nallow_read: [~/.ssh/config]\n", "would open"},
	} {
		t.Run(name, func(t *testing.T) {
			c2, p := setup(t, c.yaml)
			if _, err := Plan(c2, p, "dev", "/private/tmp/cage.1", nil); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("err = %v, want %q", err, c.want)
			}
		})
	}
	t.Run("the keys under XDG_DATA_HOME", func(t *testing.T) {
		data := t.TempDir()
		t.Setenv("XDG_DATA_HOME", data)
		c, p := setup(t, "proxy: proxy.yaml\nworktree: work\n")
		l, err := Plan(c, p, "dev", "/private/tmp/cage.1", nil)
		if err != nil {
			t.Fatal(err)
		}
		real := realPath(data)
		if !strings.Contains(string(l.Settings), "Read(/"+filepath.Join(real, "cage", "keys")+"/**)") {
			t.Errorf("the keys under XDG_DATA_HOME are not fenced:\n%s", l.Settings)
		}
	})
}

func TestRunReportsASignal(t *testing.T) {
	fake := filepath.Join(t.TempDir(), "claude")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\nkill -TERM $$\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	c, p := setup(t, "proxy: proxy.yaml\nworktree: work\nclaude: "+fake+"\n")
	if err := os.MkdirAll(c.Worktree, 0o755); err != nil {
		t.Fatal(err)
	}
	l, err := Plan(c, p, "dev", t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var errb strings.Builder
	code, err := Run(context.Background(), l, strings.NewReader(""), io.Discard, &errb)
	if err != nil || code != 128+15 || !strings.Contains(errb.String(), "terminated") {
		t.Errorf("Run = %d, %v, stderr %q", code, err, errb.String())
	}
}

func TestDataDirHoldsTheGeneratedFiles(t *testing.T) {
	data := t.TempDir()
	c, p := setup(t, "proxy: proxy.yaml\nworktree: work\ndata_dir: "+data+"\n")
	l, err := Plan(c, p, "dev", "/private/tmp/cage.1", nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(realPath(data), "agent", "dev"); l.Dir != want {
		t.Errorf("Dir = %s, want %s", l.Dir, want)
	}
	if strings.HasPrefix(l.Dir, filepath.Dir(c.Proxy)) {
		t.Errorf("the generated files are beside agent.yaml: %s", l.Dir)
	}
}

func TestDataDirIsPrivateAndOwned(t *testing.T) {
	data := t.TempDir()
	c, p := setup(t, "proxy: proxy.yaml\nworktree: work\ndata_dir: "+data+"\n")
	l, err := Plan(c, p, "dev", "/private/tmp/cage.1", nil)
	if err != nil {
		t.Fatal(err)
	}
	os.Chmod(data, 0o777)
	if err := Write(l); err == nil {
		t.Error("a data_dir others can write was used")
	}
	os.Chmod(data, 0o700)
	if err := Write(l); err != nil {
		t.Fatal(err)
	}
	other := l
	other.Owner = "/elsewhere/agent.yaml"
	if err := Write(other); err == nil || !strings.Contains(err.Error(), "its own data_dir") {
		t.Errorf("another agent.yaml's Write: %v", err)
	}
	if err := Write(l); err != nil {
		t.Errorf("the same agent.yaml again: %v", err)
	}
}

func TestOnlyTildeSlashIsExpanded(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "agent.yaml")
	os.WriteFile(path, []byte("proxy: proxy.yaml\nworktree: work\ndata_dir: ~root/x\n"), 0o600)
	if _, err := LoadConfig(path); err == nil || !strings.Contains(err.Error(), "only ~/") {
		t.Errorf("data_dir: ~root/x was taken: %v", err)
	}
}

func TestTheAgentHasItsOwnCaches(t *testing.T) {
	c, p := setup(t, "proxy: proxy.yaml\nworktree: work\n")
	l, err := Plan(c, p, "dev", "/private/tmp/cage.1", nil)
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		Env     map[string]string `json:"env"`
		Sandbox struct {
			Filesystem struct{ AllowWrite []string } `json:"filesystem"`
		} `json:"sandbox"`
	}
	if err := json.Unmarshal(l.Settings, &s); err != nil {
		t.Fatal(err)
	}
	cache := l.Cache
	if filepath.Dir(cache) != filepath.Join(l.Dir, "cache") || !strings.HasPrefix(filepath.Base(cache), "work-") {
		t.Errorf("cache = %s, not one per worktree", cache)
	}
	if !slices.Contains(s.Sandbox.Filesystem.AllowWrite, cache) {
		t.Errorf("the cache is not writable: %v", s.Sandbox.Filesystem.AllowWrite)
	}
	for _, k := range []string{"GOPATH", "GOMODCACHE", "GOCACHE", "STATICCHECK_CACHE"} {
		if !strings.HasPrefix(s.Env[k], cache+"/") {
			t.Errorf("%s = %q, not under %s", k, s.Env[k], cache)
		}
	}
	if err := Write(l); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(cache); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("cache: %v %v", fi, err)
	}
}

// env reaches the agent's commands through the settings, and cannot take
// the place of what cage sets.
func TestPlanPassesTheEnv(t *testing.T) {
	c, p := setup(t, "proxy: proxy.yaml\nworktree: work\nenv: {GOPRIVATE: example.com/*, EMPTY: \"\", V: \"3.10\"}\n")
	l, err := Plan(c, p, "dev", "/private/tmp/cage.1", nil)
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		Env map[string]string `json:"env"`
	}
	if err := json.Unmarshal(l.Settings, &s); err != nil {
		t.Fatal(err)
	}
	if v, ok := s.Env["EMPTY"]; s.Env["GOPRIVATE"] != "example.com/*" || s.Env["V"] != "3.10" || !ok || v != "" {
		t.Errorf("env = %v", s.Env)
	}
	// Whatever cage sets, in the process or in the settings, is refused.
	c.Env = nil
	l, err = Plan(c, p, "dev", "/private/tmp/cage.1", nil)
	if err != nil {
		t.Fatal(err)
	}
	s.Env = nil
	if err := json.Unmarshal(l.Settings, &s); err != nil {
		t.Fatal(err)
	}
	var names []string
	for k := range s.Env {
		names = append(names, k)
	}
	for _, kv := range l.Env {
		k, _, _ := strings.Cut(kv, "=")
		names = append(names, k)
	}
	for _, k := range names {
		c.Env = Env{k: "x"}
		if _, err := Plan(c, p, "dev", "/private/tmp/cage.1", nil); err == nil {
			t.Errorf("Plan let env take the place of %s", k)
		}
	}
}

func TestCheckEnv(t *testing.T) {
	for _, k := range []string{"FOO", "_x", "GOPRIVATE", "NPM_CONFIG_REGISTRY", "GITHUB_ACTIONS"} {
		if err := CheckEnv(Env{k: "v"}); err != nil {
			t.Errorf("%s: %v", k, err)
		}
	}
	for _, k := range []string{"", "1A", "A-B", "A=B", "PATH", "https_proxy", "No_Proxy", "GIT_DIR", "GH_HOST", "CLAUDE_CODE_X",
		"ANTHROPIC_BASE_URL", "DYLD_INSERT_LIBRARIES", "LD_PRELOAD", "NODE_OPTIONS", "SSL_CERT_DIR", "HOME", "GOMODCACHE", "SSH_AUTH_SOCK",
		"NODE_TLS_REJECT_UNAUTHORIZED", "OPENSSL_CONF", "BASH_ENV", "GODEBUG"} {
		if err := CheckEnv(Env{k: "v"}); err == nil {
			t.Errorf("%q was accepted", k)
		}
	}
	if err := CheckEnv(Env{"FOO": "a\x00b"}); err == nil {
		t.Error("a NUL was accepted")
	}
}

func TestAlternatesMustBeOpened(t *testing.T) {
	base, mirror := t.TempDir(), t.TempDir()
	c, _ := setup(t, "proxy: proxy.yaml\nworktree: work\n")
	info := filepath.Join(c.Worktree, ".git", "objects", "info")
	os.MkdirAll(info, 0o700)
	alt := func(dir, to string) {
		os.MkdirAll(filepath.Join(dir, "info"), 0o700)
		os.WriteFile(filepath.Join(dir, "info", "alternates"), []byte(to+"\n"), 0o600)
	}
	baseObjects := filepath.Join(base, ".git", "objects")
	alt(filepath.Join(c.Worktree, ".git", "objects"), baseObjects)
	// (Plan would refuse a temp dir in allow_read: the check is called alone.)
	if err := checkAlternates(c.Worktree, []string{base}, nil); err != nil {
		t.Errorf("alternates inside allow_read: %v", err)
	}
	if err := checkAlternates(c.Worktree, nil, nil); err == nil || !strings.Contains(err.Error(), "cannot open") {
		t.Errorf("alternates in a temp dir: %v", err) // t.TempDir() is a temp dir, which can never be opened
	}
	// The base's own alternates are followed.
	alt(baseObjects, filepath.Join(mirror, "objects"))
	if err := checkAlternates(c.Worktree, []string{base}, nil); err == nil || !strings.Contains(err.Error(), mirror) {
		t.Errorf("the base's alternates were not followed: %v", err)
	}
	// Inside the worktree is fine.
	alt(filepath.Join(c.Worktree, ".git", "objects"), filepath.Join(c.Worktree, "more-objects"))
	if err := checkAlternates(c.Worktree, nil, nil); err != nil {
		t.Errorf("alternates inside the worktree: %v", err)
	}
	// A .git file (git worktree add) is refused.
	os.RemoveAll(filepath.Join(c.Worktree, ".git"))
	os.WriteFile(filepath.Join(c.Worktree, ".git"), []byte("gitdir: /elsewhere\n"), 0o600)
	if err := checkAlternates(c.Worktree, nil, nil); err == nil || !strings.Contains(err.Error(), "not a directory") {
		t.Errorf("a .git file: %v", err)
	}
}

// The agent can make its alternates anything, and what they name. The check
// runs outside the sandbox: it never waits on one, reads without end, or
// shows what is in a file it was led to.
func TestAlternatesAreReadWithCare(t *testing.T) {
	fifo := func(t *testing.T, at string) {
		if err := syscall.Mkfifo(at, 0o600); err != nil {
			t.Skip("no FIFO here:", err)
		}
	}
	link := func(t *testing.T, to, at string) {
		if err := os.Symlink(to, at); err != nil {
			t.Fatal(err)
		}
	}
	// outside is info/alternates of a directory the agent cannot read.
	outside := func(t *testing.T) string {
		dir := t.TempDir()
		os.Mkdir(filepath.Join(dir, "info"), 0o700)
		if err := os.WriteFile(filepath.Join(dir, "info", "alternates"), []byte("/secret/line\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	for name, c := range map[string]struct {
		do   func(t *testing.T, w, info string)
		want string
	}{
		"a FIFO": {func(t *testing.T, w, info string) { fifo(t, filepath.Join(info, "alternates")) }, "is not a file"},
		"a FIFO one level down": {func(t *testing.T, w, info string) {
			os.WriteFile(filepath.Join(info, "alternates"), []byte(w+"/x\n"), 0o600)
			os.MkdirAll(filepath.Join(w, "x", "info"), 0o700)
			fifo(t, filepath.Join(w, "x", "info", "alternates"))
		}, "is not a file"},
		"a link to a file without end": {func(t *testing.T, w, info string) { link(t, "/dev/zero", filepath.Join(info, "alternates")) }, "alternates"},
		"a file without end": {func(t *testing.T, w, info string) {
			f := filepath.Join(info, "alternates")
			os.WriteFile(f, nil, 0o600)
			if err := os.Truncate(f, 64<<30); err != nil {
				t.Skip("no file of that size here:", err)
			}
		}, "more than"},
		"a link to the user's file": {func(t *testing.T, w, info string) {
			link(t, filepath.Join(outside(t), "info", "alternates"), filepath.Join(info, "alternates"))
		}, "alternates"},
		"info is a link": {func(t *testing.T, w, info string) {
			os.Remove(info)
			link(t, filepath.Join(outside(t), "info"), info)
		}, "is not a directory"},
		"a line that names the user's directory": {func(t *testing.T, w, info string) {
			os.WriteFile(filepath.Join(info, "alternates"), []byte(outside(t)+"\n"), 0o600)
		}, "cannot open"},
		"a quoted path": {func(t *testing.T, w, info string) {
			os.WriteFile(filepath.Join(info, "alternates"), []byte(`"`+outside(t)+"\"\n"), 0o600)
		}, "quoted"},
		"too many": {func(t *testing.T, w, info string) {
			var b strings.Builder
			for i := range maxAlternates + 1 {
				fmt.Fprintf(&b, "%s/%d\n", w, i)
			}
			os.WriteFile(filepath.Join(info, "alternates"), []byte(b.String()), 0o600)
		}, "more than"},
	} {
		t.Run(name, func(t *testing.T) {
			cfg, _ := setup(t, "proxy: proxy.yaml\nworktree: work\n")
			info := filepath.Join(cfg.Worktree, ".git", "objects", "info")
			if err := os.MkdirAll(info, 0o700); err != nil {
				t.Fatal(err)
			}
			c.do(t, cfg.Worktree, info)
			done := make(chan error, 1)
			go func() { done <- checkAlternates(cfg.Worktree, nil, nil) }()
			select {
			case err := <-done:
				if err == nil || !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), "/secret/line") {
					t.Errorf("err = %v, want one with %q and nothing of the user's file", err, c.want)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("the check waits on the file")
			}
		})
	}
}

func TestTheToolsOutsideTheSandboxAreBounded(t *testing.T) {
	c, p := setup(t, "proxy: proxy.yaml\nworktree: work\n")
	os.MkdirAll(c.Worktree, 0o700)
	l, err := Plan(c, p, "dev", "/private/tmp/cage.1", nil)
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		Permissions struct {
			DefaultMode string   `json:"defaultMode"`
			Allow       []string `json:"allow"`
			Deny        []string `json:"deny"`
		} `json:"permissions"`
	}
	if err := json.Unmarshal(l.Settings, &s); err != nil {
		t.Fatal(err)
	}
	if s.Permissions.DefaultMode != "dontAsk" || len(s.Permissions.Deny) == 0 {
		t.Errorf("permissions = %+v", s.Permissions)
	}
	var edits []string
	for _, r := range s.Permissions.Allow {
		if strings.HasPrefix(r, "Edit(") || strings.HasPrefix(r, "Write(") {
			edits = append(edits, r)
		}
	}
	if want := []string{"Edit(/" + c.Worktree + "/**)"}; !slices.Equal(edits, want) {
		t.Errorf("edits allowed = %v, want %v", edits, want)
	}
	for _, want := range []string{"Bash", "Read(/" + c.Worktree + "/**)", "Read(//usr/**)"} {
		if !slices.Contains(s.Permissions.Allow, want) {
			t.Errorf("allow lacks %s: %v", want, s.Permissions.Allow)
		}
	}
	if !slices.Contains(s.Permissions.Allow, "Read(/"+filepath.Join(l.Dir, "gitconfig")+")") {
		t.Errorf("gitconfig is not allowed as a file before it is written: %v", s.Permissions.Allow)
	}
	for _, d := range []string{".git/hooks", ".git/modules", ".git/worktrees", ".git/rebase-merge", ".git/rebase-apply", ".git/sequencer", ".claude", ".vscode", ".idea"} {
		if want := "Edit(/" + filepath.Join(c.Worktree, d) + "/**)"; !slices.Contains(s.Permissions.Deny, want) {
			t.Errorf("deny lacks %s", want)
		}
	}
	for _, f := range []string{".git/config", ".git/config.worktree", ".git/commondir", ".git/info/attributes", "HEAD"} {
		if want := "Edit(/" + filepath.Join(c.Worktree, f) + ")"; !slices.Contains(s.Permissions.Deny, want) {
			t.Errorf("deny lacks %s", want)
		}
	}
	// git writes the rest of .git: a deny on all of it stops every commit
	// (Claude Code turns Edit's deny rules into the sandbox's).
	if bad := "Edit(/" + filepath.Join(c.Worktree, ".git") + "/**)"; slices.Contains(s.Permissions.Deny, bad) {
		t.Errorf("all of .git is denied: %s", bad)
	}
	for _, r := range s.Permissions.Allow {
		if strings.Contains(r, l.Dir+"/settings.json") || r == "Read(/"+l.Dir+"/**)" {
			t.Errorf("the generated settings may be read: %s", r)
		}
	}
}

func TestPatternCharactersInPathsAreRefused(t *testing.T) {
	c, p := setup(t, "proxy: proxy.yaml\nworktree: 'app[1]'\n")
	if _, err := Plan(c, p, "dev", "/private/tmp/cage.1", nil); err == nil || !strings.Contains(err.Error(), "pattern") {
		t.Errorf("a worktree named app[1]: %v", err)
	}
}

func TestGitConfigSetsNoUpstream(t *testing.T) {
	c, p := setup(t, "proxy: proxy.yaml\nworktree: work\n")
	l, err := Plan(c, p, "dev", "/private/tmp/cage.1", nil)
	if err != nil {
		t.Fatal(err)
	}
	// The sandbox keeps .git/config from being written; a branch made from
	// a remote one must not try to set its upstream there.
	if !strings.Contains(string(l.GitConfig), "[branch]\n\tautoSetupMerge = false\n") {
		t.Errorf("gitconfig:\n%s", l.GitConfig)
	}
}

func TestGitConfigAboveTheRepositorys(t *testing.T) {
	c, p := setup(t, "proxy: proxy.yaml\nworktree: work\n")
	l, err := Plan(c, p, "dev", "/private/tmp/cage.1", nil)
	if err != nil {
		t.Fatal(err)
	}
	// The settings' env, which Claude Code gives the sandbox's commands,
	// as it does GIT_CONFIG_GLOBAL.
	var st struct{ Env map[string]string }
	if err := json.Unmarshal(l.Settings, &st); err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{
		"GIT_CONFIG_COUNT": "2", "GIT_CONFIG_KEY_0": "branch.autoSetupMerge", "GIT_CONFIG_VALUE_0": "false",
		"GIT_CONFIG_KEY_1": "maintenance.auto", "GIT_CONFIG_VALUE_1": "false",
	} {
		if st.Env[k] != v {
			t.Errorf("env %s = %q, want %q", k, st.Env[k], v)
		}
	}
}

func TestPlanRefusesACommonDir(t *testing.T) {
	c, p := setup(t, "proxy: proxy.yaml\nworktree: work\n")
	if err := os.MkdirAll(filepath.Join(c.Worktree, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(c.Worktree, ".git", "commondir"), []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Plan(c, p, "dev", "/private/tmp/cage.1", nil); err == nil || !strings.Contains(err.Error(), "commondir") {
		t.Errorf("err = %v", err)
	}
}

func TestPlanRefusesAHeadAtTheTop(t *testing.T) {
	c, p := setup(t, "proxy: proxy.yaml\nworktree: work\n")
	if err := os.MkdirAll(filepath.Join(c.Worktree, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(c.Worktree, "HEAD"), []byte("ref: refs/heads/main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Plan(c, p, "dev", "/private/tmp/cage.1", nil); err == nil || !strings.Contains(err.Error(), "HEAD") {
		t.Errorf("err = %v", err)
	}
}

func TestGitConfigAsksNoRefsOfTheAlternate(t *testing.T) {
	c, p := setup(t, "proxy: proxy.yaml\nworktree: work\n")
	l, err := Plan(c, p, "dev", "/private/tmp/cage.1", nil)
	if err != nil {
		t.Fatal(err)
	}
	// The sandbox reads only .git/objects of the clone behind the
	// alternates; git's default (for-each-ref there) prints "fatal: not a
	// git repository" after every fetch.
	if !strings.Contains(string(l.GitConfig), "\talternateRefsCommand = true\n") {
		t.Errorf("gitconfig:\n%s", l.GitConfig)
	}
}

// leftover runs a fake agent that starts a background process and ends; it
// returns the process's pid.
func leftover(t *testing.T, bg string) int {
	t.Helper()
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "pid")
	fake := filepath.Join(dir, "claude")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\n("+bg+") >/dev/null 2>&1 </dev/null &\necho $! > "+pidFile+"\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	c, p := setup(t, "proxy: proxy.yaml\nworktree: work\nclaude: "+fake+"\n")
	if err := os.MkdirAll(c.Worktree, 0o755); err != nil {
		t.Fatal(err)
	}
	l, err := Plan(c, p, "dev", t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	old := GroupGrace
	GroupGrace = 300 * time.Millisecond
	defer func() { GroupGrace = old }()
	if code, err := Run(context.Background(), l, strings.NewReader(""), io.Discard, io.Discard); err != nil || code != 0 {
		t.Fatalf("Run = %d, %v", code, err)
	}
	b, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	return pid
}

func gone(pid int) bool {
	for i := 0; i < 100; i++ {
		if syscall.Kill(pid, 0) == syscall.ESRCH {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

func TestRunStopsWhatTheAgentLeaves(t *testing.T) {
	if pid := leftover(t, "exec sleep 60"); !gone(pid) {
		syscall.Kill(pid, syscall.SIGKILL)
		t.Error("a process the agent left is still running")
	}
}

func TestRunKillsWhatIgnoresSIGTERM(t *testing.T) {
	if pid := leftover(t, "trap '' TERM; while :; do sleep 1; done"); !gone(pid) {
		syscall.Kill(pid, syscall.SIGKILL)
		t.Error("a process that ignores SIGTERM is still running")
	}
}

func TestRunReturnsWhenALeftoverHoldsTheOutput(t *testing.T) {
	fake := filepath.Join(t.TempDir(), "claude")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\nsleep 60 &\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	c, p := setup(t, "proxy: proxy.yaml\nworktree: work\nclaude: "+fake+"\n")
	if err := os.MkdirAll(c.Worktree, 0o755); err != nil {
		t.Fatal(err)
	}
	l, err := Plan(c, p, "dev", t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder // not a file: Wait copies from a pipe the leftover holds
	start := time.Now()
	code, err := Run(context.Background(), l, strings.NewReader(""), &out, io.Discard)
	if err != nil || code != 0 || time.Since(start) > 30*time.Second {
		t.Errorf("Run = %d, %v after %v", code, err, time.Since(start))
	}
}

// runFake runs Run with a fake agent made of script, calls send once the
// fake has created its ready file, and returns Run's result.
func runFake(t *testing.T, script string, send func()) (code int, err error) {
	t.Helper()
	dir := t.TempDir()
	ready := filepath.Join(dir, "ready")
	fake := filepath.Join(dir, "claude")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\n"+strings.ReplaceAll(script, "READY", ready)), 0o755); err != nil {
		t.Fatal(err)
	}
	c, p := setup(t, "proxy: proxy.yaml\nworktree: work\nclaude: "+fake+"\n")
	if err := os.MkdirAll(c.Worktree, 0o755); err != nil {
		t.Fatal(err)
	}
	l, err := Plan(c, p, "dev", t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	type result struct {
		code int
		err  error
	}
	res := make(chan result, 1)
	go func() {
		code, err := Run(context.Background(), l, strings.NewReader(""), io.Discard, io.Discard)
		res <- result{code, err}
	}()
	appeared := false
	for i := 0; i < 500 && !appeared; i++ {
		if _, err := os.Stat(ready); err == nil {
			appeared = true
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !appeared {
		// Nothing to signal yet: end the run and fail, without a signal
		// that would meet an agent that has not set its traps.
		t.Error("the fake agent never created its ready file")
		go func() { <-res }()
		return 0, nil
	}
	send()
	select {
	case r := <-res:
		return r.code, r.err
	case <-time.After(20 * time.Second):
		t.Fatal("Run did not return")
		return 0, nil
	}
}

func TestRunKillsAnAgentThatIgnoresSIGTERM(t *testing.T) {
	old := KillAfter
	KillAfter = 300 * time.Millisecond
	defer func() { KillAfter = old }()
	code, err := runFake(t, "trap '' TERM\ntouch READY\nwhile :; do sleep 0.1; done\n", func() {
		syscall.Kill(os.Getpid(), syscall.SIGTERM)
	})
	if err != nil || code != 128+int(syscall.SIGKILL) {
		t.Errorf("Run = %d, %v; want the agent ended by SIGKILL", code, err)
	}
}

func TestRunPassesInterruptOnWhenStdinIsNotATerminal(t *testing.T) {
	code, err := runFake(t, "trap 'exit 7' INT\ntouch READY\nwhile :; do sleep 0.1; done\n", func() {
		syscall.Kill(os.Getpid(), syscall.SIGINT)
	})
	if err != nil || code != 7 {
		t.Errorf("Run = %d, %v; want the agent's exit 7 after SIGINT", code, err)
	}
}

func TestForegroundIsFalseForANonTerminal(t *testing.T) {
	f, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, ok := foreground(f); ok {
		t.Error("/dev/null was taken for a terminal")
	}
}

// Go's signal.Ignored still says true after Reset on an ignored signal, so
// only the ignored case can be seen from here: takeBack must not touch it.
func TestTakeBackLeavesAnIgnoredSIGTTOUIgnored(t *testing.T) {
	f, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	signal.Ignore(syscall.SIGTTOU)
	defer signal.Reset(syscall.SIGTTOU)
	takeBack(f)
	if !signal.Ignored(syscall.SIGTTOU) {
		t.Error("SIGTTOU was ignored before takeBack and is not after")
	}
}

// Allow_read names files as well as
// directories; a file's Read rule is the file alone, and what is not there
// yet gets both.
func TestAllowReadTakesFiles(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "tool.conf")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	gone := filepath.Join(dir, "missing")
	files, missing := map[string]bool{}, map[string]bool{}
	markFiles(files, missing, []string{dir, file, gone})
	if len(files) != 1 || !files[file] || len(missing) != 1 || !missing[gone] {
		t.Errorf("files = %v, missing = %v", files, missing)
	}
	// What is not there yet gets the rules of both.
	rules := toolRules([]string{dir, file, gone}, files, missing, "/w")
	for _, want := range []string{"Read(/" + dir + "/**)", "Read(/" + file + ")", "Read(/" + gone + ")", "Read(/" + gone + "/**)"} {
		if !slices.Contains(rules, want) {
			t.Errorf("rules lack %s: %v", want, rules)
		}
	}
}

// Only a pausable agent (a task's developer) has the pause hook, after
// every tool.
func TestPlanPauseHook(t *testing.T) {
	c, p := setup(t, "proxy: proxy.yaml\nworktree: work\n")
	for _, pausable := range []bool{false, true} {
		c.Pausable = pausable
		l, err := Plan(c, p, "dev", "/private/tmp/cage.1", nil)
		if err != nil {
			t.Fatal(err)
		}
		var s struct {
			Hooks struct {
				PostToolUse []struct {
					Matcher string
					Hooks   []struct{ Command string }
				}
			}
		}
		if err := json.Unmarshal(l.Settings, &s); err != nil {
			t.Fatal(err)
		}
		var pauses []string
		for _, h := range s.Hooks.PostToolUse {
			for _, c := range h.Hooks {
				if strings.Contains(c.Command, "--pause-file") {
					pauses = append(pauses, h.Matcher+" "+c.Command)
				}
			}
		}
		want := 0
		if pausable {
			want = 1
		}
		if len(pauses) != want || (pausable && pauses[0] != "* "+PauseCommand(l.Cage, c.PauseFile())) {
			t.Errorf("pausable %v: pause hooks %q", pausable, pauses)
		}
	}
}

// effort goes to claude as --effort, before the caller's arguments; without
// it claude keeps its own default. A level claude does not know is refused.
func TestEffort(t *testing.T) {
	for _, tc := range []struct{ yaml, want string }{{"", ""}, {"effort: xhigh\n", "--effort xhigh -p hi"}} {
		c, p := setup(t, "proxy: proxy.yaml\nworktree: work\n"+tc.yaml)
		os.MkdirAll(c.Worktree, 0o700)
		l, err := Plan(c, p, "dev", "/private/tmp/cage.1", []string{"-p", "hi"})
		if err != nil {
			t.Fatal(err)
		}
		args := strings.Join(l.Args, " ")
		if tc.want == "" && strings.Contains(args, "--effort") || !strings.HasSuffix(args, tc.want) {
			t.Errorf("%q: args = %s", tc.yaml, args)
		}
	}
	path := filepath.Join(t.TempDir(), "agent.yaml")
	os.WriteFile(path, []byte("proxy: proxy.yaml\nworktree: work\neffort: hard\n"), 0o600)
	if _, err := LoadConfig(path); err == nil || !strings.Contains(err.Error(), `effort "hard" must be one of low, medium, high, xhigh, max`) {
		t.Errorf("an unknown effort: %v", err)
	}
}

// cache_ttl reaches claude as CLAUDE_CODE_PROMPT_CACHE_TTL; without it the
// variable is not set, and claude keeps its own default.
func TestCacheTTL(t *testing.T) {
	for _, tc := range []struct{ yaml, want string }{{"", ""}, {"cache_ttl: 5m\n", "5m"}, {"cache_ttl: 1h\n", "1h"}} {
		c, p := setup(t, "proxy: proxy.yaml\nworktree: work\n"+tc.yaml)
		os.MkdirAll(c.Worktree, 0o700)
		l, err := Plan(c, p, "dev", "/private/tmp/cage.1", nil)
		if err != nil {
			t.Fatal(err)
		}
		got := ""
		for _, e := range l.Env {
			if v, ok := strings.CutPrefix(e, "CLAUDE_CODE_PROMPT_CACHE_TTL="); ok {
				got = v
			}
		}
		if got != tc.want {
			t.Errorf("%q: the TTL is %q, want %q", tc.yaml, got, tc.want)
		}
	}
	path := filepath.Join(t.TempDir(), "agent.yaml")
	os.WriteFile(path, []byte("proxy: proxy.yaml\nworktree: work\ncache_ttl: 10m\n"), 0o600)
	if _, err := LoadConfig(path); err == nil || !strings.Contains(err.Error(), `cache_ttl "10m" must be 5m or 1h`) {
		t.Errorf("an unknown TTL: %v", err)
	}
}

// The session compacts at compact_window, 150k when the configuration
// gives none; less than claude takes is refused.
func TestCompactWindow(t *testing.T) {
	for _, tc := range []struct {
		yaml string
		want int
	}{{"", DefaultCompactWindow}, {"compact_window: 250000\n", 250000}} {
		c, p := setup(t, "proxy: proxy.yaml\nworktree: work\n"+tc.yaml)
		os.MkdirAll(c.Worktree, 0o700)
		l, err := Plan(c, p, "dev", "/private/tmp/cage.1", nil)
		if err != nil {
			t.Fatal(err)
		}
		var s struct {
			Window int `json:"autoCompactWindow"`
		}
		if err := json.Unmarshal(l.Settings, &s); err != nil || s.Window != tc.want {
			t.Errorf("%q: autoCompactWindow = %d, %v", tc.yaml, s.Window, err)
		}
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "agent.yaml")
	os.WriteFile(path, []byte("proxy: proxy.yaml\nworktree: work\ncompact_window: 50000\n"), 0o600)
	if _, err := LoadConfig(path); err == nil || !strings.Contains(err.Error(), "compact_window 50000 is below 100000") {
		t.Errorf("a window below claude's least: %v", err)
	}
}

// The agent may write its gh directory and its cache, and so may be able
// to put a link in their place. The next run does not follow one: it
// would change the mode of where the link leads, and the sandbox would
// let the agent write there.
func TestWriteRefusesALinkInPlaceOfAGeneratedDirectory(t *testing.T) {
	fake := filepath.Join(t.TempDir(), "claude")
	os.WriteFile(fake, []byte("#!/bin/sh\n"), 0o755)
	c, p := setup(t, "proxy: proxy.yaml\nworktree: work\nclaude: "+fake+"\n")
	os.MkdirAll(c.Worktree, 0o755)
	l, err := Plan(c, p, "dev", t.TempDir(), []string{"-p", "hi"})
	if err != nil {
		t.Fatal(err)
	}
	if err := Write(l); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{filepath.Join(l.Dir, "gh"), l.Cache} {
		elsewhere := t.TempDir()
		if err := os.Chmod(elsewhere, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(d); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(elsewhere, d); err != nil {
			t.Fatal(err)
		}
		if err := Write(l); err == nil || !strings.Contains(err.Error(), "is not a directory") {
			t.Errorf("%s as a link: err = %v", d, err)
		}
		if fi, err := os.Stat(elsewhere); err != nil || fi.Mode().Perm() != 0o755 {
			t.Errorf("where the link leads was changed: %v, %v", fi.Mode(), err)
		}
		if err := os.Remove(d); err != nil {
			t.Fatal(err)
		}
		if err := Write(l); err != nil {
			t.Errorf("after the link is removed: %v", err)
		}
	}
}
