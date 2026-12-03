package agent

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// commitWithHook stages a file with text in a new repository whose hooks are
// the agents' pre-commit hook, commits it with PATH path, and returns
// whether the commit went in and what it said.
func commitWithHook(t *testing.T, text, path string) (bool, string) {
	t.Helper()
	gitExe, err := exec.LookPath("git")
	if err != nil {
		t.Skip("no git")
	}
	repo, hooks := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(hooks, "pre-commit"), []byte(preCommitHook), 0o700); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (string, error) {
		cmd := exec.Command(gitExe, append([]string{"-C", repo, "-c", "core.hooksPath=" + hooks}, args...)...)
		cmd.Env = []string{"PATH=" + path, "HOME=" + t.TempDir(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@x", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@x"}
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	if out, err := run("init", "-q"); err != nil {
		t.Fatal(out)
	}
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := run("add", "a.txt"); err != nil {
		t.Fatal(out)
	}
	out, err := run("commit", "-q", "-m", "x")
	return err == nil, out
}

func TestPreCommitStopsSecrets(t *testing.T) {
	gl, err := exec.LookPath("gitleaks")
	if err != nil {
		t.Skip("no gitleaks")
	}
	path := filepath.Dir(gl) + ":/usr/bin:/bin"
	if ok, out := commitWithHook(t, "hello\n", path); !ok {
		t.Errorf("a commit with no secret was stopped: %s", out)
	}
	// Made here, so that the file itself holds no token for gitleaks.
	token := "ghp_" + "1a2B3c4D5e6F7g8H9i0J1k2L3m4N5o6P7q8R"
	ok, out := commitWithHook(t, "token = \""+token+"\"\n", path)
	if ok || !strings.Contains(out, "gitleaks found a secret") {
		t.Errorf("a commit with a token: %v %s", ok, out)
	}
	if strings.Contains(out, token[4:24]) {
		t.Errorf("the secret is shown: %s", out)
	}
}

// A gitleaks that fails is not taken for a secret found.
func TestPreCommitGitleaksFails(t *testing.T) {
	gl, err := exec.LookPath("gitleaks")
	if err != nil {
		t.Skip("no gitleaks")
	}
	bin := t.TempDir()
	// A gitleaks that fails as one would on a broken .gitleaks.toml.
	os.WriteFile(filepath.Join(bin, "gitleaks"), []byte("#!/bin/sh\necho FTL unable to load gitleaks config >&2\nexit 1\n"), 0o700)
	ok, out := commitWithHook(t, "hello\n", bin+":"+filepath.Dir(gl)+":/usr/bin:/bin")
	if ok || !strings.Contains(out, "gitleaks failed") || strings.Contains(out, "found a secret") {
		t.Errorf("a failing gitleaks: %v %s", ok, out)
	}
}

// Without gitleaks, nothing is committed unscanned.
func TestPreCommitNeedsGitleaks(t *testing.T) {
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("no /bin/sh")
	}
	gitExe, err := exec.LookPath("git")
	if err != nil {
		t.Skip("no git")
	}
	// git itself, and the shell's tools, but no gitleaks.
	bin := t.TempDir()
	if err := os.Symlink(gitExe, filepath.Join(bin, "git")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat("/bin/gitleaks"); err == nil {
		t.Skip("gitleaks is in /bin")
	}
	ok, out := commitWithHook(t, "hello\n", bin+":/bin")
	if ok || !strings.Contains(out, "gitleaks (8.19 or later) is not on the agent's PATH") {
		t.Errorf("a commit without gitleaks: %v %s", ok, out)
	}
}
