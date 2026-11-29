package cli

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/yagihash/cage/internal/agent"
	"github.com/yagihash/cage/internal/gate"
	"github.com/yagihash/cage/internal/gitcheck"
	"github.com/yagihash/cage/internal/review"
	"github.com/yagihash/cage/internal/token"
)

// runReview is cage review: it starts the reviewer agent, in its sandbox,
// on each pull request that waits for its review (ADR-029). It is a process
// apart from cage gate.
// reviewWaitDelay is how long cage review waits for cage agent run to end
// after SIGTERM before it kills it. agent.KillAfter must be shorter, so cage
// agent run kills the agent's group itself and nothing is left behind
// (ADR-034); a test holds the two apart.
const reviewWaitDelay = time.Minute

func runReview(ctx context.Context, env Env, args []string) error {
	if sub, rest := subcommand(args); sub == "follow-ups" {
		return runFollowUps(ctx, env, rest)
	}
	fs := newFlagSet(env, "review", "cage review", "usage: cage review [--config review.yaml] [--once] [--dry-run] | cage review follow-ups [--config review.yaml] [--state open|closed|all]")
	configPath := fs.String("config", "review.yaml", "the review configuration file")
	once := fs.Bool("once", false, "do one round and exit")
	dryRun := fs.Bool("dry-run", false, "print the pull requests that wait for the reviewer and start nothing; read with the user's gh login")
	if err := parseAll(fs, args); err != nil {
		return err
	}
	path := *configPath
	if !filepath.IsAbs(path) {
		wd, err := env.Getwd()
		if err != nil {
			return err
		}
		path = filepath.Join(wd, path)
	}
	cfg, err := review.LoadConfig(path)
	if err != nil {
		return err
	}
	ac, err := agent.LoadConfig(cfg.Agent)
	if err != nil {
		return err
	}
	// The prompt is read at each launch, so a change takes effect without
	// starting cage review again; reading it here finds a bad path at start.
	if _, err := os.ReadFile(cfg.Prompt); err != nil {
		return err
	}
	var tok func(context.Context, string) (string, error)
	if *dryRun {
		out, err := env.gh(ctx, "auth", "token", "--hostname", "github.com")
		if err != nil {
			return fmt.Errorf("gh auth token: %w", err)
		}
		user := strings.TrimSpace(string(out))
		tok = func(context.Context, string) (string, error) { return user, nil }
	} else {
		cache, err := newTokenCache(ctx, env, &cfg.GitHub)
		if err != nil {
			return err
		}
		tok = func(ctx context.Context, repo string) (string, error) {
			return cache.Token(ctx, token.Request{Role: cfg.Role, Repository: repo, Policy: cfg.TokenPolicy})
		}
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	log := newLogger(env.Stderr).With("component", "review")
	gh := &gate.GitHub{
		Base: "https://api.github.com", Token: tok, HTTPClient: env.httpClient(),
		CIApp: cfg.CI.App, CICheck: cfg.CI.Check,
	}
	w := &review.Watcher{
		GitHub:       gh,
		Repositories: cfg.GitHub.Repositories,
		Reviewer:     cfg.Reviewer,
		User:         cfg.User,
		HandOver: func(ctx context.Context, t review.Target) error {
			if err := gh.Comment(ctx, t.Repo, t.N, t.Head, review.AskUserMarker+"\nThe reviewer requested changes on several head commits in a row, so cage review has stopped it on this pull request (ADR-031). The user decides how to go on: a comment or a review of the user's starts the reviewer again. Since the user's review is requested, the gate also waits for the user's approval of the head, as for any review the reviewer asks the user for (ADR-029).\n\n🤖 Posted by cage review"); err != nil {
				return err
			}
			// The user's own pull request cannot be asked about; the
			// comment above is enough.
			if err := gh.RequestReview(ctx, t.Repo, t.N, cfg.User); err != nil {
				log.Warn("cannot ask the user for a review", "pr", t.String(), "err", err)
			}
			return nil
		},
		Interval: cfg.IntervalDuration(),
		Log:      log,
		DryRun:   *dryRun,
		Out:      env.Stdout,
		Launch: func(ctx context.Context, t review.Target) (bool, error) {
			prompt, err := os.ReadFile(cfg.Prompt)
			if err != nil {
				return true, err // counted as a try: it will not mend itself
			}
			var blocking []gate.LineComment
			if t.HasPrevious && t.Previous.State == "CHANGES_REQUESTED" {
				if blocking, err = gh.ReviewComments(ctx, t.Repo, t.N, t.Previous.ReviewID); err != nil {
					return false, err // a read: tried again next round
				}
			}
			if err := checkOut(ctx, ac.Worktree, t, tok); err != nil {
				return false, err
			}
			logPath, err := launchReviewer(ctx, self, cfg, string(prompt), cfg.Task(t, blocking), t, env)
			if err != nil {
				return true, err
			}
			// The review is made; a failure to keep its follow-ups is
			// logged and does not make it a failed try.
			if err := recordFollowUps(ctx, gh, cfg.FollowUps, logPath, t); err != nil {
				log.Warn("cannot keep the follow-ups", "pr", t.String(), "err", err)
			}
			return true, nil
		},
	}
	if *once {
		return w.Round(ctx)
	}
	return w.Run(ctx)
}

// plainScopes checks git config --list --show-scope --name-only: every key
// git reads, but for the command line's -c, is a plain clone's.
func plainScopes(list string) error { return plainScopesOf(list, "the reviewer's worktree") }

func plainScopesOf(list, what string) error { return scopesOf(list, what, gitcheck.PlainCloneKey) }

// scopesOf refuses a key keyOK does not allow, from any scope but the
// command line (cage's own -c).
func scopesOf(list, what string, keyOK func(string) bool) error {
	for _, line := range strings.Split(list, "\n") {
		scope, key, _ := strings.Cut(line, "\t")
		if scope == "command" || key == "" {
			continue
		}
		if !keyOK(key) {
			return fmt.Errorf("%s config sets %s (%s): refused (ADR-028)", what, key, scope)
		}
	}
	return nil
}

// checkOut puts the reviewer's worktree at t's head, fetched from GitHub
// (pull/N/head), checked out detached, with nothing left of an earlier
// review. The agent can write the worktree, so git runs as ADR-028 says:
// without the user's or the system's config, with no hooks, fsmonitor or
// ssh command, and only when every config key git reads (the worktree's
// config.worktree too) is one a plain clone has. token reads the
// repository, for a private one; it reaches git through the environment,
// not the command line.
func checkOut(ctx context.Context, worktree string, t review.Target, token func(context.Context, string) (string, error)) error {
	// What goes on git's command line from outside is the repository (the
	// config), the number and the head (GitHub's answer): none may look
	// like an option.
	if !commitPattern.MatchString(t.Head) || !repoPattern.MatchString(t.Repo) || t.N <= 0 {
		return fmt.Errorf("%s: not a pull request's head to check out", t)
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	g, err := newSafeGit(ctx, worktree)
	if err != nil {
		return err
	}
	git := g.run
	// Every key git reads here (see checkConfig).
	if err := g.checkConfig("the reviewer's worktree"); err != nil {
		return err
	}
	tok, err := token(ctx, t.Repo)
	if err != nil {
		return err
	}
	auth := "Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+tok))
	authEnv := []string{"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http.https://github.com/.extraHeader", "GIT_CONFIG_VALUE_0=" + auth}
	url := "https://github.com/" + t.Repo + ".git"
	if _, err := git(authEnv, "fetch", "--quiet", "--no-tags", "--no-write-fetch-head", url, fmt.Sprintf("+refs/pull/%d/head:refs/cage/review", t.N)); err != nil {
		return err
	}
	got, err := git(nil, "rev-parse", "--verify", "refs/cage/review^{commit}")
	if err != nil {
		return err
	}
	if got != t.Head {
		return fmt.Errorf("%s moved to %.12s: reviewed next round", t, got)
	}
	for _, args := range [][]string{{"reset", "--quiet", "--hard"}, {"clean", "-q", "-f", "-d", "-x"}, {"checkout", "--quiet", "--detach", t.Head}} {
		if _, err := git(nil, args...); err != nil {
			return err
		}
	}
	return nil
}

var (
	commitPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)
	repoPattern   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9._-]+$`)
)

// launchReviewer runs cage agent run for the reviewer's role, as a child
// process, and keeps its result in the log directory. It ends the agent
// when the review takes longer than the timeout.
func launchReviewer(ctx context.Context, self string, cfg review.Config, prompt, task string, t review.Target, env Env) (string, error) {
	if err := os.MkdirAll(cfg.LogDir, 0o700); err != nil {
		return "", err
	}
	name := fmt.Sprintf("%s-%d-%.12s-%s.json", strings.ReplaceAll(t.Repo, "/", "-"), t.N, t.Head, time.Now().UTC().Format("20060102T150405Z"))
	logPath := filepath.Join(cfg.LogDir, name)
	out, err := os.OpenFile(logPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	defer out.Close()
	ctx, cancel := context.WithTimeout(ctx, cfg.TimeoutDuration())
	defer cancel()
	cmd := exec.CommandContext(ctx, self, "agent", "run", "--config", cfg.Agent, "--role", cfg.Role, "--",
		"--append-system-prompt", prompt, "--output-format", "json", "-p", task)
	// Its own process group: on the timeout, SIGTERM goes to claude as well,
	// and whatever is left of the group after the run is killed, so no
	// reviewer outlives its launch and two never share the worktree.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	cmd.WaitDelay = reviewWaitDelay
	cmd.Stdout, cmd.Stderr = out, env.Stderr
	err = cmd.Run()
	if cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return "", fmt.Errorf("the review took longer than %s: %w", cfg.TimeoutDuration(), err)
		}
		return "", err
	}
	return logPath, nil
}

// recordFollowUps reads the reviewer's report (the result in its JSON
// output at logPath), takes the follow-ups section from it, and appends
// the items, with the pull request's state now, to the follow-ups file.
func recordFollowUps(ctx context.Context, gh *gate.GitHub, file, logPath string, t review.Target) error {
	out, err := os.ReadFile(logPath)
	if err != nil {
		return err
	}
	report, err := review.ResultText(out)
	if err != nil {
		return err
	}
	if !strings.Contains(report, review.FollowUpsMarker) {
		return errors.New("the report has no follow-ups section")
	}
	state, err := gh.State(ctx, t.Repo, t.N)
	if err != nil {
		return err
	}
	return review.Append(file, review.RecordsOf(report, t, state, time.Now()))
}

// runFollowUps is cage review follow-ups: the findings the reviewer left
// for later (ADR-031), until cage's tasks hold them (ADR-014). It reads the
// file cage review appends them to; the latest review of each pull request
// counts.
func runFollowUps(_ context.Context, env Env, args []string) error {
	const usage = "usage: cage review follow-ups [--config review.yaml] [--state open|closed|all]"
	fs := newFlagSet(env, "review", "cage review follow-ups", usage)
	configPath := fs.String("config", "review.yaml", "the review configuration file")
	state := fs.String("state", "all", "which pull requests, by their state when last reviewed: open, closed (merged too) or all")
	if err := parseAll(fs, args); err != nil {
		return err
	}
	var states []string
	switch *state {
	case "all":
	case "open":
		states = []string{gate.StateOpen}
	case "closed":
		states = []string{gate.StateMerged, gate.StateClosed}
	default:
		fmt.Fprintf(env.Stderr, "cage review follow-ups: --state must be open, closed or all, not %q\n", *state)
		fs.Usage()
		return exitCode(2)
	}
	path := *configPath
	if !filepath.IsAbs(path) {
		wd, err := env.Getwd()
		if err != nil {
			return err
		}
		path = filepath.Join(wd, path)
	}
	cfg, err := review.LoadConfig(path)
	if err != nil {
		return err
	}
	recs, bad, err := review.ReadRecords(cfg.FollowUps)
	if err != nil {
		return err
	}
	if bad > 0 {
		fmt.Fprintf(env.Stderr, "cage review follow-ups: skipped %d unreadable lines of %s\n", bad, cfg.FollowUps)
	}
	items := review.LatestRecords(recs, states...)
	for _, r := range items {
		fmt.Fprintf(env.Stdout, "%s#%d\t%s\n", r.Repo, r.N, r.Item)
	}
	fmt.Fprintf(env.Stderr, "%d follow-ups\n", len(items))
	return nil
}
