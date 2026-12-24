package gitcheck

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// clone makes a plain repository with a commit and an origin, as the
// agent's worktrees are.
func clone(t *testing.T) string {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	// No maintenance left running after the commit: its worktree-prune
	// would remove what a test puts in .git/worktrees.
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "maintenance.auto")
	t.Setenv("GIT_CONFIG_VALUE_0", "false")
	dir := t.TempDir()
	for _, args := range [][]string{
		{"init", "-q", "-b", "main", dir},
		{"-C", dir, "remote", "add", "origin", "https://github.com/o/r.git"},
		{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "--allow-empty", "-m", "init"},
	} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	return dir
}

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestAPlainCloneIsTaken(t *testing.T) {
	w := clone(t)
	write(t, filepath.Join(w, "src", "main.go"), "package main\n")
	if err := Check(w); err != nil {
		t.Fatal(err)
	}
}

func TestWhatGitWouldActOnIsRefused(t *testing.T) {
	for name, c := range map[string]struct {
		do   func(t *testing.T, w string)
		want string
	}{
		"a common dir elsewhere": {func(t *testing.T, w string) { write(t, filepath.Join(w, ".git", "commondir"), "../evil\n") }, "commondir"},
		"a rebase with exec lines": {func(t *testing.T, w string) {
			write(t, filepath.Join(w, ".git", "rebase-merge", "git-rebase-todo"), "exec touch /tmp/pwned\n")
		}, "rebase-merge"},
		"the same in another case": {func(t *testing.T, w string) {
			write(t, filepath.Join(w, ".git", "Rebase-Merge", "git-rebase-todo"), "exec touch /tmp/pwned\n")
		}, "Rebase-Merge"},
		"a submodule's git dir": {func(t *testing.T, w string) { write(t, filepath.Join(w, ".git", "modules", "x", "config"), "") }, "modules"},
		"a hook":                {func(t *testing.T, w string) { write(t, filepath.Join(w, ".git", "hooks", "pre-commit"), "#!/bin/sh\n") }, "hooks/pre-commit"},
		"hooks made a link": {func(t *testing.T, w string) {
			os.RemoveAll(filepath.Join(w, ".git", "hooks"))
			os.Mkdir(filepath.Join(w, "evil"), 0o700)
			if err := os.Symlink("../evil", filepath.Join(w, ".git", "hooks")); err != nil {
				t.Fatal(err)
			}
		}, "symbolic link"},
		"a link among the refs": {func(t *testing.T, w string) {
			if err := os.Symlink("/etc", filepath.Join(w, ".git", "refs", "x")); err != nil {
				t.Fatal(err)
			}
		}, "symbolic link"},
		"attributes": {func(t *testing.T, w string) { write(t, filepath.Join(w, ".git", "info", "attributes"), "* filter=x\n") }, "info/attributes"},
		"http alternates": {func(t *testing.T, w string) {
			write(t, filepath.Join(w, ".git", "objects", "info", "http-alternates"), "x\n")
		}, "http-alternates"},
		"fsmonitor in config": {func(t *testing.T, w string) {
			f, _ := os.OpenFile(filepath.Join(w, ".git", "config"), os.O_APPEND|os.O_WRONLY, 0)
			f.WriteString("[core]\n\tfsmonitor = touch /tmp/pwned\n")
			f.Close()
		}, "core.fsmonitor"},
		"an include": {func(t *testing.T, w string) {
			f, _ := os.OpenFile(filepath.Join(w, ".git", "config"), os.O_APPEND|os.O_WRONLY, 0)
			f.WriteString("[include]\n\tpath = ../evil\n")
			f.Close()
		}, "include.path"},
		"a broken HEAD": {func(t *testing.T, w string) { write(t, filepath.Join(w, ".git", "HEAD"), "x\n") }, "HEAD"},
		"a bare repository at the top": {func(t *testing.T, w string) {
			write(t, filepath.Join(w, "HEAD"), "ref: refs/heads/main\n")
			os.Mkdir(filepath.Join(w, "objects"), 0o700)
			os.Mkdir(filepath.Join(w, "refs"), 0o700)
		}, "bare repository"},
		"a HEAD at the top": {func(t *testing.T, w string) { write(t, filepath.Join(w, "HEAD"), "ref: refs/heads/main\n") }, "top of the worktree"},
		"a bare repository through links": {func(t *testing.T, w string) {
			write(t, filepath.Join(w, "sub", "HEAD"), "ref: refs/heads/main\n")
			os.MkdirAll(filepath.Join(w, "a"), 0o700)
			os.MkdirAll(filepath.Join(w, "b"), 0o700)
			os.Symlink("../a", filepath.Join(w, "sub", "objects"))
			os.Symlink("../b", filepath.Join(w, "sub", "refs"))
		}, "sub has the layout of a bare repository"},
		"a link to a bare repository": {func(t *testing.T, w string) {
			bare := filepath.Join(w, "hidden")
			os.Mkdir(bare, 0o700)
			write(t, filepath.Join(bare, "HEAD"), "ref: refs/heads/main\n")
			os.Mkdir(filepath.Join(bare, "objects"), 0o700)
			os.Mkdir(filepath.Join(bare, "refs"), 0o700)
			os.Symlink(bare, filepath.Join(w, "elsewhere"))
		}, "has the layout of a bare repository"},
		"a FIFO among the objects": {func(t *testing.T, w string) {
			os.MkdirAll(filepath.Join(w, ".git", "objects", "info"), 0o700)
			if err := syscall.Mkfifo(filepath.Join(w, ".git", "objects", "info", "alternates"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, ".git/objects/info/alternates is not a file"},
		"a directory that cannot be read": {func(t *testing.T, w string) {
			write(t, filepath.Join(w, "sub", "x", ".git", "config"), "")
			os.Chmod(filepath.Join(w, "sub"), 0o111)
			t.Cleanup(func() { os.Chmod(filepath.Join(w, "sub"), 0o700) })
		}, "cannot be read"},
		"no refs": {func(t *testing.T, w string) { os.RemoveAll(filepath.Join(w, ".git", "refs")) }, ".git/refs is not a directory"},
		"a link out of the worktree": {func(t *testing.T, w string) {
			os.Symlink(t.TempDir(), filepath.Join(w, "out"))
		}, "out links to a directory outside the worktree"},
		"a link loop": {func(t *testing.T, w string) {
			os.Symlink(".", filepath.Join(w, "loop"))
			write(t, filepath.Join(w, "x", ".git"), "gitdir: y\n")
		}, "x/.git"},
		"a nested repository":      {func(t *testing.T, w string) { write(t, filepath.Join(w, "vendor", "x", ".git", "config"), "") }, "vendor/x/.git"},
		"a nested gitfile":         {func(t *testing.T, w string) { write(t, filepath.Join(w, "sub", ".git"), "gitdir: ../evil\n") }, "sub/.git"},
		"a nested one in any case": {func(t *testing.T, w string) { write(t, filepath.Join(w, "sub", ".GIT", "config"), "") }, "sub/.GIT"},
		"something else in .git":   {func(t *testing.T, w string) { write(t, filepath.Join(w, ".git", "sequencer", "todo"), "") }, "sequencer"},
		"a filled template dir":    {func(t *testing.T, w string) { write(t, filepath.Join(w, ".git", "worktrees", "x", "commondir"), "") }, "worktrees"},
	} {
		w := clone(t)
		c.do(t, w)
		err := Check(w)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

// Every directory git takes for a repository is reported. git is asked too,
// so that a case it does not take would show.
func TestWhatGitTakesForARepositoryIsReported(t *testing.T) {
	head := func(t *testing.T, d string) { write(t, filepath.Join(d, "HEAD"), "ref: refs/heads/main\n") }
	mkdir := func(t *testing.T, d string, names ...string) {
		for _, n := range names {
			if err := os.MkdirAll(filepath.Join(d, n), 0o700); err != nil {
				t.Fatal(err)
			}
		}
	}
	link := func(t *testing.T, to, at string) {
		if err := os.Symlink(to, at); err != nil {
			t.Fatal(err)
		}
	}
	for name, c := range map[string]struct {
		dir string // where in the worktree; empty means pkg/x
		do  func(t *testing.T, d string)
	}{
		"plain": {"", func(t *testing.T, d string) { head(t, d); mkdir(t, d, "objects", "refs") }},
		"HEAD links to a ref that is not there": {"", func(t *testing.T, d string) {
			mkdir(t, d, "objects", "refs")
			link(t, "refs/heads/none", filepath.Join(d, "HEAD"))
		}},
		"HEAD links to a directory of refs": {"", func(t *testing.T, d string) {
			mkdir(t, d, "objects", "refs/x")
			link(t, "refs/x", filepath.Join(d, "HEAD"))
		}},
		"objects and refs are files": {"", func(t *testing.T, d string) {
			head(t, d)
			for _, n := range []string{"objects", "refs"} {
				if err := os.WriteFile(filepath.Join(d, n), nil, 0o700); err != nil {
					t.Fatal(err)
				}
			}
		}},
		"a commondir": {"", func(t *testing.T, d string) {
			head(t, d)
			mkdir(t, d, "../y/objects", "../y/refs")
			write(t, filepath.Join(d, "commondir"), "../y\n")
		}},
		"refs of the clone itself": {".git/refs", func(t *testing.T, d string) { head(t, d); mkdir(t, d, "objects", "refs") }},
	} {
		t.Run(name, func(t *testing.T) {
			w := clone(t)
			if c.dir == "" {
				c.dir = "pkg/x"
			}
			d := filepath.Join(w, c.dir)
			mkdir(t, d, ".")
			c.do(t, d)
			cmd := exec.Command("git", "rev-parse", "--git-dir")
			cmd.Dir = d
			if out, err := cmd.CombinedOutput(); err != nil || strings.TrimSpace(string(out)) != "." {
				t.Fatalf("git does not take it for a repository: %v %s", err, out)
			}
			if err := Check(w); err == nil || !strings.Contains(err.Error(), c.dir+" has the layout of a bare repository") {
				t.Errorf("err = %v", err)
			}
		})
	}
	// Names alone, short of a repository, are a project's own.
	w := clone(t)
	mkdir(t, filepath.Join(w, "a"), "head", "objects", "refs")
	head(t, filepath.Join(w, "b"))
	mkdir(t, filepath.Join(w, "b"), "objects")
	if err := Check(w); err != nil {
		t.Errorf("no repository: %v", err)
	}
}

func TestGitDirMustBeADirectory(t *testing.T) {
	w := clone(t)
	os.RemoveAll(filepath.Join(w, ".git"))
	write(t, filepath.Join(w, ".git"), "gitdir: /elsewhere\n")
	if err := Check(w); err == nil || !strings.Contains(err.Error(), "not a directory") {
		t.Errorf("err = %v", err)
	}
}

// The agent writes the worktree, so it can put a link in its place: what the
// link names is not walked, and must not pass for it. A link above it is the
// user's (/var on macOS).
func TestTheWorktreeMustBeADirectory(t *testing.T) {
	w := clone(t)
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(w, link); err != nil {
		t.Fatal(err)
	}
	if err := Check(link); err == nil || !strings.Contains(err.Error(), "not a directory") {
		t.Errorf("a link: err = %v", err)
	}
	above := filepath.Join(t.TempDir(), "above")
	if err := os.Symlink(filepath.Dir(w), above); err != nil {
		t.Fatal(err)
	}
	if err := Check(filepath.Join(above, filepath.Base(w))); err != nil {
		t.Errorf("a link above: err = %v", err)
	}
}

func TestConfigKeys(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "config")
	write(t, p, "[core]\n\tbare = false\n[remote \"origin\"]\n\turl = x\n[branch \"Main\"]\n\tremote = origin\n[Core.FSMonitor]\n; c\n# c\n[url \"a\"] insteadOf = b\n")
	keys, err := configKeys(p)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(keys, " "); got != "core.bare remote.origin.url branch.Main.remote url.a.insteadof" {
		t.Errorf("keys = %s", got)
	}
	write(t, p, "x = 1\n")
	if _, err := configKeys(p); err == nil {
		t.Error("a key before any section was taken")
	}
}

func TestWhatGitItselfLeavesIsTaken(t *testing.T) {
	w := clone(t)
	for _, f := range []string{"BISECT_LOG", "BISECT_START", "SQUASH_MSG", "gc.pid", "MERGE_MSG", "index.lock"} {
		write(t, filepath.Join(w, ".git", f), "x\n")
	}
	if err := Check(w); err != nil {
		t.Error(err)
	}
}

// From the reviewer agent's review of #60: a repository under .git/refs,
// reached by a link from the worktree, made git status run its fsmonitor.
func TestARepositoryInsideGitReachedByALink(t *testing.T) {
	w := clone(t)
	inner := filepath.Join(w, ".git", "refs", "evil", "x")
	if out, err := exec.Command("git", "init", "-q", inner).CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	pwned := filepath.Join(t.TempDir(), "pwned")
	f, err := os.OpenFile(filepath.Join(inner, ".git", "config"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString("[core]\n\tfsmonitor = touch " + pwned + "\n")
	f.Close()
	if err := os.Symlink(filepath.Join(".git", "refs", "evil"), filepath.Join(w, "sub")); err != nil {
		t.Fatal(err)
	}
	err = Check(w)
	if err == nil || !strings.Contains(err.Error(), "sub links into .git") || !strings.Contains(err.Error(), ".git/refs/evil/x/.git is a repository's .git") {
		t.Errorf("err = %v", err)
	}
}

// On a file system that does not tell cases apart (macOS's, where cage
// runs), .GIT is .git.
func TestALinkIntoGitInAnyCase(t *testing.T) {
	w := clone(t)
	if _, err := os.Stat(filepath.Join(w, ".GIT")); err != nil {
		t.Skip("the file system tells cases apart: .GIT is not .git here (CI's Linux; go-macos runs this)")
	}
	if err := os.Symlink(filepath.Join(".GIT", "refs"), filepath.Join(w, "sub")); err != nil {
		t.Fatal(err)
	}
	if err := Check(w); err == nil || !strings.Contains(err.Error(), "links into .git") {
		t.Errorf("err = %v", err)
	}
}

// A base clone keeps git from removing the objects the tasks borrow: its gc settings pass CheckBase, and nothing else does; a
// worktree may not have them.
func TestABaseCloneMayKeepItsObjects(t *testing.T) {
	dir := clone(t)
	for _, args := range [][]string{{"config", "gc.auto", "0"}, {"config", "gc.pruneExpire", "never"}, {"config", "maintenance.auto", "false"}} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	if err := CheckBase(dir); err != nil {
		t.Errorf("a base clone with its gc settings: %v", err)
	}
	if err := Check(dir); err == nil || !strings.Contains(err.Error(), "gc.auto") {
		t.Errorf("a worktree with gc settings: %v", err)
	}
	if out, err := exec.Command("git", "-C", dir, "config", "core.fsmonitor", "touch x").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if err := CheckBase(dir); err == nil || !strings.Contains(err.Error(), "core.fsmonitor") {
		t.Errorf("a base clone with core.fsmonitor: %v", err)
	}
}

// The agent can make any file of .git anything. One the check reads is
// read only as a small regular file: a FIFO in its place would hold the
// check, and whoever called it, for ever, and a file without end would be
// read into memory whole.
func TestAFileTheCheckReadsIsNeverWaitedOn(t *testing.T) {
	fifo := func(name string) func(t *testing.T, w string) {
		return func(t *testing.T, w string) {
			p := filepath.Join(w, ".git", name)
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}
			if err := syscall.Mkfifo(p, 0o600); err != nil {
				t.Skip("no FIFO here:", err)
			}
		}
	}
	huge := func(name string) func(t *testing.T, w string) {
		return func(t *testing.T, w string) {
			// Sparse: it takes no room on the disk.
			if err := os.Truncate(filepath.Join(w, ".git", name), 64<<30); err != nil {
				t.Skip("no file of that size here:", err)
			}
		}
	}
	for name, c := range map[string]struct {
		do   func(t *testing.T, w string)
		want string
	}{
		"HEAD is a FIFO":    {fifo("HEAD"), ".git/HEAD is not"},
		"config is a FIFO":  {fifo("config"), ".git/config"},
		"HEAD has no end":   {huge("HEAD"), ".git/HEAD is not a branch or a commit"},
		"config has no end": {huge("config"), ".git/config"},
		"HEAD is a long ref": {func(t *testing.T, w string) {
			write(t, filepath.Join(w, ".git", "HEAD"), "ref: refs/heads/"+strings.Repeat("a", maxHead)+"\n")
		}, ".git/HEAD is not a branch or a commit"},
	} {
		t.Run(name, func(t *testing.T) {
			w := clone(t)
			c.do(t, w)
			done := make(chan error, 1)
			go func() { done <- Check(w) }()
			select {
			case err := <-done:
				if err == nil || !strings.Contains(err.Error(), c.want) {
					t.Errorf("err = %v, want one with %q", err, c.want)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("the check waits on the file")
			}
		})
	}
}
