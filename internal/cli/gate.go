package cli

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/yagihash/cage/internal/config"
	"github.com/yagihash/cage/internal/gate"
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
	var tok func(context.Context, string) (string, error)
	if *dryRun {
		// Only to read, and nothing is reported: the user's own login,
		// through gh, never the gate App's.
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
			return cache.Token(ctx, token.Request{Role: config.GateRole, Repository: repo, Policy: cfg.TokenPolicy})
		}
	}
	r := &gate.Runner{
		Gate: g,
		GitHub: &gate.GitHub{
			Base: "https://api.github.com", Token: tok, HTTPClient: env.httpClient(),
			App: cfg.App, CIApp: cfg.CI.App, CICheck: cfg.CI.Check,
		},
		Repositories: cfg.GitHub.Repositories,
		Interval:     cfg.IntervalDuration(),
		Log:          newLogger(env.Stderr).With("component", "gate"),
		DryRun:       *dryRun,
		Out:          env.Stdout,
	}
	if *once {
		return r.Round(ctx)
	}
	return r.Run(ctx)
}
