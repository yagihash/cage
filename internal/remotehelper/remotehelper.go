// Package remotehelper is git-remote-cage: git calls it for pushes, and it
// replays the pushed commits through the GitHub API so that GitHub signs them
// (ADR-008, ADR-013). It is a part: it must not import harness packages (ADR-015).
//
// It is used through url."cage::https://github.com/".pushInsteadOf: fetches
// stay plain HTTPS, and only pushes come here. It supports pushing and
// deleting branches, force pushes, stacked branches and merge commits; not
// tags, root commits or submodules.
package remotehelper

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"regexp"
	"strings"
)

// Name is the executable name git looks up for "cage::" URLs.
const Name = "git-remote-cage"

// gitURL is where fetches and ls-remote go for a repository. A variable for
// tests only.
var gitURL = func(repo string) string { return "https://github.com/" + repo }

var repoURL = regexp.MustCompile(`^https://github\.com/([A-Za-z0-9-]+/[A-Za-z0-9._-]+?)(\.git)?/?$`)

// Main runs the remote helper with the arguments git passes (remote name and
// URL), or the reference-transaction hook with --hook.
func Main(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	ctx := context.Background()
	if len(args) >= 1 && args[0] == "--hook" {
		return Hook(ctx, args[1:], stdin, stderr)
	}
	if len(args) != 2 {
		fmt.Fprintf(stderr, "%s: git runs this for cage:: URLs (url.\"cage::https://github.com/\".pushInsteadOf)\n", Name)
		return 2
	}
	m := repoURL.FindStringSubmatch(args[1])
	if m == nil {
		fmt.Fprintf(stderr, "%s: %q is not a GitHub repository URL (https://github.com/OWNER/REPO)\n", Name, args[1])
		return 2
	}
	h := &helper{repo: m[1], out: stdout, errOut: stderr}
	if err := h.serve(ctx, bufio.NewReader(stdin)); err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", Name, err)
		return 1
	}
	return 0
}

type helper struct {
	repo   string
	out    io.Writer
	errOut io.Writer
	remote map[string]string // GitHub's refs, from the last list
}

func (h *helper) logf(format string, a ...any) {
	fmt.Fprintf(h.errOut, Name+": "+format+"\n", a...)
}

func (h *helper) serve(ctx context.Context, in *bufio.Reader) error {
	for {
		line, err := in.ReadString('\n')
		if err == io.EOF && line == "" {
			return nil
		}
		if err != nil && err != io.EOF {
			return err
		}
		line = strings.TrimRight(line, "\n")
		switch {
		case line == "":
			return nil
		case line == "capabilities":
			fmt.Fprint(h.out, "push\noption\n\n")
		case strings.HasPrefix(line, "option "):
			fmt.Fprint(h.out, "unsupported\n")
		case line == "list" || line == "list for-push":
			if err := h.list(ctx); err != nil {
				return err
			}
		case strings.HasPrefix(line, "push "):
			specs := []string{strings.TrimPrefix(line, "push ")}
			for {
				l, err := in.ReadString('\n')
				l = strings.TrimRight(l, "\n")
				if l == "" || err != nil {
					break
				}
				specs = append(specs, strings.TrimPrefix(l, "push "))
			}
			if err := h.push(ctx, specs); err != nil {
				return err
			}
		default:
			return fmt.Errorf("unknown command %q", line)
		}
	}
}

func (h *helper) list(ctx context.Context) error {
	out, err := git(ctx, "ls-remote", gitURL(h.repo))
	if err != nil {
		return err
	}
	h.remote = map[string]string{}
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		sha, ref, ok := strings.Cut(l, "\t")
		if !ok {
			continue
		}
		h.remote[ref] = sha
		fmt.Fprintf(h.out, "%s %s\n", sha, ref)
	}
	fmt.Fprintln(h.out)
	return nil
}

// have is what GitHub's branches point at, as far as this repository has
// those commits: the replay stops there.
func (h *helper) have(ctx context.Context) []string {
	var have []string
	for ref, sha := range h.remote {
		if !strings.HasPrefix(ref, "refs/heads/") {
			continue
		}
		if _, err := git(ctx, "cat-file", "-e", sha+"^{commit}"); err == nil {
			have = append(have, sha)
		}
	}
	return have
}

