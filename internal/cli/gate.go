package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/yagihash/cage/internal/agent"
	"github.com/yagihash/cage/internal/config"
	"github.com/yagihash/cage/internal/gate"
	"github.com/yagihash/cage/internal/layout"
	"github.com/yagihash/cage/internal/state"
	"github.com/yagihash/cage/internal/token"
)

// runGate is cage gate: it watches the repositories' open pull requests and
// reports the cage/gate check on each (ADR-029).
func runGate(ctx context.Context, env Env, args []string) error {
	fs := newFlagSet(env, "gate", "cage gate", "usage: cage gate [--config gate.yaml] [--once] [--dry-run]")
	configPath := fs.String("config", "gate.yaml", "the gate configuration file")
	once := fs.Bool("once", false, "do one round and exit")
	dryRun := fs.Bool("dry-run", false, "print the decisions instead of reporting them; read with the user's gh login (only to read)")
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
	cfg, err := gate.LoadConfig(path)
	if err != nil {
		return err
	}
	project, err := cfg.ProjectPolicy()
	if err != nil {
		return err
	}
	g, err := gate.New(ctx, gate.Who{User: cfg.User, Reviewer: cfg.ReviewerLogin()}, project)
	if err != nil {
		return err
	}
	// The merge token is its own, with its own client: the gate App's token
	// never merges, and the merge token never reports a check
	// (ADR-20261204T133125Z-6d536242).
	var tok, mergeTok func(context.Context, string) (string, error)
	if *dryRun {
		// Only to read, and nothing is reported or merged: the user's own
		// login, through gh, never the gate App's.
		out, err := env.gh(ctx, "auth", "token", "--hostname", "github.com")
		if err != nil {
			return fmt.Errorf("gh auth token: %w", err)
		}
		user := strings.TrimSpace(string(out))
		tok = func(context.Context, string) (string, error) { return user, nil }
		mergeTok = func(context.Context, string) (string, error) { return "", errors.New("a dry run merges nothing") }
	} else {
		cache, err := newTokenCache(ctx, env, &cfg.GitHub)
		if err != nil {
			return err
		}
		tok = func(ctx context.Context, repo string) (string, error) {
			return cache.Token(ctx, token.Request{Role: config.GateRole, Repository: repo, Policy: cfg.TokenPolicy})
		}
		mergeTok = func(ctx context.Context, repo string) (string, error) {
			return cache.Token(ctx, token.Request{Role: config.MergeRole, Repository: repo, Policy: cfg.MergePolicy})
		}
	}
	var merger *gate.GitHub
	if cfg.MergePolicy != "" {
		merger = &gate.GitHub{Base: "https://api.github.com", Token: mergeTok, HTTPClient: env.httpClient()}
	}
	r := &gate.Runner{
		Gate: g,
		GitHub: &gate.GitHub{
			Base: "https://api.github.com", Token: tok, HTTPClient: env.httpClient(),
			App: cfg.App, CIApp: cfg.CI.App, CICheck: cfg.CI.Check, Reactions: true,
		},
		Merger:       merger,
		Repositories: cfg.GitHub.Repositories,
		Interval:     cfg.IntervalDuration(),
		Log:          newLogger(env.Stderr).With("component", "gate"),
		DryRun:       *dryRun,
		Out:          env.Stdout,
	}
	if cfg.Tasks == "" && !*dryRun {
		// The gate's records are in the state store
		// (ADR-066): without one, it does not start.
		return errors.New("the gate needs the project's state store: set tasks in gate.yaml (cage up does)")
	}
	if cfg.Tasks != "" {
		ac, err := agent.LoadConfig(cfg.Tasks)
		if err != nil {
			return err
		}
		r.Tasks = gateTasks(ac)
		if !*dryRun {
			st, err := state.OpenForGate(ac.StateDir())
			if err != nil {
				return err
			}
			defer st.Close()
			r.Records = st
			if len(cfg.Stops) > 0 {
				// What a gate stopped hard (no deferred removal) left behind.
				if err := agent.RemoveAll(stopCheckouts(ac)); err != nil {
					return err
				}
				cs := &gate.CommandStops{
					Commands: cfg.Stops, Repo: ac.Tasks.Repository, Records: st, Log: r.Log,
					// The branch the checkout has (taskBase), not GitHub's default.
					MainHead: func(ctx context.Context) (string, error) {
						return r.GitHub.BranchHead(ctx, ac.Tasks.Repository, taskBase)
					},
					Checkout: stopCheckout(ac, ghLoginToken(env)),
				}
				r.Stops = append(r.Stops, cs)
				// The runs end before the store closes.
				defer cs.Close()
				if *once {
					// One round decides on results: the commands run first.
					if _, err := cs.Stops(ctx); err != nil {
						return err
					}
					cs.Wait()
				}
			}
		} else if len(cfg.Stops) > 0 {
			r.Log.Info("a dry run runs no stop commands")
		}
	}
	if *once {
		return r.Round(ctx)
	}
	return r.Run(ctx)
}

