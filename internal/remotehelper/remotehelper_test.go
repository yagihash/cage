package remotehelper

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yagihash/cage/internal/testenv"
)

// The test binary doubles as git-remote-cage: git runs it through a
// symlink, and the fake GitHub's address comes in the environment (only
// here, never in the real binary).
func TestMain(m *testing.M) {
	if filepath.Base(os.Args[0]) == Name {
		apiBase = os.Getenv("CAGE_TEST_API")
		bare := os.Getenv("CAGE_TEST_BARE")
		gitURL = func(string) string { return bare }
		minRateWait = time.Millisecond
		os.Exit(Main(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
	}
	os.Exit(m.Run())
}

// fakeGitHub is GitHub's Git Data API over a bare repository, made with
// git's own plumbing, so the SHAs come out as GitHub's would (minus the
// signature).
type fakeGitHub struct {
	t    *testing.T
	bare string
	mu   sync.Mutex
	// commits records the bodies of POST /git/commits, to check that no
	// author is given.
	commits []map[string]any
	// calls counts the requests by method and path.
	calls map[string]int
	// mangle makes the fake write a tree entry's content changed, as a
	// GitHub that did not keep the bytes would.
	mangle bool
	// refuseNUL refuses a tree whose content holds a NUL, as a GitHub that
	// does not take it would.
	refuseNUL bool
	// failing answers that many tree requests with 502.
	failing int
	// limited refuses that many requests for the secondary rate limit
	// before serving any.
	limited int
	// onCommit is called once, when a commit is made: the push is under way.
	onCommit func()
	// onUpdate is called before a branch is updated; true refuses the
	// request for the rate limit.
	onUpdate func(force bool) bool
}

func (f *fakeGitHub) git(stdin string, env []string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"--git-dir", f.bare}, args...)...)
	cmd.Env = append(os.Environ(), env...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		err = fmt.Errorf("%v: %s", err, out)
	}
	return strings.TrimSpace(string(out)), err
}

// set changes the fake while it may be serving.
func (f *fakeGitHub) set(change func(*fakeGitHub)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change(f)
}

// count is how many requests came by method and path.
func (f *fakeGitHub) count(call string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[call]
}

