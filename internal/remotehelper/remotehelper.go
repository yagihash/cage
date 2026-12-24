// Package remotehelper is git-remote-cage: git calls it for pushes, and it
// replays the pushed commits through the GitHub API so that GitHub signs them. It is a part: it must not import harness packages.
//
// It is used through url."cage::https://github.com/".pushInsteadOf: fetches
// stay plain HTTPS, and only pushes come here. It supports pushing and
// deleting branches, force pushes (with a lease too), stacked branches and merge commits; not
// tags, root commits or submodules.
package remotehelper

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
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
	leases map[string]string // what --force-with-lease expects of a ref, for the next push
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
			fmt.Fprintln(h.out, h.option(strings.TrimPrefix(line, "option ")))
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

// errStale is a branch that is no longer what --force-with-lease expects.
// git knows the exact words and says "rejected (stale info)".
var errStale = errors.New("stale info")

// option takes an option and returns the answer to git. Only cas is known:
// --force-with-lease, as "cas REF:SHA" for each ref with a lease, before the
// push. The refspec of such a push has no +.
func (h *helper) option(opt string) string {
	name, value, _ := strings.Cut(opt, " ")
	if name != "cas" {
		return "unsupported"
	}
	// git quotes a value with special characters as in C.
	if strings.HasPrefix(value, `"`) {
		v, err := strconv.Unquote(value)
		if err != nil {
			return "error cannot read the lease " + value
		}
		value = v
	}
	ref, sha, ok := strings.Cut(value, ":")
	if !ok || ref == "" || sha == "" {
		return "error cannot read the lease " + value
	}
	if h.leases == nil {
		h.leases = map[string]string{}
	}
	h.leases[ref] = sha
	return "ok"
}

// checkLease refuses the push when GitHub's ref is not at the commit the
// lease expects; all zeros expects no ref. git has compared the lease with
// the list, but the ref may have moved since: the replay takes a while.
// GitHub's REST API cannot compare and update at once, so a move right after
// this check is still overwritten.
func (h *helper) checkLease(ctx context.Context, ref, expect string) error {
	out, err := git(ctx, "ls-remote", gitURL(h.repo), ref)
	if err != nil {
		return err
	}
	now := ""
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		// The argument also matches refs that end in it.
		if sha, name, ok := strings.Cut(l, "\t"); ok && name == ref {
			now = sha
		}
	}
	if strings.Trim(expect, "0") == "" {
		expect = ""
	}
	if now != expect {
		return errStale
	}
	return nil
}

