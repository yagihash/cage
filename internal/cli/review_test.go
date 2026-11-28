package cli

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yagihash/cage/internal/review"
)

func TestCheckOutRefusesAWorktreeThatNamesDrivers(t *testing.T) {
	elsewhere := t.TempDir()
	for key, value := range map[string]string{
		"filter.x.smudge": "touch /tmp/pwned", "diff.x.textconv": "touch /tmp/pwned", "merge.x.driver": "touch /tmp/pwned",
		"include.path": "/dev/null", "core.worktree": elsewhere, "core.alternateRefsCommand": "touch /tmp/pwned",
		"credential.https://github.com.helper": "touch /tmp/pwned", "http.proxy": "http://127.0.0.1:1", "extensions.worktreeConfig": "true",
	} {
		dir := t.TempDir()
		for _, args := range [][]string{{"init", "-q", dir}, {"-C", dir, "config", key, value}} {
			if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v %s", args, err, out)
			}
		}
		err := checkOut(context.Background(), dir, review.Target{Repo: "o/r", N: 1, Head: sha}, noToken)
		if err == nil || !(strings.Contains(err.Error(), "refused") || strings.Contains(err.Error(), "not a plain clone")) {
			t.Errorf("%s: err = %v", key, err)
		}
	}
}

// sha is a well-formed head that no repository has.
const sha = "0123456789abcdef0123456789abcdef01234567"

func TestCheckOutRefusesWhatLooksLikeAnOption(t *testing.T) {
	dir := t.TempDir()
	for _, tg := range []review.Target{
		{Repo: "o/r", N: 1, Head: "--upload-pack=touch /tmp/pwned"},
		{Repo: "o/r", N: 1, Head: "abc"},
		{Repo: "-o/r", N: 1, Head: sha},
		{Repo: "o/r", N: 0, Head: sha},
	} {
		if err := checkOut(context.Background(), dir, tg, noToken); err == nil || !strings.Contains(err.Error(), "not a pull request") {
			t.Errorf("%v: err = %v", tg, err)
		}
	}
}

func noToken(context.Context, string) (string, error) { return "", errors.New("not wanted") }

func TestCheckOutReadsTheWorktreesOwnConfig(t *testing.T) {
	dir := t.TempDir()
	for _, args := range [][]string{
		{"init", "-q", dir},
		{"-C", dir, "config", "extensions.worktreeConfig", "true"},
	} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	// config.worktree only: the local config itself looks plain but for the extension.
	if err := os.WriteFile(filepath.Join(dir, ".git", "config.worktree"), []byte("[filter \"x\"]\n\tsmudge = touch /tmp/pwned\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := checkOut(context.Background(), dir, review.Target{Repo: "o/r", N: 1, Head: sha}, noToken)
	if err == nil || !(strings.Contains(err.Error(), "refused") || strings.Contains(err.Error(), "not a plain clone")) {
		t.Errorf("err = %v", err)
	}
}

func TestAPlainCloneIsTaken(t *testing.T) {
	dir := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", dir).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	exec.Command("git", "-C", dir, "remote", "add", "origin", "https://github.com/o/r.git").Run()
	// It gets past the config check and stops at the token.
	err := checkOut(context.Background(), dir, review.Target{Repo: "o/r", N: 1, Head: sha}, noToken)
	if err == nil || !strings.Contains(err.Error(), "not wanted") {
		t.Errorf("err = %v", err)
	}
}

func TestPlainScopes(t *testing.T) {
	if err := plainScopes("command\tcore.fsmonitor\nlocal\tcore.bare\nlocal\tremote.origin.url\n"); err != nil {
		t.Errorf("a plain clone: %v", err)
	}
	for _, list := range []string{"worktree\tfilter.x.smudge\n", "local\tcore.worktree\n", "local\tinclude.path\n"} {
		if err := plainScopes(list); err == nil || !strings.Contains(err.Error(), "refused") {
			t.Errorf("%q: err = %v", list, err)
		}
	}
}
