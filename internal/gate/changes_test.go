package gate

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/yagihash/cage/internal/testenv"
)

// A branch takes in its base: what the pull request changes is the same but
// in the files where the branch, the resolution or a mode made it differ. A
// change of the base's that the merge drops is one of them.
func TestChangesAfterTheBaseIsTakenIn(t *testing.T) {
	dir := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
			"GIT_AUTHOR_NAME=a", "GIT_AUTHOR_EMAIL=a@example.com", "GIT_COMMITTER_NAME=a", "GIT_COMMITTER_EMAIL=a@example.com")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	put := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	commit := func() string {
		git("add", "-A")
		git("commit", "-q", "-m", "x")
		return strings.TrimSpace(git("rev-parse", "HEAD"))
	}
	lines := func(first, last string) string {
		return first + strings.Repeat("\nline", 30) + "\n" + last + "\n"
	}
	git("init", "-q", "-b", "main")
	for _, n := range []string{"mine.go", "both.go", "moved.go", "mode.sh", "dropped.go", "base.go", "old name.go"} {
		put(n, lines(n, "end"))
	}
	put("bin", "\x00\x01")
	commit()
	git("checkout", "-q", "-b", "pr")
	for _, n := range []string{"mine.go", "both.go", "moved.go", "mode.sh"} {
		put(n, lines(n, "changed"))
	}
	put("bin", "\x00\x02")
	put("new.go", "diff --git a/x b/x\n+++ b/x\n@@ -1 +1 @@\n")
	git("mv", "old name.go", "日本.go")
	prev := commit()
	git("checkout", "-q", "main")
	put("base.go", lines("fixed", "end"))
	put("dropped.go", lines("fixed", "end"))
	put("moved.go", "one more\n"+lines("moved.go", "end")) // above the pull request's change
	put("both.go", lines("both.go", "conflict"))
	commit()
	git("checkout", "-q", "pr")
	exec.Command("git", "-C", dir, "-c", "user.name=a", "-c", "user.email=a@example.com", "merge", "--no-commit", "main").Run() // conflicts
	put("both.go", lines("both.go", "changed"))
	put("dropped.go", lines("dropped.go", "end"))
	if err := os.Chmod(filepath.Join(dir, "mode.sh"), 0o700); err != nil {
		t.Fatal(err)
	}
	head := commit()

	testenv.NeedsPorts(t)
	hide := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		spec := strings.TrimPrefix(r.URL.Path, "/repos/o/r/compare/")
		if r.Header.Get("Accept") == "application/vnd.github.diff" {
			w.Header().Set("ETag", `"x"`)
			w.Write([]byte(git("diff", "-M", spec)))
			return
		}
		var files []map[string]any
		for _, l := range strings.Split(strings.TrimSpace(git("diff", "-M", "--numstat", spec)), "\n") {
			f := strings.Fields(l)
			var add, del int
			json.Unmarshal([]byte(f[0]), &add) // "-" for a binary file
			json.Unmarshal([]byte(f[1]), &del)
			files = append(files, map[string]any{"filename": f[2], "additions": add, "deletions": del})
		}
		if hide {
			files[0]["additions"] = 100
		}
		json.NewEncoder(w).Encode(map[string]any{"files": files})
	}))
	t.Cleanup(srv.Close)
	g := &GitHub{Base: srv.URL, Token: func(context.Context, string) (string, error) { return "t", nil }, HTTPClient: srv.Client()}
	was, err := g.Changes(context.Background(), repo, "main", prev)
	if err != nil {
		t.Fatal(err)
	}
	is, err := g.Changes(context.Background(), repo, "main", head)
	if err != nil {
		t.Fatal(err)
	}
	var differ []string
	for p, c := range is {
		if before, ok := was[p]; !ok || c == "" || c != before {
			differ = append(differ, p)
		}
	}
	slices.Sort(differ)
	// both.go: the line it replaces is another. moved.go: another place.
	if want := []string{"bin", "both.go", "dropped.go", "mode.sh", "moved.go"}; !slices.Equal(differ, want) {
		t.Errorf("differ = %q, want %q", differ, want)
	}
	for _, p := range []string{"mine.go", "new.go", `"\346\227\245\346\234\254.go"`} {
		if _, ok := is[strings.Trim(p, `"`)]; !ok && is[p] == "" {
			t.Errorf("%s is not among the changes: %q", p, is)
		}
	}
	if len(g.etags) != 0 { // only the diffs have an ETag here
		t.Errorf("%d diffs are kept", len(g.etags))
	}
	// A diff that shows less than GitHub lists is not gone by.
	hide = true
	if _, err := g.Changes(context.Background(), repo, "main", prev); err == nil {
		t.Error("a diff that lacks lines is taken")
	}
}

func TestSplitDiffRefusesWhatIsNoDiff(t *testing.T) {
	for _, s := range []string{"{}", "\ndiff --git a/x b/x", "diff --git a/x b/x\nold mode 1\ndiff --git a/x b/x\nold mode 2\n"} {
		if got, _, err := splitDiff(s); err == nil {
			t.Errorf("%q: %q", s, got)
		}
	}
	if got, n, err := splitDiff(""); err != nil || n != 0 || len(got) != 0 {
		t.Errorf("no change: %q, %d, %v", got, n, err)
	}
}
