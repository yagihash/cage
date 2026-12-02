package cli

import (
	"context"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/yagihash/cage/internal/agent"
	"github.com/yagihash/cage/internal/config"
	"github.com/yagihash/cage/internal/gate"
	"github.com/yagihash/cage/internal/gitcheck"
	"github.com/yagihash/cage/internal/layout"
	"github.com/yagihash/cage/internal/review"
	"github.com/yagihash/cage/internal/state"
	"github.com/yagihash/cage/internal/token"
)

// reviewWaitDelay is how long cage review waits for cage agent run to end
// after SIGTERM before it kills it. agent.KillAfter must be shorter, so cage
// agent run kills the agent's group itself and nothing is left behind
// (ADR-034); a test holds the two apart.
const reviewWaitDelay = time.Minute

// runReview is cage review: it starts the reviewer agent, in its sandbox,
// on each pull request that waits for its review (ADR-029). It is a process
// apart from cage gate.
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
	// Each pull request is reviewed in a worktree of its own, made like a
	// task's (ADR-038).
	if !ac.HasTasks() {
		return fmt.Errorf("%s has no tasks: section (repository and base), which the reviewer's worktrees are made from (ADR-038)", cfg.Agent)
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
	self, err := env.self()
	if err != nil {
		return err
	}
	log := newLogger(env.Stderr).With("component", "review")
	gh := &gate.GitHub{
		Base: "https://api.github.com", Token: tok, HTTPClient: env.httpClient(),
		CIApp: cfg.CI.App, CICheck: cfg.CI.Check, Log: log,
	}
	var made sync.Mutex // the base clone takes one fetch at a time
	parallel := cfg.Parallel
	w := &review.Watcher{
		GitHub:       gh,
		Repositories: cfg.GitHub.Repositories,
		Reviewer:     cfg.ReviewerLogin(),
		User:         cfg.User,
		GaveUp: func(ctx context.Context, t review.Target) (bool, error) {
			return gaveUp(ctx, ac, t, *dryRun)
		},
		// The store says it, and the dispatcher tells the user. No review is
		// asked of the user on GitHub: one asked by the reviewer's App makes
		// the gate want the user's approval for good (ADR-029).
		GiveUp: func(ctx context.Context, t review.Target) error { return giveUp(ctx, ac, t) },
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
		// review.yaml is read again for it at every round; a file that
		// does not load keeps the number in use.
		Parallel: func() int {
			c, err := review.LoadConfig(path)
			if err != nil {
				log.Warn("cannot read review.yaml again; keeping the number of reviewers", "parallel", parallel, "err", err)
				return parallel
			}
			if c.Parallel != parallel {
				log.Info("the number of reviewers changed", "was", parallel, "now", c.Parallel)
				parallel = c.Parallel
			}
			return parallel
		},
		Cleanup: func(ctx context.Context, repo string, keep func(int) bool) {
			if err := cleanReviews(ctx, ac, gh, repo, keep, log); err != nil {
				log.Warn("cannot remove the worktrees of ended pull requests", "repo", repo, "err", err)
			}
			if err := endFollowUps(ctx, gh, cfg.FollowUps, repo, keep); err != nil {
				log.Warn("cannot record the end of pull requests with follow-ups", "repo", repo, "err", err)
			}
		},
		Log:    log,
		DryRun: *dryRun,
		Out:    env.Stdout,
		Launch: func(ctx context.Context, t review.Target) (bool, error) {
			// The review task first: a try is counted only with it, which
			// keeps what cage review gives up on.
			made.Lock()
			name, err := reviewTask(ctx, ac, t, tok)
			made.Unlock()
			if err != nil {
				return false, err
			}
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
			if err := checkOut(ctx, ac.TaskWorktree(name), t, tok); err != nil {
				return false, err
			}
			logPath, err := launchReviewer(ctx, self, cfg, name, string(prompt), cfg.Task(t, blocking), t, env)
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

// launchReviewer runs cage agent run for the reviewer's role, in the task
// that is the pull request's (its worktree and generated files, apart from
// every other pull request's), as a child process, and keeps its result in the log directory. It ends the agent
// when the review takes longer than the timeout.
func launchReviewer(ctx context.Context, self string, cfg review.Config, taskName, prompt, task string, t review.Target, env Env) (string, error) {
	if err := os.MkdirAll(cfg.LogDir, 0o700); err != nil {
		return "", err
	}
	file := fmt.Sprintf("%s-%d-%.12s-%s.json", strings.ReplaceAll(t.Repo, "/", "-"), t.N, t.Head, time.Now().UTC().Format("20060102T150405Z"))
	logPath := filepath.Join(cfg.LogDir, file)
	out, err := os.OpenFile(logPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	defer out.Close()
	ctx, cancel := context.WithTimeout(ctx, cfg.TimeoutDuration())
	defer cancel()
	cmd := exec.CommandContext(ctx, self, "agent", "run", "--config", cfg.Agent, "--role", cfg.Role, "--task", taskName, "--",
		"--append-system-prompt", prompt, "--output-format", "json", "-p", task)
	// Its own process group: on the timeout, SIGTERM goes to claude as well,
	// and whatever is left of the group after the run is killed, so no
	// reviewer outlives its launch and two never share the worktree.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	cmd.WaitDelay = reviewWaitDelay
	// The reviewer's stderr is logged a line a record, as cage's logs are.
	lines := newLineLog(newLogger(env.Stderr).With("component", "reviewer", "task", taskName, "stream", "stderr"))
	defer lines.Close()
	cmd.Stdout, cmd.Stderr = out, lines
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

// followUpsFile is the follow-ups file: review.yaml's, or, in a project
// directory without --config, the project's, as cage task finds its store.
func followUpsFile(env Env, configPath string, explicit bool) (string, error) {
	if !explicit || !filepath.IsAbs(configPath) {
		wd, err := env.Getwd()
		if err != nil {
			return "", err
		}
		if !filepath.IsAbs(configPath) {
			configPath = filepath.Join(wd, configPath)
		}
		if !explicit {
			if file, ok, err := projectFollowUps(wd, configPath); ok || err != nil {
				return file, err
			}
		}
	}
	cfg, err := review.LoadConfig(configPath)
	if err != nil {
		return "", err
	}
	return cfg.FollowUps, nil
}

// projectFollowUps is the follow-ups file of the project in wd, and false
// if wd is no project directory.
func projectFollowUps(wd, configPath string) (string, bool, error) {
	_, err := os.Lstat(filepath.Join(wd, config.ProjectFile))
	if errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	// Both here: which file is meant cannot be told.
	if _, err := os.Lstat(configPath); err == nil {
		return "", false, fmt.Errorf("%s and %s are both here: give --config %s for its follow-ups, or move it away for the project's", config.ProjectFile, filepath.Base(configPath), filepath.Base(configPath))
	}
	w, err := config.Load(wd)
	if err != nil {
		return "", false, fmt.Errorf("%w (give --config for a review.yaml)", err)
	}
	if err := layout.CheckRoot(); err != nil {
		return "", false, err
	}
	l, err := layout.For(w.Project.Name)
	if err != nil {
		return "", false, err
	}
	return l.FollowUps(), true, nil
}

// endFollowUps keeps the follow-ups' pull request states up to date
// (ADR-20261201T182203Z-e385771a): for each pull request of repo whose
// latest review listed items, it adds an Ended record with GitHub's state
// when the records say open but keep does not name it (it is no longer
// open), and one that says open when the records say it ended but keep
// names it (reopened). A pull request GitHub does not find is closed for
// the records. One that cannot be read is tried again next round; at the
// rate limit, the rest wait for the next round.
func endFollowUps(ctx context.Context, gh *gate.GitHub, file, repo string, keep func(int) bool) error {
	if file == "" || ctx.Err() != nil {
		return nil
	}
	recs, _, err := review.ReadRecords(file)
	if err != nil {
		return err
	}
	var add []review.Record
	var errs []error
	stamp := func(p review.PullState) time.Time {
		// After the latest record, even if the clock went back.
		now := time.Now().UTC()
		if !now.After(p.Last) {
			now = p.Last.Add(time.Nanosecond)
		}
		return now
	}
	for _, p := range review.Pulls(recs, repo) {
		if ctx.Err() != nil {
			break
		}
		open := p.State == gate.StateOpen
		switch {
		case open && !keep(p.N):
			st, err := gh.State(ctx, repo, p.N)
			if gate.IsNotFound(err) {
				st, err = gate.StateClosed, nil
			}
			var limit *gate.RateLimitError
			if errors.As(err, &limit) {
				errs = append(errs, err)
				goto done
			}
			if err != nil {
				errs = append(errs, fmt.Errorf("#%d: %w", p.N, err))
				continue
			}
			if st == gate.StateMerged || st == gate.StateClosed {
				add = append(add, review.Record{Repo: repo, N: p.N, State: st, Time: stamp(p), Ended: true})
			}
		case !open && keep(p.N):
			add = append(add, review.Record{Repo: repo, N: p.N, State: gate.StateOpen, Time: stamp(p), Ended: true})
		}
	}
done:
	if len(add) > 0 {
		errs = append(errs, review.Append(file, add))
	}
	return errors.Join(errs...)
}

// runFollowUps is cage review follow-ups: the findings the reviewer left
// for later (ADR-031), until cage's tasks hold them (ADR-014). It reads the
// file cage review appends them to; the latest review of each pull request
// counts.
func runFollowUps(_ context.Context, env Env, args []string) error {
	const usage = "usage: cage review follow-ups [--config review.yaml] [--state open|closed|all] (in a project directory, the project's follow-ups without --config)"
	fs := newFlagSet(env, "review", "cage review follow-ups", usage)
	configPath := fs.String("config", "review.yaml", "the review configuration file; in a project directory, without it, the project's follow-ups")
	state := fs.String("state", "all", "which pull requests, by their state as cage review last saw it: open, closed (merged too) or all")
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
	explicit := false
	fs.Visit(func(f *flag.Flag) { explicit = explicit || f.Name == "config" })
	file, err := followUpsFile(env, *configPath, explicit)
	if err != nil {
		return err
	}
	recs, bad, err := review.ReadRecords(file)
	if err != nil {
		return err
	}
	if bad > 0 {
		fmt.Fprintf(env.Stderr, "cage review follow-ups: skipped %d unreadable lines of %s\n", bad, file)
	}
	items := review.LatestRecords(recs, states...)
	for _, r := range items {
		fmt.Fprintf(env.Stdout, "%s#%d\t%s\n", r.Repo, r.N, r.Item)
	}
	fmt.Fprintf(env.Stderr, "%d follow-ups\n", len(items))
	return nil
}

// reviewTitlePrefix starts the title of every task that reviews a pull
// request: the title is what ties a pull request to its task (ADR-038).
const reviewTitlePrefix = state.ReviewTitlePrefix

// reviewTitle is the title of the task that reviews the pull request n of
// repo.
func reviewTitle(repo string, n int) string { return state.ReviewTitle(repo, n) }

// gaveUp reports whether cage review gave up on t's head. A give-up on
// another head is forgotten: the head has moved, and the reviewer is
// started on the new one (ADR-059). A dry run only
// reads, and a store it cannot read gives up on nothing.
func gaveUp(ctx context.Context, ac agent.Config, t review.Target, dry bool) (bool, error) {
	var s *state.Store
	var err error
	if dry {
		if s, err = state.OpenReadOnly(ac.StateDir()); err != nil {
			return false, nil
		}
	} else if s, err = openStore(ac); err != nil {
		return false, err
	}
	defer s.Close()
	k, ok, err := s.ReviewOf(ctx, t.Repo, t.N)
	switch {
	case err != nil || !ok || k.GaveUpHead == "":
		return false, err
	case k.GaveUpHead == t.Head:
		return true, nil
	case !dry:
		if err := s.ForgetGaveUp(ctx, k.Name, k.GaveUpHead); err != nil && !errors.Is(err, state.ErrNotGivenUp) {
			return false, err
		}
	}
	return false, nil
}

// giveUp keeps t's head on its pull request's review task as the head cage
// review gave up on (ADR-059).
func giveUp(ctx context.Context, ac agent.Config, t review.Target) error {
	s, err := openStore(ac)
	if err != nil {
		return err
	}
	defer s.Close()
	k, ok, err := s.ReviewOf(ctx, t.Repo, t.N)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%s has no review task", t)
	}
	return s.SetGaveUp(ctx, k.Name, t.Head)
}

// reviewTask returns the task that reviews t's pull request, and makes its
// worktree when there is none: the way a developer's task is made (ADR-035),
// from the base clone, with the same guarded git and checks. The next head
// of the pull request finds it there (ADR-038). The task is in the task
// store (ADR-036), which gives its name, as a review task (ADR-044): added
// started, so that it never waits for a developer to take it, and apart from
// the order. A task made here whose worktree cannot be made is cancelled, not
// left behind. The caller makes one at a time, as the base clone is fetched
// into.
func reviewTask(ctx context.Context, ac agent.Config, t review.Target, tok func(context.Context, string) (string, error)) (string, error) {
	if !repoPattern.MatchString(t.Repo) || t.N <= 0 {
		return "", fmt.Errorf("%s: not a pull request to review", t)
	}
	s, err := openStore(ac)
	if err != nil {
		return "", err
	}
	defer s.Close()
	// One that has ended is the pull request's earlier life (it was closed
	// and is open again): it is not started again.
	k, ok, err := s.ReviewOf(ctx, t.Repo, t.N)
	if err != nil {
		return "", err
	}
	name := k.Name
	made := false
	if !ok {
		k, err := s.AddReview(ctx, reviewTitle(t.Repo, t.N), "The review of a pull request, made by cage review (ADR-038). It is not for a developer.")
		if err != nil {
			return "", err
		}
		name, made = k.Name, true
	}
	if fi, err := os.Lstat(ac.TaskWorktree(name)); err != nil || !fi.IsDir() {
		if err := createTask(ctx, ac, name, func(ctx context.Context) (string, error) { return tok(ctx, ac.Tasks.Repository) }); err != nil {
			err = fmt.Errorf("worktree of %s: %w", t.String(), err)
			if made {
				if cerr := s.AbandonReview(context.WithoutCancel(ctx), name); cerr != nil {
					err = errors.Join(err, fmt.Errorf("cancelling %s: %w", name, cerr))
				}
			}
			return "", err
		}
	}
	if made {
		return name, nil // added started
	}
	return name, s.Start(ctx, name)
}

// cleanReviews removes the worktree and generated files of each review task
// of repo whose pull request is merged or closed, and that keep does not
// name, and tells the state store the pull request's end (ADR-038). It runs
// no git (ADR-030), and leaves a task an agent runs in. A pull request whose
// state cannot be read is left.
func cleanReviews(ctx context.Context, ac agent.Config, gh *gate.GitHub, repo string, keep func(int) bool, log interface{ Info(string, ...any) }) error {
	s, err := openStore(ac)
	if err != nil {
		return err
	}
	defer s.Close()
	tasks, err := s.ListKind(ctx, state.Review)
	if err != nil {
		return err
	}
	var errs []error
	for _, k := range tasks {
		pull, ok := strings.CutPrefix(k.Title, reviewTitlePrefix)
		if !ok || k.State.Ended() {
			continue
		}
		r, num, ok := strings.Cut(pull, "#")
		n, nerr := strconv.Atoi(num)
		if !ok || r != repo || nerr != nil || keep(n) {
			continue
		}
		prState, err := gh.State(ctx, repo, n)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		var to state.State
		switch prState {
		case gate.StateMerged:
			to = state.Merged
		case gate.StateClosed:
			to = state.Closed
		default:
			continue
		}
		if err := ac.EnsureClaim(k.Name); err != nil {
			errs = append(errs, err)
			continue
		}
		lock, err := ac.LockTask(k.Name)
		if errors.Is(err, agent.ErrTaskBusy) {
			continue
		}
		if err != nil {
			errs = append(errs, err)
			continue
		}
		err = ac.RemoveTask(k.Name)
		lock.Close()
		if err == nil && k.State == state.Waiting {
			err = s.Cancel(ctx, k.Name) // never started: nothing to end
		} else if err == nil {
			err = endTask(ctx, s, k.Name, to)
		}
		if err != nil {
			errs = append(errs, err)
			continue
		}
		log.Info("removed the worktree of an ended pull request", "pr", pull, "task", k.Name, "state", prState)
	}
	return errors.Join(errs...)
}
