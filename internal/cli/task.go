package cli

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/yagihash/cage/internal/agent"
	"github.com/yagihash/cage/internal/dispatch"
	"github.com/yagihash/cage/internal/gate"
	"github.com/yagihash/cage/internal/gitcheck"
	"github.com/yagihash/cage/internal/github"
	"github.com/yagihash/cage/internal/layout"
	"github.com/yagihash/cage/internal/project"
	"github.com/yagihash/cage/internal/state"
)

// taskBase is the branch a task's branch is cut from: cage project check
// holds only when it is the repository's default branch.
const taskBase = project.BaseBranch

// cloneArgs make the clone share the base clone's objects. A
// variable for tests: the sandbox's rules refuse a base clone in a temp
// directory, where tests have to make one.
var cloneArgs = []string{"--shared"}

// fetchBase brings GitHub's main into the base clone as origin/main. A
// variable for tests, which have no GitHub.
var fetchBase = func(g *safeGit, repo, token string) error {
	auth := "Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+token))
	// The token reaches git through the environment, not the command line.
	authEnv := []string{"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http.https://github.com/.extraHeader", "GIT_CONFIG_VALUE_0=" + auth}
	_, err := g.run(authEnv, "fetch", "--quiet", "--no-tags", "--no-write-fetch-head", "https://github.com/"+repo+".git",
		"+refs/heads/"+taskBase+":refs/remotes/origin/"+taskBase)
	return err
}

// createTask makes the worktree of the task name, which cage has claimed:
// a git clone --shared of the base clone, on the task's first
// branch, cut from origin/main: a task's stack starts on
// cage/<name>/1; a review's worktree is on
// cage/<name>, which no stack builds on. It is git run outside the sandbox, with
// the guards of safeGit. Nothing is left of a failed try.
func createTask(ctx context.Context, c agent.Config, name, branch string, token func(context.Context) (string, error)) error {
	if !agent.ValidReviewName(name) { // a task's name, or a review's
		return fmt.Errorf("%q is not a task name", name)
	}
	return cloneOfMain(ctx, c.Tasks.Repository, c.Tasks.Base, c.TaskWorktree(name), branch, token)
}