func (h *helper) list(ctx context.Context) error {
	out, err := git(ctx, "ls-remote", gitURL(h.repo))
	if err != nil {
		return err
	}
	h.remote = map[string]string{}
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		sha, ref, ok := strings.Cut(l, "\t")
		// Branches and tags only, without peeled tags (^{}): pull requests'
		// refs and the like are not refs git can push to.
		if !ok || strings.HasSuffix(ref, "^{}") || !(strings.HasPrefix(ref, "refs/heads/") || strings.HasPrefix(ref, "refs/tags/")) {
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
func (h *helper) have(ctx context.Context) ([]string, error) {
	var shas []string
	for ref, sha := range h.remote {
		if strings.HasPrefix(ref, "refs/heads/") {
			shas = append(shas, sha)
		}
	}
	if len(shas) == 0 {
		return nil, nil
	}
	out, err := gitIn(ctx, []byte(strings.Join(shas, "\n")+"\n"), "cat-file", "--batch-check=%(objectname) %(objecttype)")
	if err != nil {
		return nil, err
	}
	var have []string
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		if sha, typ, ok := strings.Cut(l, " "); ok && typ == "commit" {
			have = append(have, sha)
		}
	}
	return have, nil
}

func (h *helper) push(ctx context.Context, specs []string) error {
	path, err := mapPath(ctx)
	if err != nil {
		return err
	}
	m, err := readMap(path, h.repo)
	if err != nil {
		return err
	}
	have, err := h.have(ctx)
	if err != nil {
		return err
	}
	r := &replayer{api: newAPI(h.repo), mapPath: path, m: m, log: h.logf}
	for _, spec := range specs {
		dst, err := h.pushOne(ctx, r, spec, have)
		switch {
		case errors.Is(err, errNotFastForward):
			// The exact word: git then says "rejected (non-fast-forward)"
			// with its usual hint.
			fmt.Fprintf(h.out, "error %s non-fast-forward\n", dst)
		case errors.Is(err, errStale):
			fmt.Fprintf(h.out, "error %s stale info\n", dst)
		case err != nil:
			h.logf("%v", err)
			fmt.Fprintf(h.out, "error %s %s\n", dst, oneLine(err.Error()))
		default:
			fmt.Fprintf(h.out, "ok %s\n", dst)
		}
	}
	h.leases = nil
	fmt.Fprintln(h.out)
	return nil
}

func (h *helper) pushOne(ctx context.Context, r *replayer, spec string, have []string) (string, error) {
	force := strings.HasPrefix(spec, "+")
	src, dst, ok := strings.Cut(strings.TrimPrefix(spec, "+"), ":")
	if !ok || !strings.HasPrefix(dst, "refs/heads/") {
		return dst, fmt.Errorf("only branches can be pushed (got %q)", dst)
	}
	_, exists := h.remote[dst]
	// A + forces the push whatever the lease says, as in git itself.
	expect, leased := h.leases[dst]
	leased = leased && !force
	checkLease := func() error {
		if !leased {
			return nil
		}
		return h.checkLease(ctx, dst, expect)
	}
	// moveRef changes the ref by f, under the lease: the branch may also
	// move while f waits for the rate limit.
	moveRef := func(f func() error) error {
		if err := checkLease(); err != nil {
			return err
		}
		r.api.again = checkLease
		defer func() { r.api.again = nil }()
		return f()
	}
	if src == "" {
		if !exists {
			return dst, fmt.Errorf("%s does not exist", dst)
		}
		return dst, moveRef(func() error { return r.api.deleteRef(ctx, dst) })
	}
	local, err := git(ctx, "rev-parse", "--verify", src+"^{commit}")
	if err != nil {
		return dst, err
	}
	local = strings.TrimSpace(local)
	nw, err := r.replay(ctx, local, have)
	if err != nil {
		return dst, err
	}
	err = moveRef(func() error {
		if !exists {
			return r.api.createRef(ctx, dst, nw)
		}
		return r.api.updateRef(ctx, dst, nw, force)
	})
	if leased && errors.Is(err, errNotFastForward) {
		// Forced only where it has to be: GitHub itself refuses a fast
		// forward when the branch has moved.
		err = moveRef(func() error { return r.api.updateRef(ctx, dst, nw, true) })
	}
	if err != nil {
		return dst, err
	}
	h.remote[dst] = nw
	if nw == local {
		return dst, nil
	}
	// GitHub's branch has moved: the push succeeded whatever happens here.
	// The replayed commits are on GitHub only: fetch them (fetch is not
	// rewritten), then move the local branch onto them. Its tree is the same.
	if _, err := git(ctx, "fetch", "-q", gitURL(h.repo), nw); err != nil {
		h.logf("pushed, but could not fetch the replayed %s: %v; run git fetch, then git reset --keep %s", short(nw), err, short(nw))
		return dst, nil
	}
	if lref, err := git(ctx, "rev-parse", "--symbolic-full-name", src); err == nil && strings.HasPrefix(strings.TrimSpace(lref), "refs/heads/") {
		lref = strings.TrimSpace(lref)
		if _, err := git(ctx, "update-ref", "-m", Name+": replayed as verified commits", lref, nw, local); err != nil {
			h.logf("pushed, but could not move %s to the replayed %s: %v", lref, short(nw), err)
			return dst, nil
		}
		h.logf("moved %s to %s", lref, short(nw))
	}
	return dst, nil
}

// HookScript is the reference-transaction hook to install (core.hooksPath).
// git runs it for every reference update, so it calls git-remote-cage
// only when a remote-tracking ref was committed: after a fetch or a push.
const HookScript = `#!/bin/sh
# git-remote-cage: point remote-tracking refs at replayed commits.
[ "$1" = committed ] || exit 0
in=$(cat)
case "$in" in *" refs/remotes/"*) ;; *) exit 0 ;; esac
printf '%s\n' "$in" | exec ` + Name + ` --hook reference-transaction committed
`

// Hook is the reference-transaction hook: after a push, git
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
	type move struct{ ref, from, to string }
	var moves []move
	maps := map[string]map[string]string{} // remote name -> its repository's map
	s := bufio.NewScanner(stdin)
	for s.Scan() {
		f := strings.Fields(s.Text())
		if len(f) != 3 || !strings.HasPrefix(f[2], "refs/remotes/") {
			continue
		}
		remote, _, _ := strings.Cut(strings.TrimPrefix(f[2], "refs/remotes/"), "/")
		m, ok := maps[remote]
		if !ok {
			// Only a remote on GitHub has replayed commits, and only its own.
			// The URL as configured, before any insteadOf.
			if u, err := git(ctx, "config", "--get", "remote."+remote+".url"); err == nil {
				if r := repoURL.FindStringSubmatch(strings.TrimSpace(u)); r != nil {
					m, _ = readMap(path, r[1])
				}
			}
			maps[remote] = m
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
