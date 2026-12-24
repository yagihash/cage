package remotehelper

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"
)

// git runs git in the repository git called the helper for, and returns
// its standard output.
func git(ctx context.Context, args ...string) (string, error) {
	return gitIn(ctx, nil, args...)
}

func gitIn(ctx context.Context, stdin []byte, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(errb.String()))
	}
	return out.String(), nil
}

func gitBytes(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(errb.String()))
	}
	return out.Bytes(), nil
}

// mapFile is where replayed commits are recorded, one "old new" pair per
// line: in the common git dir, so that every worktree of the repository
// shares it.
const mapFile = "cage-replayed"

func mapPath(ctx context.Context) (string, error) {
	out, err := git(ctx, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return "", err
	}
	return filepath.Join(strings.TrimSpace(out), mapFile), nil
}

// readMap reads the commits replayed for repo. Lines are "repo old new":
// the same commit replayed for another repository (a fork) is another
// commit. A missing file is an empty map.
func readMap(path, repo string) (map[string]string, error) {
	m := map[string]string{}
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return m, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	s := bufio.NewScanner(f)
	for s.Scan() {
		if fs := strings.Fields(s.Text()); len(fs) == 3 && strings.EqualFold(fs[0], repo) {
			m[fs[1]] = fs[2]
		}
	}
	return m, s.Err()
}