// cloneOfMain makes dest a git clone --shared of the base clone of repo, at origin/main as GitHub has it now: on a new branch, or
// detached when branch is empty (the planner's). Only the branch and origin/main are left
// of the base clone's refs. Nothing is left of a failed try.
func cloneOfMain(ctx context.Context, repo, base, dest, branch string, token func(context.Context) (string, error)) (err error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	if _, err := os.Lstat(dest); err == nil {
		return fmt.Errorf("%s exists already", dest)
	}
	if err := layout.EnsurePrivateDir(filepath.Dir(dest)); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			os.RemoveAll(dest)
		}
	}()
	// The base clone is not the agent's to write, but it is the source of
	// everything: it too must be a plain clone.
	bg, err := newSafeGitBase(ctx, base)
	if err != nil {
		return fmt.Errorf("base clone: %w", err)
	}
	if err := bg.checkConfig("the base clone's"); err != nil {
		return err
	}
	tok, err := token(ctx)
	if err != nil {
		return err
	}
	// The reviewer and other developers fetch into the base clone too, from
	// processes of their own: one git at a time.
	lock, err := lockBase(ctx, base)
	if err != nil {
		return err
	}
	err = fetchBase(bg, repo, tok)
	lock.Close()
	if err != nil {
		return err
	}
	sha, err := bg.run(nil, "rev-parse", "--verify", "refs/remotes/origin/"+taskBase+"^{commit}")
	if err != nil {
		return err
	}
	if !commitPattern.MatchString(sha) {
		return fmt.Errorf("origin/%s is %q, not a commit", taskBase, sha)
	}
	// The clone makes a repository, so git is not told of one. A local
	// path is the file protocol, which the guard shuts for everything else;
	// the base clone is the one thing it is opened for.
	cg, err := newSafeGit(ctx, "")
	if err != nil {
		return err
	}
	if _, err := cg.runWith([]string{"-c", "protocol.file.allow=always", "-c", "init.templateDir="}, nil, append(append([]string{"clone", "--quiet"}, cloneArgs...), "--", base, dest)...); err != nil {
		return err
	}
	g, err := newSafeGit(ctx, dest)
	if err != nil {
		return err
	}
	checkout := []string{"checkout", "--quiet", "--detach", sha}
	if branch != "" {
		checkout = []string{"checkout", "--quiet", "--no-track", "-b", branch, sha}
	}
	for _, args := range [][]string{
		// The clone's origin is the base clone; the agent fetches and
		// pushes GitHub's.
		{"config", "remote.origin.url", "https://github.com/" + repo + ".git"},
		{"update-ref", "refs/remotes/origin/" + taskBase, sha},
		checkout,
	} {
		if _, err := g.run(nil, args...); err != nil {
			return err
		}
	}
	// What the clone copied from the base clone's branches and tags is not
	// this task's: only the task's branch and origin/main stay.
	refs, err := g.run(nil, "for-each-ref", "--format=%(refname)", "refs/heads", "refs/remotes", "refs/tags")
	if err != nil {
		return err
	}
	for _, ref := range strings.Fields(refs) {
		switch {
		case branch != "" && ref == "refs/heads/"+branch || ref == "refs/remotes/origin/"+taskBase:
		case strings.HasPrefix(ref, "refs/heads/"):
			_, err = g.run(nil, "branch", "-D", "--quiet", strings.TrimPrefix(ref, "refs/heads/"))
		default:
			_, err = g.run(nil, "update-ref", "--no-deref", "-d", ref)
		}
		if err != nil {
			return err
		}
	}
	return gitcheck.Check(dest)
}

// runAgentClean is cage agent clean: it removes the worktree and the
// generated files of each task whose pull request is merged or closed and
// in which no agent runs. A task that opened no pull request is
// kept. It runs no git: the worktree is not trusted.
func runAgentClean(ctx context.Context, env Env, args []string) error {
	const usageLine = "usage: cage agent clean [--config agent.yaml] [--task NAME] [--dry-run]"
	fs := newFlagSet(env, "agent", "cage agent clean", usageLine)
	configPath := fs.String("config", "agent.yaml", "the agent configuration file")
	only := fs.String("task", "", "look at this task only")
	dryRun := fs.Bool("dry-run", false, "say what would be removed and remove nothing")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return errors.New(usageLine)
	}
	path := *configPath
	if !filepath.IsAbs(path) {
		wd, err := env.Getwd()
		if err != nil {
			return err
		}
		path = filepath.Join(wd, path)
	}
	c, err := agent.LoadConfig(path)
	if err != nil {
		return err
	}
	if !c.HasTasks() {
		return errors.New("agent.yaml has no tasks: section (repository and base)")
	}
	names, err := c.TaskNames()
	if err != nil {
		return err
	}
	if *only != "" {
		if !agent.ValidTaskName(*only) {
			return fmt.Errorf("%q is not a task name", *only)
		}
		names = []string{*only}
	}
	out, err := env.gh(ctx, "auth", "token", "--hostname", "github.com")
	if err != nil {
		return fmt.Errorf("gh auth token: %w", err)
	}
	tok := strings.TrimSpace(string(out))
	open := openStore
	if *dryRun {
		open = func(c agent.Config) (*state.Store, error) { return state.OpenReadOnly(c.StateDir()) }
	}
	store, err := open(c)
	if err != nil {
		return err
	}
	defer store.Close()
	failed := 0
	for _, name := range names {
		if !c.TaskPresent(name) {
			continue
		}
		verdict, err := cleanOne(ctx, env, c, store, name, tok, *dryRun)
		if err != nil {
			fmt.Fprintf(env.Stderr, "cage agent clean: %s: %v\n", name, err)
			failed++
			continue
		}
		fmt.Fprintf(env.Stdout, "%s\t%s\n", name, verdict)
	}
	if failed > 0 {
		return fmt.Errorf("%d tasks could not be looked at or removed", failed)
	}
	return nil
}