func (h *helper) push(ctx context.Context, specs []string) error {
	path, err := mapPath(ctx)
	if err != nil {
		return err
	}
	m, err := readMap(path)
	if err != nil {
		return err
	}
	r := &replayer{api: newAPI(h.repo), mapPath: path, m: m, log: h.logf}
	for _, spec := range specs {
		dst, err := h.pushOne(ctx, r, spec)
		if err != nil {
			h.logf("%v", err)
			fmt.Fprintf(h.out, "error %s %s\n", dst, oneLine(err.Error()))
			continue
		}
		fmt.Fprintf(h.out, "ok %s\n", dst)
	}
	fmt.Fprintln(h.out)
	return nil
}

func (h *helper) pushOne(ctx context.Context, r *replayer, spec string) (string, error) {
	force := strings.HasPrefix(spec, "+")
	src, dst, ok := strings.Cut(strings.TrimPrefix(spec, "+"), ":")
	if !ok || !strings.HasPrefix(dst, "refs/heads/") {
		return dst, fmt.Errorf("only branches can be pushed (got %q)", dst)
	}
	_, exists := h.remote[dst]
	if src == "" {
		if !exists {
			return dst, fmt.Errorf("%s does not exist", dst)
		}
		return dst, r.api.deleteRef(ctx, dst)
	}
	local, err := git(ctx, "rev-parse", "--verify", src+"^{commit}")
	if err != nil {
		return dst, err
	}
	local = strings.TrimSpace(local)
	nw, err := r.replay(ctx, local, h.have(ctx))
	if err != nil {
		return dst, err
	}
	if exists {
		if err := r.api.updateRef(ctx, dst, nw, force); err != nil {
			return dst, err
		}
	} else if err := r.api.createRef(ctx, dst, nw); err != nil {
		return dst, err
	}
	h.remote[dst] = nw
	if nw == local {
		return dst, nil
	}
	// The replayed commits are on GitHub only: fetch them (fetch is not
	// rewritten), then move the local branch onto them. Its tree is the same.
	if _, err := git(ctx, "fetch", "-q", gitURL(h.repo), nw); err != nil {
		return dst, err
	}
	if lref, err := git(ctx, "rev-parse", "--symbolic-full-name", src); err == nil && strings.HasPrefix(strings.TrimSpace(lref), "refs/heads/") {
		lref = strings.TrimSpace(lref)
		if _, err := git(ctx, "update-ref", "-m", Name+": replayed as verified commits", lref, nw, local); err != nil {
			return dst, err
		}
		h.logf("moved %s to %s", lref, short(nw))
	}
	return dst, nil
}

// HookScript is the reference-transaction hook to install (core.hooksPath).
// git runs it for every reference update, so it calls git-remote-cage
// only when a remote-tracking ref was committed: after a fetch or a push.
const HookScript = `#!/bin/sh
# git-remote-cage: point remote-tracking refs at replayed commits (ADR-013).
[ "$1" = committed ] || exit 0
in=$(cat)
case "$in" in *" refs/remotes/"*) ;; *) exit 0 ;; esac
printf '%s\n' "$in" | exec ` + Name + ` --hook reference-transaction committed
`

// Hook is the reference-transaction hook (ADR-013): after a push, git
// points the remote-tracking branch at the local, pre-replay commit; this
// moves it to the replayed one.
func Hook(ctx context.Context, args []string, stdin io.Reader, stderr io.Writer) int {
	if len(args) != 2 || args[0] != "reference-transaction" || args[1] != "committed" {
		return 0
	}
	path, err := mapPath(ctx)
	if err != nil {
		return 0
	}
	m, err := readMap(path)
	if err != nil || len(m) == 0 {
		return 0
	}
	type move struct{ ref, from, to string }
	var moves []move
	s := bufio.NewScanner(stdin)
	for s.Scan() {
		f := strings.Fields(s.Text())
		if len(f) != 3 || !strings.HasPrefix(f[2], "refs/remotes/") {
			continue
		}
		if to, ok := m[f[1]]; ok {
			moves = append(moves, move{f[2], f[1], to})
		}
	}
	for _, mv := range moves {
		// Moving a remote-tracking ref to a replayed SHA is not in the map,
		// so this does not loop.
		if _, err := git(ctx, "update-ref", "-m", Name+": track the replayed commit", mv.ref, mv.to, mv.from); err != nil {
			fmt.Fprintf(stderr, "%s: %v\n", Name, err)
		}
	}
	return 0
}
