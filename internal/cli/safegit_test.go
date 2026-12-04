package cli

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// plainGit runs git as the tests' own, with neither the user's nor the
// system's config, and returns its standard output and standard error.
func plainGit(t *testing.T, stdin string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@x", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@x")
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
	return string(out)
}

// A warning git prints is not the answer: a commit-graph chain that names a
// layer which is gone makes rev-parse warn before the SHA, and the SHA alone
// comes back.
func TestSafeGitReadsOnlyStandardOutput(t *testing.T) {
	dir := t.TempDir()
	plainGit(t, "", "init", "-q", dir)
	plainGit(t, "", "-C", dir, "commit", "-q", "--allow-empty", "-m", "c")
	want := strings.TrimSpace(plainGit(t, "", "-C", dir, "rev-parse", "HEAD"))
	graphs := filepath.Join(dir, ".git", "objects", "info", "commit-graphs")
	if err := os.MkdirAll(graphs, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(graphs, "commit-graph-chain"), []byte(strings.Repeat("f", 40)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out := plainGit(t, "", "-C", dir, "rev-parse", "--verify", "HEAD^{commit}"); !strings.Contains(out, "warning") {
		t.Skipf("this git does not warn of the chain: %s", out)
	}
	g, err := newSafeGit(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	got, err := g.run(nil, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil || got != want {
		t.Errorf("got %q, %v; want %s", got, err, want)
	}
}

// cage's git does not start git's maintenance: in a base clone, it would
// rewrite the commit-graph that the tasks' clones chain onto (ADR-028).
func TestSafeGitRunsNoMaintenance(t *testing.T) {
	src := t.TempDir()
	plainGit(t, "", "init", "-q", src)
	// 150 commits in one go: maintenance writes a commit-graph from 100.
	var stream strings.Builder
	for i := 1; i <= 150; i++ {
		fmt.Fprintf(&stream, "commit refs/heads/main\nmark :%d\ncommitter t <t@x> %d +0000\ndata 1\nc\n", i, i)
		if i > 1 {
			fmt.Fprintf(&stream, "from :%d\n", i-1)
		}
	}
	plainGit(t, stream.String(), "-C", src, "fast-import", "--quiet")
	// git's own fetch, in the foreground, writes a commit-graph after it,
	// gc.auto=0 or not; where it does not, there is nothing to test.
	plain := t.TempDir()
	plainGit(t, "", "init", "-q", plain)
	plainGit(t, "", "-C", plain, "config", "gc.auto", "0")
	plainGit(t, "", "-C", plain, "-c", "maintenance.autoDetach=false", "fetch", "-q", src, "main:refs/heads/x")
	if !hasCommitGraph(plain) {
		t.Skip("this git runs no maintenance after a fetch")
	}
	dir := t.TempDir()
	plainGit(t, "", "init", "-q", dir)
	g, err := newSafeGit(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.runWith([]string{"-c", "protocol.file.allow=always", "-c", "maintenance.autoDetach=false"}, nil, "fetch", "-q", src, "main:refs/heads/x"); err != nil {
		t.Fatal(err)
	}
	if hasCommitGraph(dir) {
		t.Error("cage's fetch wrote a commit-graph")
	}
}

func hasCommitGraph(dir string) bool {
	info := filepath.Join(dir, ".git", "objects", "info")
	for _, name := range []string{"commit-graph", "commit-graphs"} {
		if _, err := os.Stat(filepath.Join(info, name)); err == nil {
			return true
		}
	}
	return false
}