func appendMap(path, repo, old, nw string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(f, "%s %s %s\n", repo, old, nw); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// replayer replays local commits on GitHub.
type replayer struct {
	api     *api
	mapPath string
	m       map[string]string // old (local) -> new (replayed)
	log     func(format string, a ...any)
	// blobsOnly is set once GitHub has not taken a tree's content as it
	// was sent: the rest of the push sends every file as a blob.
	blobsOnly bool
}

// replay replays the commits reachable from src that GitHub does not have
// (have: the SHAs GitHub's branches point at, as far as they exist here,
// besides the remote-tracking refs),
// oldest first, and returns what src became.
func (r *replayer) replay(ctx context.Context, src string, have []string) (string, error) {
	// Stop at what GitHub has: its branches, as far as they are here, and
	// every remote-tracking ref (main may have moved on GitHub since the
	// last fetch; what was fetched is still GitHub's).
	args := []string{"rev-list", "--reverse", "--topo-order", src, "--not", "--remotes"}
	args = append(args, have...)
	out, err := git(ctx, args...)
	if err != nil {
		return "", err
	}
	for _, c := range strings.Fields(out) {
		if _, done := r.m[c]; done {
			continue
		}
		nc, err := r.replayOne(ctx, c)
		if err != nil {
			return "", err
		}
		r.m[c] = nc
		if err := appendMap(r.mapPath, r.api.repo, c, nc); err != nil {
			return "", err
		}
		r.log("replayed %s as %s", short(c), short(nc))
	}
	if nw, ok := r.m[src]; ok {
		return nw, nil
	}
	return src, nil // already on GitHub
}

func (r *replayer) replayOne(ctx context.Context, c string) (string, error) {
	out, err := git(ctx, "rev-list", "--parents", "-n1", c)
	if err != nil {
		return "", err
	}
	fields := strings.Fields(out)
	parents := fields[1:]
	if len(parents) == 0 {
		return "", fmt.Errorf("%s is a root commit, which cage does not replay", short(c))
	}
	newParents := make([]string, len(parents))
	for i, p := range parents {
		newParents[i] = p
		if nw, ok := r.m[p]; ok {
			newParents[i] = nw
		}
	}
	// The tree is built on the first parent's, which GitHub has: replayed
	// trees are the same objects as the local ones.
	entries, err := r.changes(ctx, parents[0], c)
	if err != nil {
		return "", err
	}
	baseTree, err := git(ctx, "rev-parse", parents[0]+"^{tree}")
	if err != nil {
		return "", err
	}
	out, err = git(ctx, "rev-parse", c+"^{tree}")
	if err != nil {
		return "", err
	}
	want := strings.TrimSpace(out)
	tree, err := r.buildTree(ctx, strings.TrimSpace(baseTree), entries)
	var refused *apiError
	if inline := slices.ContainsFunc(entries, func(e treeEntry) bool { return e.Content != nil }); inline &&
		(err == nil && tree != want || errors.As(err, &refused) && (refused.code == 400 || refused.code == 422)) {
		// GitHub did not take some content as it was sent: refused it, or
		// wrote it otherwise. Send those files as blobs, as their bytes,
		// and build the tree again; and so for the rest of the push.
		if err != nil {
			r.log("GitHub refused the tree of %s (%v): sending its files one by one", short(c), err)
		} else {
			r.log("the tree GitHub made for %s is %s, not %s: sending its files one by one", short(c), short(tree), short(want))
		}
		r.blobsOnly = true
		for i, e := range entries {
			if e.Content == nil {
				continue
			}
			sha, err := r.blob(ctx, e.Path, []byte(*e.Content), *e.want)
			if err != nil {
				return "", err
			}
			entries[i].Content, entries[i].SHA = nil, &sha
		}
		tree, err = r.buildTree(ctx, strings.TrimSpace(baseTree), entries)
	}
	if err != nil {
		return "", err
	}
	if tree != want {
		return "", fmt.Errorf("the tree GitHub made for %s is %s, not %s", short(c), tree, want)
	}
	msg, err := message(ctx, c)
	if err != nil {
		return "", err
	}
	return r.api.createCommit(ctx, msg, tree, newParents)
}

// changes lists what c changes from parent as tree entries, uploading the
// blobs it adds or changes.
func (r *replayer) changes(ctx context.Context, parent, c string) ([]treeEntry, error) {
	raw, err := gitBytes(ctx, "diff-tree", "-r", "-z", "--no-renames", "--no-commit-id", parent, c)
	if err != nil {
		return nil, err
	}
	// -z: ":oldmode newmode oldsha newsha status\0path\0" per change.
	fields := bytes.Split(bytes.TrimSuffix(raw, []byte{0}), []byte{0})
	for i := 1; i < len(fields); i += 2 {
		if !utf8.Valid(fields[i]) {
			// JSON would turn the bytes into U+FFFD: another path. Said here,
			// before any of the commit's files is sent.
			return nil, fmt.Errorf("the path %q in %s is not UTF-8, which cage does not replay", fields[i], short(c))
		}
	}
	// Deletions first: a commit built in several requests may turn a file
	// into a directory or back, and the path must be gone before the
	// request that adds the other.
	var deletions, entries []treeEntry
	for i := 0; i+1 < len(fields); i += 2 {
		meta := strings.Fields(strings.TrimPrefix(string(fields[i]), ":"))
		path := string(fields[i+1])
		if len(meta) != 5 {
			return nil, fmt.Errorf("unexpected diff-tree line %q", fields[i])
		}
		oldMode, newMode, newSHA, status := meta[0], meta[1], meta[3], meta[4]
		if oldMode == "160000" || newMode == "160000" {
			return nil, fmt.Errorf("%s in %s is a submodule, which cage does not replay", path, short(c))
		}
		if status == "D" {
			deletions = append(deletions, treeEntry{Path: path, Mode: "100644", Type: "blob"})
			continue
		}
		content, err := gitBytes(ctx, "cat-file", "blob", newSHA)
		if err != nil {
			return nil, err
		}
		sha := newSHA
		if !r.blobsOnly && len(content) <= maxInline && utf8.Valid(content) {
			// Text goes in the tree's request: one call for many files,
			// not one for each (GitHub limits how many it takes an hour).
			text := string(content)
			size, err := jsonSize(text)
			if err != nil {
				return nil, err
			}
			if size <= maxInline {
				entries = append(entries, treeEntry{Path: path, Mode: newMode, Type: "blob", Content: &text, want: &sha, size: size})
				continue
			}
		}
		if _, err := r.blob(ctx, path, content, newSHA); err != nil {
			return nil, err
		}
		entries = append(entries, treeEntry{Path: path, Mode: newMode, Type: "blob", SHA: &sha})
	}
	return append(deletions, entries...), nil
}

// jsonSize is the length of s as a request's JSON writes it: control
// characters take six bytes each.
func jsonSize(s string) (int, error) {
	b, err := encode(s)
	return len(b), err
}

// blob creates the blob of path and checks that GitHub made it as want.
func (r *replayer) blob(ctx context.Context, path string, content []byte, want string) (string, error) {
	got, err := r.api.createBlob(ctx, content)
	if err != nil {
		return "", err
	}
	if got != want {
		return "", fmt.Errorf("the blob GitHub made for %s is %s, not %s", path, got, want)
	}
	return got, nil
}

const (
	// maxInline is the largest file whose content goes in a tree's
	// request, in the request's JSON; a larger one is sent as a blob of
	// its own.
	maxInline = 1 << 20
	// maxTreeContent and maxTreeEntries bound one tree's request; a commit
	// with more is built in steps, each on the tree of the one before.
	maxTreeContent = 8 << 20
	maxTreeEntries = 1000
)

// buildTree makes the tree of base with entries, in as few requests as the
// bounds allow. With no entries it is base: an empty commit, or a merge
// that keeps the first parent's tree.
func (r *replayer) buildTree(ctx context.Context, base string, entries []treeEntry) (string, error) {
	tree := base
	for len(entries) > 0 {
		n, size := 0, 0
		for n < len(entries) && n < maxTreeEntries {
			if e := entries[n]; e.Content != nil {
				if n > 0 && size+e.size > maxTreeContent {
					break
				}
				size += e.size
			}
			n++
		}
		var err error
		if tree, err = r.api.createTree(ctx, tree, entries[:n]); err != nil {
			return "", err
		}
		entries = entries[n:]
	}
	return tree, nil
}

// message is the commit message of c, byte for byte.
func message(ctx context.Context, c string) (string, error) {
	raw, err := gitBytes(ctx, "cat-file", "commit", c)
	if err != nil {
		return "", err
	}
	_, msg, ok := bytes.Cut(raw, []byte("\n\n"))
	if !ok {
		return "", nil
	}
	if !utf8.Valid(msg) {
		// JSON would turn the bytes into U+FFFD: the message would change.
		return "", fmt.Errorf("the message of %s is not UTF-8, which cage does not replay", short(c))
	}
	return string(msg), nil
}

func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}
