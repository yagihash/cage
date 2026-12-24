package cli

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/yagihash/cage/internal/gitcheck"
)

// safeGit runs git outside the sandbox on a clone the agent can write, or
// has written, guarded: git is told where the repository
// is and looks nowhere else, reads neither the user's nor the system's
// config, runs no hooks, fsmonitor or ssh command, and only goes to GitHub
// over HTTPS.
type safeGit struct {
	ctx  context.Context
	dir  string // the clone; "" for a command that makes one (git clone)
	env  []string
	safe []string
	// keyOK says which config keys the clone may have.
	keyOK func(string) bool
}

// newSafeGit prepares git for the clone at dir, which must still be a plain
// clone: a broken .git would send git to the top of the clone, or
// to a repository above. With dir "", it prepares git for a command that
// makes a clone, which has no repository yet.
func newSafeGit(ctx context.Context, dir string) (*safeGit, error) {
	return newSafeGitFor(ctx, dir, gitcheck.Check, gitcheck.PlainCloneKey)
}

// newSafeGitBase is newSafeGit for a base clone, whose config also holds
// the settings cage gives a base clone.
func newSafeGitBase(ctx context.Context, dir string) (*safeGit, error) {
	return newSafeGitFor(ctx, dir, gitcheck.CheckBase, gitcheck.BaseCloneKey)
}

func newSafeGitFor(ctx context.Context, dir string, check func(string) error, keyOK func(string) bool) (*safeGit, error) {
	g := &safeGit{ctx: ctx, dir: dir, keyOK: keyOK}
	// GIT_NO_REPLACE_OBJECTS: a ref under refs/replace/ makes git read
	// another object in place of the one it names, so that the commit
	// cage checked by its id would not be the tree that is checked out.
	env := []string{"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_ATTR_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0", "GIT_NO_REPLACE_OBJECTS=1"}
	if dir != "" {
		if err := check(dir); err != nil {
			return nil, err
		}
		env = append(env, "GIT_DIR="+filepath.Join(dir, ".git"), "GIT_WORK_TREE="+dir, "GIT_CEILING_DIRECTORIES="+filepath.Dir(dir))
	}
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "GIT_") {
			env = append(env, kv)
		}
	}
	g.env = env
	if dir != "" {
		g.safe = []string{"-C", dir}
	}
	g.safe = append(g.safe,
		"-c", "core.fsmonitor=false", "-c", "core.hooksPath=/dev/null", "-c", "core.sshCommand=false",
		"-c", "core.attributesFile=/dev/null", "-c", "core.pager=cat", "-c", "credential.helper=",
		"-c", "protocol.allow=never", "-c", "protocol.https.allow=always", "-c", "safe.bareRepository=explicit",
		"-c", "http.lowSpeedLimit=1000", "-c", "http.lowSpeedTime=60",
		// gc.auto=0 does not stop the maintenance git runs after a fetch
		// (git 2.54 rewrites the commit-graph and repacks): in a base
		// clone, that drops the commit-graph layers the tasks' clones
		// chain onto through alternates.
		"-c", "maintenance.auto=false")
	return g, nil
}

// run runs git with args (and extraEnv besides) and returns its standard
// output; what git says on standard error (a warning) goes only into the
// error.
func (g *safeGit) run(extraEnv []string, args ...string) (string, error) {
	return g.runWith(nil, extraEnv, args...)
}

// runWith is run with extra options for git itself (-c key=value).
func (g *safeGit) runWith(options, extraEnv []string, args ...string) (string, error) {
	cmd := exec.CommandContext(g.ctx, "git", append(append(append([]string{}, g.safe...), options...), args...)...)
	if g.dir == "" {
		cmd.Dir = os.TempDir() // nothing here is a repository to find
	}
	cmd.Env = append(append([]string{}, g.env...), extraEnv...)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(errOut.String()))
	}
	return strings.TrimSpace(out.String()), nil
}

// checkConfig refuses a clone whose config holds a key that a plain clone
// does not: every key git reads, with --show-scope: the -c above are
// "command", the repository's (config and config.worktree) "local" and
// "worktree".
func (g *safeGit) checkConfig(what string) error {
	list, err := g.run(nil, "config", "--list", "--show-scope", "--name-only")
	if err != nil {
		return err
	}
	return scopesOf(list, what, g.keyOK)
}