// gateTasks reads, for the gate, the task of pull request number's branch from the state store
// of ac's project, which it opens read-only for each read: the gate never
// writes it, and a store not there yet is an error, so that a task's pull
// request is not passed unread. Only a branch of the project's own
// repository, not a fork's, is a task's.
func gateTasks(ac agent.Config) func(ctx context.Context, repo, headRepo, branch string, number int) (*gate.TaskState, error) {
	return func(ctx context.Context, repo, headRepo, branch string, number int) (*gate.TaskState, error) {
		name, ok := agent.TaskOfBranch(branch)
		if !ok || !strings.EqualFold(repo, ac.Tasks.Repository) || !strings.EqualFold(headRepo, repo) {
			return nil, nil
		}
		s, err := state.OpenReadOnly(ac.StateDir())
		if err != nil {
			return nil, err
		}
		defer s.Close()
		t, err := s.Get(ctx, name)
		if errors.Is(err, state.ErrNotFound) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		return &gate.TaskState{Started: t.State == state.Running || t.State == state.PROpen || t.State == state.ReviewStuck, ReadyHead: t.ReadyHeadOf(number, branch)}, nil
	}
}

// stopCheckouts is the directory of the stop commands' checkouts.
func stopCheckouts(ac agent.Config) string { return filepath.Join(ac.StateDir(), "gate-stops") }

// stopCheckout makes, for a stop command, a clone of main from the
// project's base clone, at commit sha (ADR-064). It reads GitHub with the
// user's gh login, as the planner's clone does: the commands run as the
// user.
func stopCheckout(ac agent.Config, tok func(context.Context, string) (string, error)) func(ctx context.Context, name, sha string) (string, func(), error) {
	return func(ctx context.Context, name, sha string) (string, func(), error) {
		if !commitPattern.MatchString(sha) {
			return "", nil, fmt.Errorf("%q is not a commit", sha)
		}
		parent := stopCheckouts(ac)
		if err := layout.EnsurePrivateDir(parent); err != nil {
			return "", nil, err
		}
		tmp, err := os.MkdirTemp(parent, name+"-")
		if err != nil {
			return "", nil, err
		}
		remove := func() { agent.RemoveAll(tmp) }
		dest := filepath.Join(tmp, "main")
		repo := ac.Tasks.Repository
		if err := cloneOfMain(ctx, repo, ac.Tasks.Base, dest, "", func(ctx context.Context) (string, error) { return tok(ctx, repo) }); err != nil {
			remove()
			return "", nil, err
		}
		g, err := newSafeGit(ctx, dest)
		if err == nil {
			_, err = g.run(nil, "checkout", "--quiet", "--detach", sha)
		}
		if err != nil {
			remove()
			return "", nil, fmt.Errorf("checking %s out: %w", sha, err)
		}
		return dest, remove, nil
	}
}
