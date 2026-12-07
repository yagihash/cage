package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// memoryBase puts a repository's memory on a commit of base, makes it the
// main cage fetches, and returns that commit. Its own main keeps another
// CLAUDE.md: only what cage fetched counts.
func memoryBase(t *testing.T, base string) string {
	t.Helper()
	git(t, base, "switch", "-q", "-c", "memory")
	os.MkdirAll(filepath.Join(base, ".claude", "rules", "deep"), 0o700)
	for name, text := range map[string]string{
		"CLAUDE.md":                    "Keep tests fast.\n",
		".claude/rules/size.md":        "Small pull requests.\n",
		".claude/rules/deep/keys.md":   "Never rename a key.\n",
		".claude/rules/notes.txt":      "not a rule\n",
		".claude/settings.json":        `{"hooks":{}}` + "\n",
		"docs/CLAUDE.md":               "not at the top\n",
		".claude/rules/zz-too-long.md": strings.Repeat("x", memoryLimit) + "\n",
	} {
		os.MkdirAll(filepath.Dir(filepath.Join(base, name)), 0o700)
		os.WriteFile(filepath.Join(base, name), []byte(text), 0o600)
	}
	os.Symlink("/etc/hosts", filepath.Join(base, ".claude", "rules", "link.md"))
	git(t, base, "add", ".")
	git(t, base, "commit", "-q", "-m", "memory")
	sha := git(t, base, "rev-parse", "HEAD")
	git(t, base, "switch", "-q", "main")
	os.WriteFile(filepath.Join(base, "CLAUDE.md"), []byte("the base clone's own main\n"), 0o600)
	git(t, base, "add", ".")
	git(t, base, "commit", "-q", "-m", "other")
	git(t, base, "update-ref", "refs/remotes/origin/main", sha)
	return sha
}

// The memory is the top CLAUDE.md and the Markdown under .claude/rules, of
// main as cage fetched it; nothing else, no link, and no more than the
// limit, past which the agent is told what was left out.
func TestRepositoryMemory(t *testing.T) {
	_, base, _ := taskFixture(t, fakeClaude(t))
	memoryBase(t, base)
	got, err := repositoryMemory(ctx0, base)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"## CLAUDE.md\n\nKeep tests fast.", "## .claude/rules/size.md\n\nSmall pull requests.", "## .claude/rules/deep/keys.md\n\nNever rename a key.", "too long to give you here; read them in the repository if they bear on your work: .claude/rules/zz-too-long.md."} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in:\n%.600s", want, got)
		}
	}
	if !strings.HasPrefix(got[strings.Index(got, "\n## "):], "\n## CLAUDE.md\n") {
		t.Errorf("CLAUDE.md is not first:\n%.600s", got)
	}
	for _, not := range []string{"not a rule", "hooks", "not at the top", "own main", "link.md", "/etc/hosts", "xxxx"} {
		if strings.Contains(got, not) {
			t.Errorf("%q in the memory", not)
		}
	}
	if len(got) > memoryLimit+1024 {
		t.Errorf("%d bytes", len(got))
	}
}

// A repository that keeps no memory gives the agent none.
func TestRepositoryMemoryNone(t *testing.T) {
	_, base, newMain := taskFixture(t, fakeClaude(t))
	git(t, base, "update-ref", "refs/remotes/origin/main", newMain)
	if got, err := repositoryMemory(ctx0, base); err != nil || got != "" {
		t.Errorf("%q, %v", got, err)
	}
	if args, err := memoryArgs(ctx0, base, t.TempDir()); err != nil || args != nil {
		t.Errorf("%q, %v", args, err)
	}
}

// cage agent run --task gives claude the memory in a file.
func TestAgentRunGivesTheMemory(t *testing.T) {
	out := filepath.Join(t.TempDir(), "given")
	fake := filepath.Join(t.TempDir(), "claude")
	os.WriteFile(fake, []byte("#!/bin/sh\nwhile [ $# -gt 0 ]; do\n  if [ \"$1\" = --append-system-prompt-file ]; then cat \"$2\" > "+out+"; fi\n  shift\ndone\n"), 0o755)
	dir, base, _ := taskFixture(t, fake)
	sha := memoryBase(t, base)
	old := fetchBase
	fetchBase = func(g *safeGit, _, _ string) error {
		_, err := g.run(nil, "update-ref", "refs/remotes/origin/main", sha)
		return err
	}
	t.Cleanup(func() { fetchBase = old })
	if e, code := runAgentTask(t, dir, "--task", "new"); code != 0 {
		t.Fatal(e)
	}
	got, err := os.ReadFile(out)
	if err != nil || !strings.Contains(string(got), "Small pull requests.") {
		t.Errorf("claude was given %q (%v)", got, err)
	}
}
