package cli

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/yagihash/cage/internal/config"
	"github.com/yagihash/cage/internal/project"
)

// cagesRepository is the first of cagesRepositories.
func cagesRepository(ctx context.Context, root string) (string, error) {
	rs, err := cagesRepositories(ctx, root)
	if len(rs) == 0 {
		return "", err
	}
	return rs[0], err
}

// "Not on GitHub" is said only of a repository whose every remote is local:
// the check of the cages repository holds then, with nothing looked at.
func TestCagesRepositoriesFindsEveryRemote(t *testing.T) {
	git := func(t *testing.T, dir string, args ...string) {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	const gh = "https://github.com/o/cages"
	for _, c := range []struct {
		name string
		set  func(t *testing.T, top string)
		want []string
		err  bool
	}{
		{"no origin, a remote of another name", func(t *testing.T, top string) { git(t, top, "remote", "add", "github", gh) }, []string{"o/cages"}, false},
		{"a local origin and one on GitHub", func(t *testing.T, top string) {
			git(t, top, "remote", "add", "origin", "/srv/cages")
			git(t, top, "remote", "add", "my.hub", gh)
		}, []string{"o/cages"}, false},
		{"pushed to GitHub only", func(t *testing.T, top string) {
			git(t, top, "remote", "add", "origin", "/srv/cages")
			git(t, top, "remote", "set-url", "--push", "origin", gh)
		}, []string{"o/cages"}, false},
		{"origin in an included file", func(t *testing.T, top string) {
			if err := os.WriteFile(filepath.Join(top, ".git", "more"), []byte("[remote \"origin\"]\n\turl = "+gh+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			git(t, top, "config", "include.path", "more")
		}, []string{"o/cages"}, false},
		{"origin first, each once", func(t *testing.T, top string) {
			git(t, top, "remote", "add", "a", "https://github.com/up/cages")
			git(t, top, "remote", "add", "b", "git@github.com:O/Cages.git")
			git(t, top, "remote", "add", "origin", gh)
		}, []string{"o/cages", "up/cages"}, false},
		{"another remote cage cannot place", func(t *testing.T, top string) {
			git(t, top, "remote", "add", "origin", gh)
			git(t, top, "remote", "add", "work", "git@github-work:o/x.git")
		}, nil, true},
		{"local remotes only", func(t *testing.T, top string) { git(t, top, "remote", "add", "nas", "/Volumes/nas/cages") }, nil, false},
		{"no config file", func(t *testing.T, top string) {
			if err := os.Remove(filepath.Join(top, ".git", "config")); err != nil {
				t.Fatal(err)
			}
		}, nil, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			top := t.TempDir()
			git(t, top, "init", "--quiet")
			c.set(t, top)
			// The cages may be in a directory of the repository, too, with
			// something there that is no repository.
			sub := filepath.Join(top, "tools", "cages")
			if err := os.MkdirAll(filepath.Join(sub, ".git"), 0o755); err != nil {
				t.Fatal(err)
			}
			for _, root := range []string{top, sub} {
				got, err := cagesRepositories(context.Background(), root)
				if !slices.Equal(got, c.want) || (err != nil) != c.err {
					t.Errorf("%s: %q, %v; want %q, error %v", root, got, err, c.want, c.err)
				}
			}
		})
	}
}

// A check that only warns is told and keeps nothing from starting.
func TestUpStartsWithAWarning(t *testing.T) {
	f, _ := stubUp(t, nil, errors.New("ends here"), nil)
	upCheck = func(context.Context, Env, *config.Workspace) ([]project.Result, error) {
		return []project.Result{{Repository: "o/r", Check: "release-tags", State: project.Warns, Reason: "why"}}, nil
	}
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	env, _, errb := testEnv(writeProject(t))
	Main(context.Background(), []string{"cage", "up"}, env)
	if _, ok := f.started("proxy"); !ok {
		t.Errorf("the proxy did not start: %s", errb.String())
	}
	if !strings.Contains(errb.String(), "level=WARN") || !strings.Contains(errb.String(), "repository=o/r check=release-tags reason=why") {
		t.Errorf("stderr %q", errb.String())
	}
}
