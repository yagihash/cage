package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/yagihash/cage/internal/agent"
	"github.com/yagihash/cage/internal/dispatch"
	"github.com/yagihash/cage/internal/gate"
	"github.com/yagihash/cage/internal/github"
)

// runDispatch is cage dispatch: a thin entry to internal/dispatch, which
// has the loop (ADR-037). Like cage gate and cage review it runs until it is
// stopped, and later cage up runs the same loop with the others.
func runDispatch(ctx context.Context, env Env, args []string) error {
	fs := newFlagSet(env, "dispatch", "cage dispatch", "usage: cage dispatch [--config dispatch.yaml] [--once] [--dry-run]")
	configPath := fs.String("config", "dispatch.yaml", "the dispatcher's configuration file (read again each round)")
	once := fs.Bool("once", false, "do one round and exit")
	dryRun := fs.Bool("dry-run", false, "change nothing in the task store, and take no lock: say what would be done")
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
	cfg, err := dispatch.LoadConfig(path)
	if err != nil {
		return err
	}
	ac, err := agent.LoadConfig(cfg.Agent)
	if err != nil {
		return err
	}
	if ac.HasTasks() && ac.Tasks.Repository != cfg.Repository {
		return fmt.Errorf("%s: repository %s is not the agent's tasks.repository, %s", path, cfg.Repository, ac.Tasks.Repository)
	}
	// The prompt is read at each start of a developer (a later part), so a
	// change takes effect without a restart; reading it here finds a bad
	// path at start.
	if _, err := os.ReadFile(cfg.Prompt); err != nil {
		return err
	}
	if !*dryRun {
		lock, err := dispatch.TakeLock(ac.StateDir())
		if err != nil {
			return err
		}
		defer lock.Release()
	}
	store, err := openStore(ac)
	if err != nil {
		return err
	}
	defer store.Close()
	log := newLogger(env.Stderr).With("component", "dispatch")
	d := &dispatch.Dispatcher{
		Store:   store,
		Config:  func() (dispatch.Config, error) { return dispatch.LoadConfig(path) },
		Reasons: []dispatch.Reason{dispatch.Noop{}, dispatch.CIFailed{}, dispatch.Conflict{}, dispatch.ChangesRequested{}},
		Actor:   dispatch.LogActor{Log: log},
		Notify:  dispatch.LogNotifier{Log: log},
		Busy:    func(name string) (bool, error) { return developerRuns(ac, name) },
		GitHub: github.New(&gate.GitHub{
			Base: "https://api.github.com", Token: ghLoginToken(env), HTTPClient: env.httpClient(),
			CIApp: "github-actions", CICheck: "ci-ok",
		}),
		Repo:   cfg.Repository,
		Log:    log,
		DryRun: *dryRun,
	}
	if *once {
		return d.Round(ctx)
	}
	return d.Run(ctx)
}

// developerRuns reports whether a developer runs in the task: its lock is
// held (ADR-035). A task with no claim directory has none.
func developerRuns(ac agent.Config, name string) (bool, error) {
	if _, err := os.Lstat(filepath.Join(ac.TaskClaims(), name)); errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	f, err := ac.LockTask(name)
	if errors.Is(err, agent.ErrTaskBusy) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	return false, f.Close()
}

// ghLoginToken reads GitHub with the user's own gh login, as the dry runs of
// cage gate and cage review do. It asks gh when a read needs it, and keeps
// the answer for a while.
func ghLoginToken(env Env) func(context.Context, string) (string, error) {
	var mu sync.Mutex
	var tok string
	var at time.Time
	return func(ctx context.Context, _ string) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		if tok != "" && time.Since(at) < 5*time.Minute {
			return tok, nil
		}
		out, err := env.gh(ctx, "auth", "token", "--hostname", "github.com")
		if err != nil {
			return "", fmt.Errorf("gh auth token: %w", err)
		}
		tok, at = strings.TrimSpace(string(out)), time.Now()
		return tok, nil
	}
}
