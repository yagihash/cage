package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"text/tabwriter"

	"github.com/yagihash/cage/internal/config"
	"github.com/yagihash/cage/internal/project"
	"github.com/yagihash/cage/internal/proxy"
	"github.com/yagihash/cage/internal/token"
)

// githubAPI is GitHub's REST API. A variable for tests.
var githubAPI = "https://api.github.com"

// runProject is cage project info|check, run in a project directory: the
// facts a setup fills in, and whether the GitHub side holds (ADR-053). Both
// read with the user's gh login, except that check reads each role's App
// with that role's token from ghmint; neither changes anything.
func runProject(ctx context.Context, env Env, args []string) error {
	const usageLine = "usage: cage project info | cage project check [--json]"
	sub, rest := subcommand(args)
	display := "cage project info|check"
	switch sub {
	case "":
	case "info", "check":
		display = "cage project " + sub
	default:
		return errors.New(usageLine)
	}
	fs := newFlagSet(env, "project", display, usageLine)
	asJSON := fs.Bool("json", false, "print JSON (check; info always does)")
	if err := parseAll(fs, rest); err != nil {
		return err
	}
	if sub == "" {
		return errors.New(usageLine)
	}
	dir, err := env.Getwd()
	if err != nil {
		return err
	}
	w, err := config.Load(dir)
	if err != nil {
		return err
	}
	info, err := projectInfo(ctx, env, w)
	if err != nil {
		return err
	}
	if sub == "info" {
		return printJSON(env.Stdout, info)
	}
	rs := project.Check(ctx, projectGitHub(env), info, projectMint(env, w, info))
	if *asJSON {
		if err := printJSON(env.Stdout, rs); err != nil {
			return err
		}
	} else {
		printResults(env, rs)
	}
	if !project.Ready(rs) {
		return exitCode(1)
	}
	return nil
}

func projectGitHub(env Env) *project.GitHub {
	user := ghLoginToken(env)
	return &project.GitHub{
		Base:       githubAPI,
		Token:      func(ctx context.Context) (string, error) { return user(ctx, "") },
		HTTPClient: env.httpClient(),
	}
}

func projectInfo(ctx context.Context, env Env, w *config.Workspace) (project.Info, error) {
	machine, err := env.machineUUID(ctx)
	if err != nil {
		return project.Info{}, err
	}
	aud := w.Root.GitHub.Audience
	if aud == "" {
		aud = defaultAudience
	}
	host, err := os.Hostname()
	if err != nil {
		return project.Info{}, err
	}
	cages, cagesErr := cagesRepository(ctx, w.RootDir)
	return project.Gather(ctx, projectGitHub(env), w, aud, project.Machine{UUID: machine, Host: host}, cages, cagesErr)
}

// projectMint asks ghmint for each role's token with the machine's key, as
// the proxy and the gate do. It gives the token to Check, which reads only
// the role's own App with it, and keeps nothing.
func projectMint(env Env, w *config.Workspace, info project.Info) project.Mint {
	var cache *token.Cache
	var cacheErr error
	return func(ctx context.Context, role, repo, policy string) (string, error) {
		if cache == nil && cacheErr == nil {
			repos := make([]string, 0, len(info.Repositories))
			for _, r := range info.Repositories {
				repos = append(repos, r.Name)
			}
			g := w.Root.GitHub
			cache, cacheErr = newTokenCache(ctx, env, &proxy.GitHubConfig{Repositories: repos, Issuer: g.Issuer, Audience: g.Audience, Endpoint: g.Endpoint})
		}
		if cacheErr != nil {
			return "", cacheErr
		}
		tok, err := cache.Token(ctx, token.Request{Role: role, Repository: repo, Policy: policy})
		// Only ghmint's own no, for what was asked, says the setup is wrong:
		// a 5xx or a failure to reach it says nothing of the policy.
		var refused *token.RefusedError
		if errors.As(err, &refused) && refused.Status >= 400 && refused.Status < 500 {
			return "", fmt.Errorf("%w: %v", project.ErrRefused, err)
		}
		return tok, err
	}
}

// cagesGitDir is where the config of the cages repository at root lives: its
// .git directory, or for a linked worktree (what herdr makes) the common
// directory its .git file points to. "" means root is not a git repository.
// It only reads files: the cages repository is the user's own, not a place
// an agent writes (ADR-030 is about an agent's worktree).
func cagesGitDir(root string) (string, error) {
	dotGit := filepath.Join(root, ".git")
	fi, err := os.Lstat(dotGit)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if fi.IsDir() {
		return dotGit, nil
	}
	if !fi.Mode().IsRegular() {
		return "", fmt.Errorf("%s is neither a directory nor a gitdir file", dotGit)
	}
	b, err := os.ReadFile(dotGit)
	if err != nil {
		return "", err
	}
	target, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "gitdir: ")
	if !ok || target == "" {
		return "", fmt.Errorf("%s is not a gitdir file", dotGit)
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(root, target)
	}
	if fi, err := os.Stat(target); err != nil || !fi.IsDir() {
		return "", fmt.Errorf("%s names %s, which is not a directory (the main repository moved?)", dotGit, target)
	}
	// A linked worktree's own dir holds commondir, which names the dir with
	// the config shared by all the worktrees.
	b, err = os.ReadFile(filepath.Join(target, "commondir"))
	if errors.Is(err, os.ErrNotExist) {
		return target, nil // a submodule or a separate git dir: its own config
	}
	if err != nil {
		return "", err
	}
	common := strings.TrimSpace(string(b))
	if !filepath.IsAbs(common) {
		common = filepath.Join(target, common)
	}
	return common, nil
}

// githubRemote is a GitHub URL of a repository, over HTTPS or SSH.
var githubRemote = regexp.MustCompile(`(?i)^(?:https://(?:[^@/]+@)?github\.com/|git@github\.com:|ssh://git@github\.com/)([A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9._-]+?)(?:\.git)?/?$`)

// cagesRepository is the GitHub repository of the cages repository at
// root: its origin. It reads the config file as a file; no git runs in the
// repository. "" means it has none on GitHub: no origin, or a local one.
// An origin cage cannot place (another host, an SSH alias, a shorthand) is
// an error: it may be GitHub.
func cagesRepository(ctx context.Context, root string) (string, error) {
	gitDir, err := cagesGitDir(root)
	if err != nil {
		return "", err
	}
	if gitDir == "" {
		return "", nil // not a git repository: nothing on GitHub
	}
	out, err := exec.CommandContext(ctx, "git", "config", "--file", filepath.Join(gitDir, "config"), "--get", "remote.origin.url").Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return "", nil // no origin
	}
	if err != nil {
		return "", fmt.Errorf("reading origin: %w", err)
	}
	u := strings.TrimSpace(string(out))
	if m := githubRemote.FindStringSubmatch(u); m != nil {
		return m[1], nil
	}
	if strings.HasPrefix(u, "/") || strings.HasPrefix(u, "./") || strings.HasPrefix(u, "../") || strings.HasPrefix(strings.ToLower(u), "file://") {
		return "", nil
	}
	return "", fmt.Errorf("origin %q is not a GitHub URL cage knows", printable(u))
}

func printResults(env Env, rs []project.Result) {
	tw := tabwriter.NewWriter(env.Stdout, 0, 4, 2, ' ', 0)
	for _, r := range rs {
		repo := r.Repository
		if repo == "" {
			repo = "(project)"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", r.State, repo, r.Check, printable(r.Reason))
	}
	tw.Flush()
}
