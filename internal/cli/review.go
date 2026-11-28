package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/yagihash/cage/internal/agent"
	"github.com/yagihash/cage/internal/gate"
	"github.com/yagihash/cage/internal/review"
	"github.com/yagihash/cage/internal/token"
)

// runReview is cage review: it starts the reviewer agent, in its sandbox,
// on each pull request that waits for its review (ADR-029). It is a process
// apart from cage gate.
func runReview(ctx context.Context, env Env, args []string) error {
	fs := newFlagSet(env, "review", "cage review", "usage: cage review [--config review.yaml] [--once] [--dry-run]")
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
	prompt, err := os.ReadFile(cfg.Prompt)
	if err != nil {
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
	w := &review.Watcher{
		GitHub: &gate.GitHub{
			Base: "https://api.github.com", Token: tok, HTTPClient: env.httpClient(),
			CIApp: "github-actions", CICheck: "ci-ok",
		},
		Repositories: cfg.GitHub.Repositories,
		Reviewer:     cfg.Reviewer,
		Interval:     cfg.IntervalDuration(),
		Log:          log,
		DryRun:       *dryRun,
		Out:          env.Stdout,
		Launch: func(ctx context.Context, t review.Target) error {
			if err := checkOut(ctx, ac.Worktree, t); err != nil {
				return err
			}
			return launchReviewer(ctx, self, cfg, string(prompt), t, env)
		},
	}
	if *once {
		return w.Round(ctx)
	}
	return w.Run(ctx)
}

// checkOut puts the reviewer's worktree at t's head: fetched from origin
// (pull/N/head), checked out detached, with nothing left of an earlier
// review. It runs outside the sandbox, with the user's git.
func checkOut(ctx context.Context, worktree string, t review.Target) error {
	git := func(args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, "git", append([]string{"-C", worktree}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
		out, err := cmd.CombinedOutput()
		if err != nil {
			return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
		}
		return strings.TrimSpace(string(out)), nil
	}
	if _, err := git("fetch", "--quiet", "--no-tags", "origin", fmt.Sprintf("+refs/pull/%d/head:refs/cage/review", t.N)); err != nil {
		return err
	}
	got, err := git("rev-parse", "--verify", "refs/cage/review^{commit}")
	if err != nil {
		return err
	}
	if got != t.Head {
		return fmt.Errorf("%s moved to %.12s: reviewed next round", t, got)
	}
	for _, args := range [][]string{{"reset", "--quiet", "--hard"}, {"clean", "-q", "-f", "-d", "-x"}, {"checkout", "--quiet", "--detach", t.Head}} {
		if _, err := git(args...); err != nil {
			return err
		}
	}
	return nil
}

// launchReviewer runs cage agent run for the reviewer's role, as a child
// process, and keeps its result in the log directory. It ends the agent
// (SIGTERM, which cage agent run passes on) when the review takes longer
// than the timeout.
func launchReviewer(ctx context.Context, self string, cfg review.Config, prompt string, t review.Target, env Env) error {
	if err := os.MkdirAll(cfg.LogDir, 0o700); err != nil {
		return err
	}
	name := fmt.Sprintf("%s-%d-%.12s-%s.json", strings.ReplaceAll(t.Repo, "/", "-"), t.N, t.Head, time.Now().UTC().Format("20060102T150405Z"))
	out, err := os.OpenFile(filepath.Join(cfg.LogDir, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer out.Close()
	ctx, cancel := context.WithTimeout(ctx, cfg.TimeoutDuration())
	defer cancel()
	cmd := exec.CommandContext(ctx, self, "agent", "run", "--config", cfg.Agent, "--role", cfg.Role, "--",
		"--append-system-prompt", prompt, "--output-format", "json", "-p", cfg.Task(t))
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = time.Minute
	cmd.Stdout, cmd.Stderr = out, env.Stderr
	if err := cmd.Run(); err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return fmt.Errorf("the review took longer than %s: %w", cfg.TimeoutDuration(), err)
		}
		return err
	}
	return nil
}