// cleanOne removes the task name when its pull requests have ended and no
// agent runs in it, and says what it did.
func cleanOne(ctx context.Context, env Env, c agent.Config, store *state.Store, name, token string, dryRun bool) (string, error) {
	lock, err := c.LockTask(name)
	if errors.Is(err, agent.ErrTaskBusy) {
		return "kept: an agent is running", nil
	}
	if err != nil {
		return "", err
	}
	defer lock.Close()
	t, err := store.Get(ctx, name)
	if err != nil && !errors.Is(err, state.ErrNotFound) {
		return "", err
	}
	if t.State == state.Waiting {
		// Revised after a design question: a developer goes on in the
		// worktree, whatever became of the pull requests.
		return "kept: the task waits for a developer", nil
	}
	// A cancelled task is done with, whatever became of its pull requests:
	// its files go without asking GitHub.
	if t.State == state.Cancelled {
		if dryRun {
			return "would remove: cancelled", nil
		}
		if err := c.RemoveTask(name); err != nil {
			return "", err
		}
		return "removed: cancelled", nil
	}
	// The rule of the dispatcher, read
	// with the user's login.
	gh := github.New(&gate.GitHub{
		Base: "https://api.github.com", HTTPClient: env.httpClient(),
		Token: func(context.Context, string) (string, error) { return token, nil },
	})
	end, err := dispatch.TaskEnd(ctx, gh, store, c.Tasks.Repository, name)
	if err != nil {
		return "", err
	}
	why, to := "", state.State("")
	switch end {
	case dispatch.EndOpen:
		return "kept: a pull request is open", nil
	case dispatch.EndNone:
		return "kept: no pull request", nil
	case dispatch.EndMerged:
		why, to = "merged", state.Merged
	default:
		why, to = "closed without merging", state.Closed
	}
	if dryRun {
		return "would remove: " + why, nil
	}
	if err := endAndRemove(ctx, c, store, name, to); err != nil {
		return "", err
	}
	return "removed: " + why, nil
}

// endAndRemove ends the task in the store and then removes its worktree and
// files; the caller holds the task's lock. The store is told first: if the
// removal fails, the task is ended and clean still finds the files (it looks
// at what is present, not at the state) and removes them. The other way
// round, a failed store write left a running task with no worktree, which
// clean skips.
func endAndRemove(ctx context.Context, c agent.Config, store *state.Store, name string, to state.State) error {
	if err := endTask(ctx, store, name, to); err != nil {
		return fmt.Errorf("the state store was not told: %w", err)
	}
	return c.RemoveTask(name)
}

// taskCleaner is the dispatcher's clean: cage agent clean for one task whose
// pull requests have ended (dispatch.TaskEnd), with the code of cleanOne.
type taskCleaner struct {
	agent agent.Config
	store *state.Store
}

func (tc taskCleaner) Clean(ctx context.Context, t state.Task, to state.State) (bool, error) {
	if to == state.Cancelled && !tc.agent.TaskPresent(t.Name) {
		return true, nil // nothing left of it (or never started here)
	}
	lock, err := tc.agent.LockTask(t.Name)
	if errors.Is(err, agent.ErrTaskBusy) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer lock.Close()
	return true, endAndRemove(ctx, tc.agent, tc.store, t.Name, to)
}

// endTask moves the task name to merged or closed. A task the store has
// already ended stays as it is, and one it does not have has nothing to
// move: its worktree is all that is left of it.
func endTask(ctx context.Context, s *state.Store, name string, to state.State) error {
	t, err := s.Get(ctx, name)
	if errors.Is(err, state.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if t.State.Ended() {
		return nil
	}
	return s.End(ctx, name, to)
}
