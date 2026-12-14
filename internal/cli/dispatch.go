package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/yagihash/cage/internal/agent"
	"github.com/yagihash/cage/internal/dispatch"
	"github.com/yagihash/cage/internal/gate"
	"github.com/yagihash/cage/internal/github"
	"github.com/yagihash/cage/internal/notice"
	"github.com/yagihash/cage/internal/state"
)

// runDispatch is cage dispatch: a thin entry to internal/dispatch, which
// has the loop. Like cage gate and cage review it runs until it is
// stopped, and later cage up runs the same loop with the others.
func runDispatch(ctx context.Context, env Env, args []string) error {
	fs := newFlagSet(env, "dispatch", "cage dispatch", "usage: cage dispatch [--config dispatch.yaml] [--once] [--dry-run]")
	configPath := fs.String("config", "dispatch.yaml", "the dispatcher's configuration file (read again each round)")
	once := fs.Bool("once", false, "do one round and exit")
	dryRun := fs.Bool("dry-run", false, "change nothing in the state store, and take no lock: say what would be done")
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
	// The prompt is read at each start of a developer, so a change of its
	// text takes effect without a restart; reading it here finds a bad path
	// at start.
	if _, err := os.ReadFile(cfg.Prompt); err != nil {
		return err
	}
	var store *state.Store
	if *dryRun {
		// A dry run changes nothing: it does not make or upgrade the store.
		store, err = state.OpenReadOnly(ac.StateDir())
	} else {
		var lock *dispatch.Lock
		if lock, err = dispatch.TakeLock(ac.StateDir()); err != nil {
			return err
		}
		defer lock.Release()
		store, err = openStore(ac)
	}
	if err != nil {
		return err
	}
	defer store.Close()
	// The log and the developers' stderr go to one writer, one at a time.
	stderr := &lockedWriter{w: env.Stderr}
	log := newLogger(stderr).With("component", "dispatch")
	busy := func(name string) (bool, error) { return developerRuns(ac, name) }
	gh := github.New(&gate.GitHub{
		Base: "https://api.github.com", Token: ghLoginToken(env), HTTPClient: env.httpClient(),
		CIApp: cfg.CI.App, CICheck: cfg.CI.Check, Log: log,
	})
	// The CI's settings are fixed at start (dispatch.Config's fixed).
	gh.CIWorkflow = cfg.CIWorkflowPath()
	var actor dispatch.Actor = dispatch.LogActor{Log: log}
	dispatchBusy := busy
	if !*dryRun {
		a := &AgentActor{
			LogActor: dispatch.LogActor{Log: log}, Store: store, Agent: ac,
			AgentYAML: cfg.Agent, Prompt: cfg.Prompt, Cage: env.Cage, Stderr: stderr, Busy: busy,
			GitHub: gh, Repo: cfg.Repository,
		}
		actor = a
		// A task the actor has a run for is busy, even in the moment between
		// two of its runs when no lock is held.
		dispatchBusy = func(name string) (bool, error) {
			if a.Running(name) {
				return true, nil
			}
			return busy(name)
		}
	}
	d := &dispatch.Dispatcher{
		Store:     store,
		Config:    func() (dispatch.Config, error) { return dispatch.LoadConfig(path) },
		Reviewer:  cfg.ReviewerLogin(),
		Developer: cfg.DeveloperLogin(),
		User:      cfg.User,
		Actor:     actor,
		// The same file as layout.Notices(), which cage notices reads: cage up
		// gives the agents data_dir = the project's layout base (AgentDataDir).
		Notify:   dispatch.FileNotifier{LogNotifier: dispatch.LogNotifier{Log: log}, Path: filepath.Join(ac.StateDir(), notice.File)},
		Busy:     dispatchBusy,
		Pulls:    gh,
		PullsDir: ac.StateDir(),
		Sessions: filepath.Join(ac.StateDir(), "sessions"),
		Probe:    usageProbe(cfg.Agent),
		Cleaner:  taskCleaner{agent: ac, store: store},
		GitHub:   gh,
		Repo:     cfg.Repository,
		Log:      log,
		DryRun:   *dryRun,
	}
	if cfg.EventsOn() && !*dryRun {
		d.Events = &dispatch.Events{Source: ghEvents{env: env}, Repo: cfg.Repository, Log: log}
	}
	if a, ok := actor.(*AgentActor); ok {
		a.Ended = d.Ended
		// A pause file left by a cage that died as it stopped would pause
		// the developers this one starts.
		if err := a.unpause(); err != nil {
			return err
		}
	}
	if cfg.Planner != "" {
		// The planner's stderr goes through the dispatcher's writer, one
		// line at a time with the rest.
		penv := env
		penv.Stderr = stderr
		d.Plan = dispatch.NewPlan(cliPlanner{cfg: cfg, base: ac.Tasks.Base, env: penv, logs: filepath.Join(ac.StateDir(), "planner")}, cfg.Goals)
		// The planner started ends, and its answer is written, before the
		// store is closed.
		defer d.WaitPlans()
	}
	if cfg.Report != nil && !*dryRun {
		// The report's timer is set from the settings; a dry run changes
		// nothing, and starts no report.
		if d.Report, err = newReport(ctx, env, cfg, ac.Tasks.Base, ac.StateDir(), log); err != nil {
			return err
		}
		defer d.WaitReports()
	}
	if !*dryRun {
		if err := d.ArmReport(ctx); err != nil {
			return err
		}
	}
	if a, ok := actor.(*AgentActor); ok {
		// The developers started or woken end, and their sessions are
		// kept, before the store is closed; at a second stop signal, they
		// are stopped. Deferred last, it runs first: what it says of the
		// wait does not wait for the planner.
		defer a.WaitOrStop(ctx, stopNow(ctx))
	}
	if *once {
		return d.Round(ctx)
	}
	return d.Run(ctx)
}

// developerRuns reports whether a developer runs in the task: its lock is
// held. A task with no claim directory has none. The look does not
// make a developer that starts at the same time fail (agent.TaskLocked).
func developerRuns(ac agent.Config, name string) (bool, error) {
	if _, err := os.Lstat(filepath.Join(ac.TaskClaims(), name)); errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return ac.TaskLocked(name)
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

// lockedWriter makes the writes of many goroutines one at a time.
type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}
