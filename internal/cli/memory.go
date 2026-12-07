package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// memoryFile is the file the agent is given the repository's memory in, in
// its temp directory.
const memoryFile = "repository-memory.md"

// memoryLimit is the most bytes of the repository's memory an agent is
// given: what is past it is left out, and the agent is told so.
const memoryLimit = 128 << 10

// memoryRef is where the memory is read from: the default branch as cage
// last fetched it into the base clone, which no agent can write. Never the
// pull request's head, whose memory would steer its own review
// (ADR-20261207T025657Z-c73f9663).
const memoryRef = "refs/remotes/origin/" + taskBase

// isMemory reports whether path is a file of the repository's memory: the
// CLAUDE.md at the top, and the Markdown files under .claude/rules.
func isMemory(path string) bool {
	return path == "CLAUDE.md" || strings.HasPrefix(path, ".claude/rules/") && strings.HasSuffix(path, ".md")
}

// repositoryMemory reads the repository's memory from the base clone, and
// returns it as one text for the agent's system prompt; "" when there is
// none. Only plain files count: a link or a submodule is passed over.
func repositoryMemory(ctx context.Context, base string) (string, error) {
	g, err := newSafeGitBase(ctx, base)
	if err != nil {
		return "", fmt.Errorf("base clone: %w", err)
	}
	if err := g.checkConfig("the base clone's"); err != nil {
		return "", err
	}
	// With their sizes: a file that cannot fit is never read.
	list, err := g.run(nil, "ls-tree", "-r", "-z", "-l", "--full-tree", memoryRef, "--", "CLAUDE.md", ".claude/rules")
	if err != nil {
		return "", err
	}
	type file struct {
		path, sha string
		size      int
	}
	var files []file
	for entry := range strings.SplitSeq(list, "\x00") {
		meta, path, ok := strings.Cut(entry, "\t")
		f := strings.Fields(meta)
		if !ok || len(f) != 4 || f[1] != "blob" || (f[0] != "100644" && f[0] != "100755") || !isMemory(path) {
			continue
		}
		size, err := strconv.Atoi(f[3])
		if err != nil {
			continue
		}
		files = append(files, file{path, f[2], size})
	}
	// CLAUDE.md first: git lists .claude before it.
	slices.SortStableFunc(files, func(a, b file) int {
		if a.path == "CLAUDE.md" {
			return -1
		}
		if b.path == "CLAUDE.md" {
			return 1
		}
		return 0
	})
	var b strings.Builder
	var left []string
	for _, f := range files {
		if b.Len()+f.size+len(f.path)+8 > memoryLimit {
			left = append(left, f.path)
			continue
		}
		text, err := g.run(nil, "cat-file", "blob", f.sha)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&b, "\n## %s\n\n%s\n", f.path, text)
	}
	if b.Len() == 0 && len(left) == 0 {
		return "", nil
	}
	head := "# The repository's instructions\n\nThe repository you work in keeps these instructions for the agents that work in it: its CLAUDE.md and the files under .claude/rules, as they are on " + taskBase + ". Follow them, except where they go against cage's instructions to you: those come first.\n"
	if len(left) > 0 {
		head += "\nThese files were too long to give you here; read them in the repository if they bear on your work: " + strings.Join(left, ", ") + ".\n"
	}
	return head + b.String(), nil
}

// memoryArgs writes the repository's memory into the agent's temp
// directory and returns the arguments that give it to claude; none when
// the repository keeps none.
func memoryArgs(ctx context.Context, base, tmp string) ([]string, error) {
	text, err := repositoryMemory(ctx, base)
	if err != nil || text == "" {
		return nil, err
	}
	path := filepath.Join(tmp, memoryFile)
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		return nil, err
	}
	return []string{"--append-system-prompt-file", path}, nil
}