func (f *fakeGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	path := strings.TrimPrefix(r.URL.Path, "/repos/o/r")
	if f.calls == nil {
		f.calls = map[string]int{}
	}
	if f.limited > 0 {
		f.limited--
		w.Header().Set("Retry-After", "0")
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, `{"message":"You have exceeded a secondary rate limit"}`)
		return
	}
	f.calls[r.Method+" "+path]++
	if f.failing > 0 && path == "/git/trees" {
		f.failing--
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	var in map[string]any
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&in)
	}
	reply := func(code int, sha string, err error) {
		if err != nil {
			w.WriteHeader(http.StatusUnprocessableEntity)
			fmt.Fprintf(w, `{"message":%q}`, err.Error())
			return
		}
		w.WriteHeader(code)
		fmt.Fprintf(w, `{"sha":%q}`, sha)
	}
	switch {
	case r.Method == "POST" && path == "/git/blobs":
		b, _ := base64.StdEncoding.DecodeString(in["content"].(string))
		cmd := exec.Command("git", "--git-dir", f.bare, "hash-object", "-w", "--stdin")
		cmd.Stdin = strings.NewReader(string(b))
		out, err := cmd.Output()
		reply(201, strings.TrimSpace(string(out)), err)
	case r.Method == "POST" && path == "/git/trees":
		index := filepath.Join(f.t.TempDir(), "index")
		env := []string{"GIT_INDEX_FILE=" + index}
		if _, err := f.git("", env, "read-tree", in["base_tree"].(string)); err != nil {
			reply(0, "", err)
			return
		}
		// --index-info works without a worktree; mode 0 removes a path.
		var info strings.Builder
		for _, e := range in["tree"].([]any) {
			e := e.(map[string]any)
			if c, ok := e["content"].(string); ok {
				if f.refuseNUL && strings.ContainsRune(c, 0) {
					reply(0, "", fmt.Errorf("content is not valid"))
					return
				}
				if f.mangle {
					c += "!"
				}
				cmd := exec.Command("git", "--git-dir", f.bare, "hash-object", "-w", "--stdin")
				cmd.Stdin = strings.NewReader(c)
				out, err := cmd.Output()
				if err != nil {
					reply(0, "", err)
					return
				}
				fmt.Fprintf(&info, "%s %s\t%s\n", e["mode"], strings.TrimSpace(string(out)), e["path"])
			} else if e["sha"] == nil {
				fmt.Fprintf(&info, "0 %s\t%s\n", strings.Repeat("0", 40), e["path"])
			} else {
				fmt.Fprintf(&info, "%s %s\t%s\n", e["mode"], e["sha"], e["path"])
			}
		}
		if _, err := f.git(info.String(), env, "update-index", "--index-info"); err != nil {
			reply(0, "", err)
			return
		}
		sha, err := f.git("", env, "write-tree")
		reply(201, sha, err)
	case r.Method == "POST" && path == "/git/commits":
		f.commits = append(f.commits, in)
		if f.onCommit != nil {
			f.onCommit()
			f.onCommit = nil
		}
		args := []string{"commit-tree", in["tree"].(string)}
		for _, p := range in["parents"].([]any) {
			args = append(args, "-p", p.(string))
		}
		args = append(args, "-F", "-")
		sha, err := f.git(in["message"].(string), []string{"GIT_AUTHOR_NAME=bot[bot]", "GIT_AUTHOR_EMAIL=bot@x", "GIT_COMMITTER_NAME=GitHub", "GIT_COMMITTER_EMAIL=noreply@github.com"}, args...)
		reply(201, sha, err)
	case r.Method == "POST" && path == "/git/refs":
		if _, err := f.git("", nil, "rev-parse", "--verify", in["ref"].(string)); err == nil {
			reply(0, "", fmt.Errorf("Reference already exists"))
			return
		}
		_, err := f.git("", nil, "update-ref", in["ref"].(string), in["sha"].(string))
		reply(201, in["sha"].(string), err)
	case r.Method == "PATCH" && strings.HasPrefix(path, "/git/refs/"):
		ref := strings.TrimPrefix(path, "/git/")
		sha := in["sha"].(string)
		force, _ := in["force"].(bool)
		if f.onUpdate != nil && f.onUpdate(force) {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"message":"You have exceeded a secondary rate limit"}`)
			return
		}
		if !force {
			if _, err := f.git("", nil, "merge-base", "--is-ancestor", ref, sha); err != nil {
				reply(0, "", fmt.Errorf("Update is not a fast forward"))
				return
			}
		}
		_, err := f.git("", nil, "update-ref", ref, sha)
		reply(200, sha, err)
	case r.Method == "DELETE" && strings.HasPrefix(path, "/git/refs/"):
		_, err := f.git("", nil, "update-ref", "-d", strings.TrimPrefix(path, "/git/"))
		if err != nil {
			reply(0, "", err)
			return
		}
		w.WriteHeader(204)
	default:
		http.NotFound(w, r)
	}
}

type fixture struct {
	t    *testing.T
	fake *fakeGitHub
	work string
	env  []string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	testenv.NeedsPorts(t)
	dir := t.TempDir()
	bare := filepath.Join(dir, "origin.git")
	run(t, dir, nil, "git", "init", "-q", "--bare", "-b", "main", bare)
	seed := filepath.Join(dir, "seed")
	run(t, dir, nil, "git", "init", "-q", "-b", "main", seed)
	os.WriteFile(filepath.Join(seed, "README"), []byte("hello\n"), 0o644)
	run(t, seed, nil, "git", "add", "-A")
	run(t, seed, []string{"GIT_AUTHOR_NAME=u", "GIT_AUTHOR_EMAIL=u@x", "GIT_COMMITTER_NAME=u", "GIT_COMMITTER_EMAIL=u@x"}, "git", "commit", "-q", "-m", "first")
	run(t, seed, nil, "git", "push", "-q", bare, "main")

	fake := &fakeGitHub{t: t, bare: bare}
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)

	// git finds git-remote-cage in PATH: the test binary, by that name.
	bin := filepath.Join(dir, "bin")
	os.Mkdir(bin, 0o755)
	exe, _ := os.Executable()
	os.Symlink(exe, filepath.Join(bin, Name))
	hooks := filepath.Join(dir, "hooks")
	os.Mkdir(hooks, 0o755)
	os.WriteFile(filepath.Join(hooks, "reference-transaction"), []byte(HookScript), 0o755)
	gitconfig := filepath.Join(dir, "gitconfig")
	os.WriteFile(gitconfig, []byte(fmt.Sprintf(`[user]
	name = agent
	email = agent@x
[core]
	hooksPath = %s
[url "cage::https://github.com/"]
	pushInsteadOf = https://github.com/
[url "%s"]
	insteadOf = https://github.com/o/r
`, hooks, bare)), 0o644)
	env := []string{
		"PATH=" + bin + ":" + os.Getenv("PATH"),
		"GIT_CONFIG_GLOBAL=" + gitconfig, "GIT_CONFIG_NOSYSTEM=1",
		"CAGE_TEST_API=" + srv.URL, "CAGE_TEST_BARE=" + bare,
	}
	work := filepath.Join(dir, "work")
	run(t, dir, env, "git", "clone", "-q", "https://github.com/o/r", work)
	return &fixture{t: t, fake: fake, work: work, env: env}
}

func run(t *testing.T, dir string, env []string, name string, args ...string) string {
	t.Helper()
	out, err := tryRun(dir, env, name, args...)
	if err != nil {
		t.Fatalf("%s %s: %v\n%s", name, strings.Join(args, " "), err, out)
	}
	return out
}

func tryRun(dir string, env []string, name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func (f *fixture) git(args ...string) string {
	f.t.Helper()
	return run(f.t, f.work, f.env, "git", args...)
}

func (f *fixture) write(path, content string, mode os.FileMode) {
	f.t.Helper()
	p := filepath.Join(f.work, path)
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(content), mode); err != nil {
		f.t.Fatal(err)
	}
	os.Chmod(p, mode)
}

func (f *fixture) commit(msg string) string {
	f.t.Helper()
	f.git("add", "-A")
	f.git("commit", "-q", "-m", msg)
	return f.git("rev-parse", "HEAD")
}

func (f *fixture) remote(ref string) string {
	out, _ := f.fake.git("", nil, "rev-parse", "--verify", "-q", ref)
	return out
}

// inSync checks that the local branch, GitHub's and the tracking branch
// are the same commit, and that it is a replayed one (made by the bot).
func (f *fixture) inSync(branch string) string {
	f.t.Helper()
	local := f.git("rev-parse", branch)
	remote := f.remote("refs/heads/" + branch)
	tracking := f.git("rev-parse", "origin/"+branch)
	if local != remote || local != tracking {
		f.t.Errorf("%s: local %s, GitHub %s, tracking %s", branch, local, remote, tracking)
	}
	if author := f.git("log", "-1", "--format=%an", local); author != "bot[bot]" {
		f.t.Errorf("%s: the head commit is by %q, not replayed", branch, author)
	}
	return local
}

func TestPushReplaysCommits(t *testing.T) {
	f := newFixture(t)
	f.git("switch", "-q", "-c", "feat")
	f.write("a.txt", "one\n", 0o644)
	f.commit("add a")
	f.write("dir/b.txt", "two\n", 0o644)
	before := f.commit("add b\n\nwith a body\n")
	f.git("push", "-q", "-u", "origin", "feat")
	head := f.inSync("feat")
	if head == before {
		t.Fatal("the commit was pushed as it was")
	}
	if got := f.git("log", "-1", "--format=%B", head); got != "add b\n\nwith a body" {
		t.Errorf("message = %q", got)
	}
	if f.git("rev-parse", head+"^{tree}") != f.git("rev-parse", before+"^{tree}") {
		t.Error("the tree changed")
	}
	if n := f.git("rev-list", "--count", "origin/main..feat"); n != "2" {
		t.Errorf("%s commits on the branch, want 2", n)
	}
	for _, c := range f.fake.commits {
		if _, ok := c["author"]; ok {
			t.Errorf("a commit was made with an author: %v", c)
		}
	}
	if s := f.git("status", "--porcelain"); s != "" {
		t.Errorf("the worktree is not clean:\n%s", s)
	}

	// Modify, delete, executable, symlink.
	f.write("a.txt", "changed\n", 0o644)
	os.Remove(filepath.Join(f.work, "dir/b.txt"))
	f.write("run.sh", "#!/bin/sh\necho hi\n", 0o755)
	os.Symlink("a.txt", filepath.Join(f.work, "link"))
	local := f.commit("modify, delete, exec, symlink")
	f.git("push", "-q")
	head = f.inSync("feat")
	if f.git("rev-parse", head+"^{tree}") != f.git("rev-parse", local+"^{tree}") {
		t.Error("modes, deletions or symlinks were lost")
	}

	// Amend and force push.
	f.write("a.txt", "amended\n", 0o644)
	f.git("add", "-A")
	f.git("commit", "-q", "--amend", "-m", "amended")
	f.git("push", "-q", "--force")
	f.inSync("feat")
}

func TestStackedBranchesAreNotReplayedTwice(t *testing.T) {
	f := newFixture(t)
	f.git("switch", "-q", "-c", "parent")
	f.write("p.txt", "p\n", 0o644)
	f.commit("parent")
	f.git("switch", "-q", "-c", "child")
	f.write("c.txt", "c\n", 0o644)
	f.commit("child")
	f.git("switch", "-q", "parent")
	f.git("push", "-q", "-u", "origin", "parent")
	parent := f.inSync("parent")
	n := len(f.fake.commits)
	f.git("switch", "-q", "child")
	f.git("push", "-q", "-u", "origin", "child")
	f.inSync("child")
	if len(f.fake.commits) != n+1 {
		t.Errorf("%d commits made for the child, want 1 (the parent is already replayed)", len(f.fake.commits)-n)
	}
	if got := f.remote("refs/heads/child^"); got != parent {
		t.Errorf("the child sits on %s, not the replayed parent %s", got, parent)
	}
}

func TestMergeCommits(t *testing.T) {
	f := newFixture(t)
	f.git("switch", "-q", "-c", "feat")
	f.write("f.txt", "f\n", 0o644)
	f.commit("feature")
	f.git("push", "-q", "-u", "origin", "feat")
	// main moves on GitHub; the branch merges it.
	f.git("switch", "-q", "main")
	f.write("m.txt", "m\n", 0o644)
	f.commit("main moves")
	f.git("push", "-q", "origin", "main")
	f.git("switch", "-q", "feat")
	f.git("pull", "-q", "--no-rebase", "--no-edit", "origin", "main")
	f.git("push", "-q")
	head := f.inSync("feat")
	if parents := strings.Fields(f.git("rev-list", "--parents", "-n1", head)); len(parents) != 3 {
		t.Errorf("the merge has parents %v", parents[1:])
	}
}

func TestPushRefusals(t *testing.T) {
	f := newFixture(t)
	f.git("switch", "-q", "-c", "feat")
	f.write("a.txt", "a\n", 0o644)
	f.commit("a")
	f.git("push", "-q", "-u", "origin", "feat")
	f.inSync("feat")

	// A rewrite without --force is refused, and nothing moves.
	f.git("reset", "-q", "--hard", "HEAD^")
	f.write("b.txt", "b\n", 0o644)
	f.commit("b")
	before := f.remote("refs/heads/feat")
	if out, err := tryRun(f.work, f.env, "git", "push"); err == nil {
		t.Errorf("a non-fast-forward push was accepted:\n%s", out)
	}
	if f.remote("refs/heads/feat") != before {
		t.Error("GitHub's branch moved")
	}

	// Tags are not pushed.
	f.git("tag", "v1")
	if out, err := tryRun(f.work, f.env, "git", "push", "origin", "v1"); err == nil || !strings.Contains(out, "only branches") {
		t.Errorf("a tag push: %v\n%s", err, out)
	}

	// Branches can be deleted.
	f.git("push", "-q", "origin", "--delete", "feat")
	if f.remote("refs/heads/feat") != "" {
		t.Error("the branch is still on GitHub")
	}
}

func TestPushAfterMainMovedOnGitHub(t *testing.T) {
	f := newFixture(t)
	base := f.git("rev-parse", "HEAD")
	// Someone else moves main on GitHub; this clone has not fetched it.
	other := filepath.Join(f.t.TempDir(), "other")
	run(t, "", f.env, "git", "clone", "-q", "https://github.com/o/r", other)
	os.WriteFile(filepath.Join(other, "x.txt"), []byte("x\n"), 0o644)
	run(t, other, f.env, "git", "add", "-A")
	run(t, other, f.env, "git", "commit", "-q", "-m", "elsewhere")
	run(t, other, f.env, "git", "push", "-q", "origin", "main")
	n := len(f.fake.commits)

	f.git("switch", "-q", "-c", "feat")
	f.write("a.txt", "a\n", 0o644)
	f.commit("a")
	f.git("push", "-q", "origin", "feat")
	f.inSync("feat")
	if got := len(f.fake.commits) - n; got != 1 {
		t.Errorf("%d commits replayed, want 1: main's history was replayed too", got)
	}
	if parent := f.remote("refs/heads/feat^"); parent != base {
		t.Errorf("the branch sits on %s, not on %s", parent, base)
	}
}

func TestEmptyCommitsAndMerges(t *testing.T) {
	f := newFixture(t)
	f.git("switch", "-q", "-c", "feat")
	f.git("commit", "-q", "--allow-empty", "-m", "empty")
	f.git("merge", "-q", "-s", "ours", "--no-edit", "--allow-unrelated-histories", "main")
	f.git("push", "-q", "origin", "feat")
	f.inSync("feat")
}

func TestNonFastForwardIsReportedAsSuch(t *testing.T) {
	f := newFixture(t)
	f.git("switch", "-q", "-c", "feat")
	f.write("a.txt", "a\n", 0o644)
	f.commit("a")
	f.git("push", "-q", "origin", "feat")
	f.git("reset", "-q", "--hard", "main")
	f.write("b.txt", "b\n", 0o644)
	f.commit("b")
	out, err := tryRun(f.work, f.env, "git", "push", "origin", "feat")
	if err == nil || !strings.Contains(out, "non-fast-forward") || !strings.Contains(out, "rejected") {
		t.Errorf("git push: %v\n%s", err, out)
	}
}

func TestTheMapIsPerRepository(t *testing.T) {
	path := filepath.Join(t.TempDir(), mapFile)
	appendMap(path, "o/r", "a", "b")
	appendMap(path, "me/r", "a", "c")
	m, err := readMap(path, "O/R")
	if err != nil || len(m) != 1 || m["a"] != "b" {
		t.Errorf("map for o/r = %v, %v", m, err)
	}
}

// Text files go in the tree's request: a push of many files makes few
// requests, and a file that is not UTF-8 is sent as a blob of its own.
func TestPushSendsTextInTheTree(t *testing.T) {
	f := newFixture(t)
	f.git("switch", "-q", "-c", "feat")
	f.write("x/a", "in a directory\n", 0o644)
	f.commit("x is a directory")
	f.git("push", "-q", "-u", "origin", "feat")
	os.RemoveAll(filepath.Join(f.work, "x"))
	f.write("x", "now a file\n", 0o644)
	for i := range 1500 {
		f.write(fmt.Sprintf("fixtures/%04d.jsonl", i), fmt.Sprintf("{\"n\": %d}\r\n<&>\x00\n", i), 0o644)
	}
	f.write("bin.dat", "\xff\xfe\x00binary", 0o644)
	os.Symlink("fixtures/0001.jsonl", filepath.Join(f.work, "link"))
	local := f.commit("many files")
	f.git("push", "-q", "-u", "origin", "feat")
	head := f.inSync("feat")
	if f.git("rev-parse", head+"^{tree}") != f.git("rev-parse", local+"^{tree}") {
		t.Error("the tree changed")
	}
	if n := f.fake.count("POST /git/blobs"); n != 1 {
		t.Errorf("%d blobs were sent on their own, want 1 (the binary file)", n)
	}
	if n := f.fake.count("POST /git/trees"); n != 3 {
		t.Errorf("%d tree requests, want 3 (1 for x/a, then 1503 entries, %d a request)", n, maxTreeEntries)
	}
}

// The bounds on a tree's request count its content as it is sent: < > & are
// one byte each, not six.
func TestATreesContentIsSentAsLongAsItIsCounted(t *testing.T) {
	text := strings.Repeat("<&>", 1000)
	size, err := jsonSize(text)
	if err != nil {
		t.Fatal(err)
	}
	b, err := encode(map[string]any{"tree": []treeEntry{{Path: "a", Mode: "100644", Type: "blob", Content: &text}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(b) > size+200 {
		t.Errorf("the request has %d bytes for content counted as %d", len(b), size)
	}
}

// JSON cannot hold a path that is not UTF-8: the push says so before it
// sends any of the commit's files.
func TestAPathThatIsNotUTF8IsRefused(t *testing.T) {
	f := newFixture(t)
	f.git("switch", "-q", "-c", "feat")
	f.write("bin.dat", "\xff\x00", 0o644) // would be a blob of its own
	f.git("add", "-A")
	// By the index alone: macOS makes no file of such a name.
	f.git("update-index", "--add", "--cacheinfo", "100644,"+f.git("rev-parse", "HEAD:README")+",caf\xe9.txt")
	f.git("commit", "-q", "-m", "latin1")
	out, err := tryRun(f.work, f.env, "git", "push", "-u", "origin", "feat")
	if err == nil || !strings.Contains(out, "is not UTF-8") || !strings.Contains(out, `caf\xe9.txt`) {
		t.Errorf("err = %v\n%s", err, out)
	}
	if n := f.fake.count("POST /git/blobs") + f.fake.count("POST /git/trees"); n != 0 {
		t.Errorf("%d requests were sent first", n)
	}
}

// If GitHub wrote the content otherwise than it was sent, the files are
// sent again one by one, and the push still makes the same tree.
func TestPushFallsBackToBlobs(t *testing.T) {
	f := newFixture(t)
	f.fake.set(func(g *fakeGitHub) { g.mangle = true })
	f.git("switch", "-q", "-c", "feat")
	f.write("a.txt", "one\n", 0o644)
	f.write("b.txt", "two\n", 0o644)
	local := f.commit("two files")
	f.git("push", "-q", "-u", "origin", "feat")
	head := f.inSync("feat")
	if f.git("rev-parse", head+"^{tree}") != f.git("rev-parse", local+"^{tree}") {
		t.Error("the tree changed")
	}
	if n := f.fake.count("POST /git/blobs"); n != 2 {
		t.Errorf("%d blobs, want 2", n)
	}
}

// A tree GitHub refuses for its content is sent again with blobs, and so
// is the rest of the push.
func TestPushFallsBackWhenTheTreeIsRefused(t *testing.T) {
	f := newFixture(t)
	f.fake.set(func(g *fakeGitHub) { g.refuseNUL = true })
	f.git("switch", "-q", "-c", "feat")
	f.write("nul.txt", "a\x00b\n", 0o644)
	f.commit("a NUL")
	f.write("next.txt", "plain\n", 0o644)
	f.commit("plain")
	f.git("push", "-q", "-u", "origin", "feat")
	f.inSync("feat")
	if n := f.fake.count("POST /git/blobs"); n != 2 {
		t.Errorf("%d blobs, want 2 (both commits' files)", n)
	}
}

// A tree or blob request that fails with a server error is sent again,
// without sending the blobs already made.
func TestPushRetriesAServerError(t *testing.T) {
	f := newFixture(t)
	f.git("switch", "-q", "-c", "feat")
	f.write("a.txt", "one\n", 0o644)
	f.write("bin.dat", "\xff\x00", 0o644)
	f.commit("add a")
	f.fake.set(func(g *fakeGitHub) { g.failing = 1 })
	f.git("push", "-q", "-u", "origin", "feat")
	f.inSync("feat")
	if n := f.fake.count("POST /git/blobs"); n != 1 {
		t.Errorf("%d blobs, want 1", n)
	}
	if n := f.fake.count("POST /git/trees"); n != 2 {
		t.Errorf("%d tree requests, want 2", n)
	}
}

// A request refused for the rate limit is sent again after the wait GitHub
// asks for, and the push goes through.
func TestPushWaitsOutTheRateLimit(t *testing.T) {
	f := newFixture(t)
	f.git("switch", "-q", "-c", "feat")
	f.write("a.txt", "one\n", 0o644)
	f.commit("add a")
	f.fake.set(func(g *fakeGitHub) { g.limited = 3 })
	f.git("push", "-q", "-u", "origin", "feat")
	f.inSync("feat")
}

func TestRateWait(t *testing.T) {
	reset := strconv.FormatInt(time.Now().Add(10*time.Minute).Unix(), 10)
	for _, tt := range []struct {
		name    string
		code    int
		header  map[string]string
		message string
		min     time.Duration
		max     time.Duration
	}{
		{"retry-after", 403, map[string]string{"Retry-After": "30"}, "", 30 * time.Second, 30 * time.Second},
		{"retry-after as a date", 403, map[string]string{"Retry-After": time.Now().Add(time.Hour).UTC().Format(http.TimeFormat)}, "", 59 * time.Minute, time.Hour},
		{"429 saying nothing", 429, nil, "", time.Minute, time.Minute},
		{"429", 429, map[string]string{"Retry-After": "2"}, "", 2 * time.Second, 2 * time.Second},
		{"primary", 403, map[string]string{"X-Ratelimit-Remaining": "0", "X-Ratelimit-Reset": reset}, "API rate limit exceeded", 9 * time.Minute, 11 * time.Minute},
		{"secondary without a header", 403, nil, "You have exceeded a secondary rate limit", time.Minute, time.Minute},
		{"forbidden", 403, map[string]string{"X-Ratelimit-Remaining": "10"}, "Resource not accessible by integration", 0, 0},
		{"unprocessable", 422, map[string]string{"Retry-After": "5"}, "", 0, 0},
	} {
		resp := &http.Response{StatusCode: tt.code, Header: http.Header{}}
		for k, v := range tt.header {
			resp.Header.Set(k, v)
		}
		if got := rateWait(resp, tt.message); got < tt.min || got > tt.max {
			t.Errorf("%s: wait = %v, want %v to %v", tt.name, got, tt.min, tt.max)
		}
	}
}

// A wait longer than maxRateWait is not waited: the push fails at once,
// saying until when the limit holds.
func TestALongRateLimitFailsWithWhen(t *testing.T) {
	testenv.NeedsPorts(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "3600")
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, `{"message":"You have exceeded a secondary rate limit"}`)
	}))
	defer srv.Close()
	old, oldSleep := apiBase, sleep
	defer func() { apiBase, sleep = old, oldSleep }()
	apiBase = srv.URL
	sleep = func(context.Context, time.Duration) error { t.Fatal("it waited"); return nil }
	_, err := newAPI("o/r").createBlob(context.Background(), []byte("x"))
	if err == nil || !strings.Contains(err.Error(), "used up until") {
		t.Errorf("err = %v", err)
	}
}

// moveOnGitHub adds a commit to the branch on GitHub from elsewhere.
func (f *fixture) moveOnGitHub(branch string) string {
	f.t.Helper()
	tree, err := f.fake.git("", nil, "rev-parse", branch+"^{tree}")
	if err != nil {
		f.t.Fatal(err)
	}
	id := []string{"GIT_AUTHOR_NAME=x", "GIT_AUTHOR_EMAIL=x@x", "GIT_COMMITTER_NAME=x", "GIT_COMMITTER_EMAIL=x@x"}
	sha, err := f.fake.git("elsewhere", id, "commit-tree", tree, "-p", branch, "-F", "-")
	if err != nil {
		f.t.Fatal(err)
	}
	if _, err := f.fake.git("", nil, "update-ref", "refs/heads/"+branch, sha); err != nil {
		f.t.Fatal(err)
	}
	return sha
}

// git gives a lease as an option and no + on the refspec: the push is
// forced where the branch is still what was expected, and only there.
func TestForceWithLease(t *testing.T) {
	// The second name comes C-quoted in the option.
	for _, branch := range []string{"feat", "feat-é"} {
		f := newFixture(t)
		f.git("switch", "-q", "-c", branch)
		f.write("a.txt", "a\n", 0o644)
		f.commit("a")
		f.git("push", "-q", "-u", "origin", branch)

		f.git("commit", "-q", "--amend", "-m", "amended")
		f.git("push", "-q", "--force-with-lease")
		head := f.inSync(branch)
		if got := f.git("log", "-1", "--format=%s", head); got != "amended" {
			t.Errorf("%s: the head is %q", branch, got)
		}

		// A lease on one branch does not force another.
		f.git("switch", "-q", "-c", "other")
		f.git("commit", "-q", "--allow-empty", "-m", "other")
		f.git("push", "-q", "-u", "origin", "other")
		f.git("commit", "-q", "--amend", "--allow-empty", "-m", "other amended")
		before := f.remote("refs/heads/other")
		out, err := tryRun(f.work, f.env, "git", "push", "--force-with-lease="+branch, "origin", branch, "other")
		if err == nil || !strings.Contains(out, "non-fast-forward") || f.remote("refs/heads/other") != before {
			t.Errorf("%s: a push of a branch without a lease: %v\n%s", branch, err, out)
		}
		f.git("switch", "-q", branch)

		// Moved before the push: git itself refuses it.
		moved := f.moveOnGitHub(branch)
		f.git("commit", "-q", "--amend", "-m", "again")
		out, err = tryRun(f.work, f.env, "git", "push", "--force-with-lease")
		if err == nil || !strings.Contains(out, "stale info") || f.remote("refs/heads/"+branch) != moved {
			t.Errorf("%s: a push over a moved branch: %v\n%s", branch, err, out)
		}
	}
}

// A branch that moves after git listed the refs is not overwritten: only
// the helper can see that.
func TestForceWithLeaseSeesAMoveDuringThePush(t *testing.T) {
	f := newFixture(t)
	f.git("switch", "-q", "-c", "feat")
	f.write("a.txt", "a\n", 0o644)
	f.commit("a")
	f.git("push", "-q", "-u", "origin", "feat")
	f.git("commit", "-q", "--amend", "-m", "amended")
	var moved string
	f.fake.set(func(g *fakeGitHub) { g.onCommit = func() { moved = f.moveOnGitHub("feat") } })
	out, err := tryRun(f.work, f.env, "git", "push", "--force-with-lease")
	if err == nil || !strings.Contains(out, "stale info") {
		t.Errorf("git push: %v\n%s", err, out)
	}
	if moved == "" || f.remote("refs/heads/feat") != moved {
		t.Errorf("GitHub's branch is at %s, want %s", f.remote("refs/heads/feat"), moved)
	}
}

// An empty expectation is a lease on the ref not being there.
func TestForceWithLeaseOnANewBranch(t *testing.T) {
	f := newFixture(t)
	f.git("switch", "-q", "-c", "feat")
	f.write("a.txt", "a\n", 0o644)
	f.commit("a")
	f.fake.set(func(g *fakeGitHub) {
		g.onCommit = func() { g.git("", nil, "update-ref", "refs/heads/feat", "main") }
	})
	out, err := tryRun(f.work, f.env, "git", "push", "--force-with-lease=feat:", "origin", "feat")
	if err == nil || !strings.Contains(out, "stale info") || f.remote("refs/heads/feat") != f.remote("main") {
		t.Errorf("a push over a branch made meanwhile: %v\n%s", err, out)
	}
	f.fake.git("", nil, "update-ref", "-d", "refs/heads/feat")
	f.git("push", "-q", "--force-with-lease=feat:", "origin", "feat")
	f.inSync("feat")

	// A delete takes a lease too.
	f.git("push", "-q", "--force-with-lease", "origin", ":feat")
	if f.remote("refs/heads/feat") != "" {
		t.Error("the branch is still on GitHub")
	}
}

// Git's options as the helper reads them, and what the lease is checked
// against.
func TestLeases(t *testing.T) {
	f := newFixture(t)
	head := f.remote("main")
	// A ref whose name ends in the other's.
	f.fake.git("", nil, "update-ref", "refs/heads/x/refs/heads/gone", "main")
	old := gitURL
	defer func() { gitURL = old }()
	gitURL = func(string) string { return f.fake.bare }
	h := &helper{repo: "o/r"}
	zero := strings.Repeat("0", 40)
	for opt, want := range map[string]string{
		"verbosity 1":                            "unsupported",
		"cas refs/heads/b:" + head:               "ok",
		`cas "refs/heads/\303\251:` + head + `"`: "ok",
		"cas refs/heads/b":                       "error cannot read the lease refs/heads/b",
	} {
		if got := h.option(opt); got != want {
			t.Errorf("option %s = %q, want %q", opt, got, want)
		}
	}
	if h.leases["refs/heads/é"] != head || h.leases["refs/heads/b"] != head {
		t.Errorf("leases = %v", h.leases)
	}
	for _, tt := range []struct {
		ref, expect string
		want        error
	}{
		{"refs/heads/main", head, nil},
		{"refs/heads/main", strings.Repeat("1", 40), errStale},
		{"refs/heads/main", zero, errStale},
		{"refs/heads/gone", zero, nil},
		{"refs/heads/gone", head, errStale},
	} {
		if err := h.checkLease(context.Background(), tt.ref, tt.expect); err != tt.want {
			t.Errorf("%s at %s: %v, want %v", tt.ref, short(tt.expect), err, tt.want)
		}
	}
}

// The branch moves after the lease was checked: while the update waits for
// the rate limit, or right before an update that is a fast forward.
func TestForceWithLeaseAfterTheCheck(t *testing.T) {
	for _, tt := range []struct {
		name    string
		amend   bool
		limited bool
	}{
		{"during the wait for the rate limit", true, true},
		{"before a fast forward", false, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			f.git("switch", "-q", "-c", "feat")
			f.write("a.txt", "a\n", 0o644)
			f.commit("a")
			f.git("push", "-q", "-u", "origin", "feat")
			if tt.amend {
				f.git("commit", "-q", "--amend", "-m", "amended")
			} else {
				f.git("commit", "-q", "--allow-empty", "-m", "b")
			}
			var moved string
			f.fake.set(func(g *fakeGitHub) {
				g.onUpdate = func(force bool) bool {
					if moved != "" || force != tt.amend {
						return false
					}
					moved = f.moveOnGitHub("feat")
					return tt.limited
				}
			})
			out, err := tryRun(f.work, f.env, "git", "push", "--force-with-lease")
			if err == nil || !strings.Contains(out, "stale info") {
				t.Errorf("git push: %v\n%s", err, out)
			}
			if moved == "" || f.remote("refs/heads/feat") != moved {
				t.Errorf("GitHub's branch is at %s, want %s", f.remote("refs/heads/feat"), moved)
			}
		})
	}
}
