package remotehelper

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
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
// shares it (ADR-013).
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
	tree := strings.TrimSpace(baseTree)
	if len(entries) > 0 { // an empty commit, or a merge that keeps the first parent's tree, reuses it
		if tree, err = r.api.createTree(ctx, tree, entries); err != nil {
			return "", err
		}
	}
	want, err := git(ctx, "rev-parse", c+"^{tree}")
	if err != nil {
		return "", err
	}
	if tree != strings.TrimSpace(want) {
		return "", fmt.Errorf("the tree GitHub made for %s is %s, not %s", short(c), tree, strings.TrimSpace(want))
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
	entries := []treeEntry{}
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
			entries = append(entries, treeEntry{Path: path, Mode: "100644", Type: "blob"})
			continue
		}
		content, err := gitBytes(ctx, "cat-file", "blob", newSHA)
		if err != nil {
			return nil, err
		}
		got, err := r.api.createBlob(ctx, content)
		if err != nil {
			return nil, err
		}
		if got != newSHA {
			return nil, fmt.Errorf("the blob GitHub made for %s is %s, not %s", path, got, newSHA)
		}
		sha := newSHA
		entries = append(entries, treeEntry{Path: path, Mode: newMode, Type: "blob", SHA: &sha})
	}
	return entries, nil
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
