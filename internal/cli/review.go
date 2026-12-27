package cli

import (
	"context"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log/slog"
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
	"github.com/yagihash/cage/internal/quota"
	"github.com/yagihash/cage/internal/review"
	"github.com/yagihash/cage/internal/state"
	"github.com/yagihash/cage/internal/token"
	agentusage "github.com/yagihash/cage/internal/usage"
)

// reviewWaitDelay is how long cage review waits for cage agent run to end
// after SIGTERM before it kills it. agent.KillAfter must be shorter, so cage
// agent run kills the agent's group itself and nothing is left behind; a test holds the two apart.
const reviewWaitDelay = time.Minute

// runReview is cage review: it starts the reviewer agent, in its sandbox,
// on each pull request that waits for its review. It is a process
// apart from cage gate.
func runReview(ctx context.Context, env Env, args []string) error {
	switch sub, rest := subcommand(args); sub {
	case "follow-ups":
		return runFollowUps(ctx, env, rest)
	case "retry":
		return runReviewRetry(ctx, env, rest)
	case "list":
		return runReviewList(ctx, env, rest)
	}
	fs := newFlagSet(env, "review", "cage review", "usage: cage review [--config review.yaml] [--once] [--dry-run] | cage review follow-ups [--config review.yaml] [--state open|closed|all] | "+reviewListUsage+" | "+reviewRetryUsage)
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
	// task's.
	if !ac.HasTasks() {
		return fmt.Errorf("%s has no tasks: section (repository and base), which the reviewer's worktrees are made from", cfg.Agent)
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
	users := newUserReviews(ac, cfg.User, log)
	var made sync.Mutex // the base clone takes one fetch at a time
	parallel := cfg.Parallel
	w := &review.Watcher{
		GitHub:       gh,
		Repositories: cfg.GitHub.Repositories,
		Reviewer:     cfg.ReviewerLogin(),
		Developer:    cfg.DeveloperLogin(),
		User:         cfg.User,
		GaveUp: func(ctx context.Context, t review.Target) (bool, error) {
			return gaveUp(ctx, ac, t, *dryRun)
		},
		// The store says it, and the dispatcher tells the user. No review is
		// asked of the user on GitHub: one asked by the reviewer's App makes
		// the gate want the user's approval for good.
		GiveUp:   func(ctx context.Context, t review.Target) error { return giveUp(ctx, ac, t) },
		HandOver: handOver(gh, cfg.User, users, log),
		// The reviewer approved the head, and the user's change request still
		// stands on an older commit: ask the user to look again. Once the
		// reviewer's App has asked, the gate wants the user's approval of the
		// head, not only the end of the change request.
		AskUser:  askUserAgain(gh, cfg.User, users),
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
		Held: func() (string, bool) { return usageHeld(cfg.Usage, log) },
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
			// The review first (its row in the queue): a try is counted only with it, which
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
			t, blocking, err := previousFindings(ctx, gh, cfg.LogDir, t, log)
			if err != nil {
				return false, err // a read: tried again next round
			}
			if err := checkOut(ctx, ac.TaskWorktree(name), t, tok); err != nil {
				return false, err
			}
			if t.SameBase = sameBase(ctx, gh, t, log); !t.SameBase {
				t.Since = since(ctx, gh, t, log)
			}
			logPath, err := launchReviewer(ctx, self, cfg, name, string(prompt), cfg.Task(t, blocking), t, env)
			if err != nil {
				return true, err
			}
			// The reviewer's token only reads: it says what its review
			// is, and the review is posted here, outside its sandbox,
			// on the commit it was started on.
			out, err := os.ReadFile(logPath)
			if err != nil {
				return true, err
			}
			v, err := review.ReadVerdict(out)
			if err != nil {
				return true, err
			}
			posted, err := postVerdict(ctx, gh, cfg.ReviewerLogin(), cfg.User, t, v, log, verdictRetry)
			if err != nil {
				return true, err
			}
			if !posted {
				return true, nil
			}
			// The review is made; a failure to keep its follow-ups is
			// logged and does not make it a failed try.
			if err := recordFollowUps(ctx, gh, cfg.FollowUps, v.Body, t); err != nil {
				log.Warn("cannot keep the follow-ups", "pr", t.String(), "err", err)
			}
			return true, nil
		},
	}
	if env.events != nil && !*dryRun && !*once {
		w.Events = env.events.Part(true)
	}
	if *once {
		return w.Round(ctx)
	}
	return w.Run(ctx)
}

// lineReader reads a review's line comments (gate.GitHub).
type lineReader interface {
	ReviewComments(ctx context.Context, repo string, n int, id int64) ([]gate.LineComment, error)
}

// maxFindings bounds, in bytes, the line comments taken from GitHub: they
// may be others' text by now, of any length.
const maxFindings = 200000

// previousFindings returns the line comments of the reviewer's previous
// request for changes, if that is t's previous verdict, and t with the
// verdict as cage kept it. Without a record of it they are GitHub's, and t
// says so (Previous.Lost): the next review then reads everything again.
func previousFindings(ctx context.Context, gh lineReader, logDir string, t review.Target, log *slog.Logger) (review.Target, []gate.LineComment, error) {
	if !t.HasPrevious || t.Previous.State != "CHANGES_REQUESTED" {
		return t, nil, nil
	}
	v, ok, err := review.Kept(logDir, t)
	if ok {
		t.Previous.Body = v.Body
		blocking := make([]gate.LineComment, 0, len(v.Comments))
		for _, c := range v.Comments {
			blocking = append(blocking, gate.LineComment{Path: c.Path, Line: c.Line, Body: c.Body})
		}
		return t, blocking, nil
	}
	log.Warn("no record of the reviewer's previous findings: all of the pull request is reviewed", "pr", t.String(), "review", t.Previous.ReviewID, "err", err)
	t.Previous.Lost = true
	blocking, err := gh.ReviewComments(ctx, t.Repo, t.N, t.Previous.ReviewID)
	if err != nil {
		return t, nil, err
	}
	size := 0
	for i, c := range blocking {
		if size += len(c.Path) + len(c.Body); size > maxFindings {
			return t, blocking[:i], nil
		}
	}
	return t, blocking, nil
}

// verdictPoster is what cage review posts the reviewer's verdict with
// (gate.GitHub, with cage review's own token).
type verdictPoster interface {
	Position(ctx context.Context, repo string, n int) (gate.Position, error)
	RequestReview(ctx context.Context, repo string, n int, login string) error
	Review(ctx context.Context, repo string, n int, sha, event, body string, comments []gate.LineComment) error
	ThreadComment(ctx context.Context, repo string, id int64) (gate.ThreadComment, error)
	Reply(ctx context.Context, repo string, n int, id int64, body string) error
}

// verdictRetry are the waits before the review is posted again after
// GitHub failed (not after it refused): the review behind it took an
// agent's whole run.
var verdictRetry = []time.Duration{5 * time.Second, 30 * time.Second}

// postVerdict posts the reviewer's verdict v on t's head: the review, the
// user's review asked for, and the replies to the reviewer's own threads.
// It posts nothing, and returns false, when the pull request is no longer
// open, or its head or its base moved since the review started, even if it
// is back where it was: what the reviewer read of the pull request on GitHub
// may then be another diff than the one the review would count for. reviewer
// is the reviewer App's login.
//
// The user is asked before the review is posted: with the order the other
// way, an Approve whose ask failed would stand alone, and the gate would
// not wait for the user. The replies come last and are not posted again
// after a failure, so a review tried again answers no thread twice.
func postVerdict(ctx context.Context, gh verdictPoster, reviewer, user string, t review.Target, v review.Verdict, log *slog.Logger, waits []time.Duration) (bool, error) {
	read := gate.Position{State: gate.StateOpen, Head: t.Head, Base: t.Base, BaseChanges: t.BaseChanges, HeadRewrites: t.HeadRewrites}
	stands := func() (bool, error) {
		now, err := gh.Position(ctx, t.Repo, t.N)
		if err != nil {
			return false, err
		}
		if now != read {
			log.Info("the pull request moved on while the reviewer read it: its verdict is not posted", "pr", t.String(), "state", now.State, "head", now.Head, "base", now.Base,
				"base_changes", now.BaseChanges-read.BaseChanges, "force_pushes", now.HeadRewrites-read.HeadRewrites)
		}
		return now == read, nil
	}
	if ok, err := stands(); !ok || err != nil {
		return false, err
	}
	if v.RequestUserReview {
		// GitHub refuses to ask a pull request's author (the user's own
		// pull request): the review says what there is to say.
		if err := gh.RequestReview(ctx, t.Repo, t.N, user); gate.IsUnprocessable(err) {
			log.Warn("cannot ask the user for a review", "pr", t.String(), "err", err)
		} else if err != nil {
			return false, fmt.Errorf("asking the user for a review: %w", err)
		}
	}
	comments := make([]gate.LineComment, 0, len(v.Comments))
	for _, c := range v.Comments {
		comments = append(comments, gate.LineComment{Path: c.Path, Line: c.Line, Body: c.Body})
	}
	body := v.Body
	for i := 0; ; {
		err := gh.Review(ctx, t.Repo, t.N, t.Head, v.Event(), body, comments)
		if err == nil {
			break
		}
		if gate.IsUnprocessable(err) && len(comments) > 0 {
			// A line that is not in the diff: the findings go in the body.
			log.Warn("GitHub refused the review's line comments: they go in its body", "pr", t.String(), "err", err)
			body, comments = v.Folded(), nil
			continue
		}
		var refused *gate.StatusError
		if errors.As(err, &refused) && refused.Code/100 == 4 || i >= len(waits) {
			return false, fmt.Errorf("posting the review: %w", err)
		}
		log.Warn("cannot post the review: trying again", "pr", t.String(), "in", waits[i], "err", err)
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(waits[i]):
		}
		i++
		if ok, err := stands(); !ok || err != nil {
			return false, err
		}
	}
	for _, r := range v.Replies {
		// Only a thread the reviewer started on this pull request: the
		// id is the agent's word.
		c, err := gh.ThreadComment(ctx, t.Repo, r.CommentID)
		if err == nil && (c.Pull != t.N || c.Reply || !strings.EqualFold(c.Author, reviewer)) {
			err = errors.New("it is not the first comment of a thread of the reviewer's on this pull request")
		}
		if err == nil {
			err = gh.Reply(ctx, t.Repo, t.N, r.CommentID, r.Body)
		}
		if err != nil {
			log.Warn("cannot reply to the reviewer's thread", "pr", t.String(), "comment", r.CommentID, "err", err)
		}
	}
	return true, nil
}

// userAsker is what cage review asks the user with on GitHub (gate.GitHub).
type userAsker interface {
	Comment(ctx context.Context, repo string, n int, sha, body string) error
	RequestReview(ctx context.Context, repo string, n int, login string) error
}

// mergeBaser reads the merge base of a branch and a commit (gate.GitHub).
type mergeBaser interface {
	MergeBase(ctx context.Context, repo, base, commit string) (string, error)
}

// sameBase reports whether t's head and the commit of the reviewer's
// previous verdict have the same merge base with the pull request's base
// branch, as GitHub tells it (not the worktree's git, which the agent can
// write). Only then may a later review read the diff between the two
// commits alone. What cannot be read is not the same.
func sameBase(ctx context.Context, gh mergeBaser, t review.Target, log *slog.Logger) bool {
	if !t.HasPrevious || t.Base == "" || t.Previous.CommitID == "" {
		return false
	}
	if t.Previous.CommitID == t.Head {
		return true
	}
	was, err := gh.MergeBase(ctx, t.Repo, t.Base, t.Previous.CommitID)
	if err == nil {
		var is string
		if is, err = gh.MergeBase(ctx, t.Repo, t.Base, t.Head); err == nil {
			return was == is
		}
	}
	log.Warn("cannot tell whether the merge base moved since the previous review", "pr", t.String(), "err", err)
	return false
}

// changer reads what a commit changes against a branch (gate.GitHub).
type changer interface {
	Changes(ctx context.Context, repo, base, commit string) (map[string]string, error)
}

// since compares what t's pull request changes with what it changed on the
// commit of the reviewer's previous verdict, as GitHub tells it. Nil when
// that cannot be told: the review is then of the whole pull request.
func since(ctx context.Context, gh changer, t review.Target, log *slog.Logger) *review.Since {
	if !t.HasPrevious || t.Base == "" || t.Previous.CommitID == "" {
		return nil
	}
	was, err := gh.Changes(ctx, t.Repo, t.Base, t.Previous.CommitID)
	if err == nil {
		var is map[string]string
		if is, err = gh.Changes(ctx, t.Repo, t.Base, t.Head); err == nil {
			return review.SinceOf(was, is)
		}
	}
	log.Warn("cannot tell what changed in the pull request since the previous review: all of it is reviewed", "pr", t.String(), "err", err)
	return nil
}

// handOver is the watcher's HandOver: a comment that hands the pull
// request to the user, the user's review asked for, and a user_review
// notice for the operator.
func handOver(gh userAsker, user string, users *userReviews, log *slog.Logger) func(context.Context, review.Target) error {
	return func(ctx context.Context, t review.Target) error {
		if err := gh.Comment(ctx, t.Repo, t.N, t.Head, review.AskUserMarker+"\nThe reviewer requested changes several times in a row (on new head commits, or again on a head the developer answered without a new commit), so cage review has stopped it on this pull request. The user decides how to go on: a comment or a review of the user's starts the reviewer again. Since the user's review is requested, the gate also waits for the user's approval of the head, as for any review the reviewer asks the user for.\n\n🤖 Posted by cage review"); err != nil {
			return err
		}
		// The user's own pull request cannot be asked about; the
		// comment above is enough.
		if err := gh.RequestReview(ctx, t.Repo, t.N, user); err != nil {
			log.Warn("cannot ask the user for a review", "pr", t.String(), "err", err)
		}
		// A head read again at the developer's ask may be handed over
		// again after the user's word: each reading is told.
		ask := askHandOver
		if t.Reread > 0 {
			ask = fmt.Sprintf("%s-%d", askHandOver, t.Reread)
		}
		users.notify(t.Repo, t.HeadRepo, t.Branch, t.N, t.Head, ask, handedOver)
		return nil
	}
}

// askUserAgain is the watcher's AskUser: the user's review asked for again,
// and a user_review notice for the operator.
func askUserAgain(gh userAsker, user string, users *userReviews) func(context.Context, review.Target) error {
	return func(ctx context.Context, t review.Target) error {
		if err := gh.RequestReview(ctx, t.Repo, t.N, user); err != nil {
			return err
		}
		users.notify(t.Repo, t.HeadRepo, t.Branch, t.N, t.Head, askApproval, askedAgain)
		return nil
	}
}

// Why cage review hands a pull request to the user (user_review notices).
const (
	handedOver = "the reviewer requested changes several times in a row, and cage review handed the pull request to the user: review it, or comment, which starts the reviewer again"
	askedAgain = "the reviewer approved the head, and the user's change request on an older commit still stands: look at the head again, and approve it or dismiss the change request"
)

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
			return fmt.Errorf("%s config sets %s (%s): refused", what, key, scope)
		}
	}
	return nil
}

// checkOut puts the reviewer's worktree at t's head, fetched from GitHub
// (pull/N/head), checked out detached, with nothing left of an earlier
// review. The agent can write the worktree, so git runs guarded:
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
	logPath := filepath.Join(cfg.LogDir, review.LogName(t, time.Now()))
	out, err := os.OpenFile(logPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	defer out.Close()
	ctx, cancel := context.WithTimeout(ctx, cfg.TimeoutDuration())
	defer cancel()
	// The task goes on stdin: it holds the developer's comments, which must
	// not outgrow what the arguments may hold and keep the reviewer from
	// starting. claude takes stdin with -p.
	cmd := exec.CommandContext(ctx, self, "agent", "run", "--config", cfg.Agent, "--role", cfg.Role, "--review", taskName, "--",
		"--append-system-prompt", prompt, "--output-format", "json", "--json-schema", review.VerdictSchema,
		"-p", "Answer as cage's input with this message asks.")
	cmd.Stdin = strings.NewReader(task)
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
	keepUsage(newLogger(env.Stderr).With("component", "review", "task", taskName), usageDir(cfg), logPath,
		agentusage.Record{Role: "reviewer", Task: pullTask(t), Repo: t.Repo, PR: t.N}, err == nil)
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return "", fmt.Errorf("the review took longer than %s: %w", cfg.TimeoutDuration(), err)
		}
		return "", err
	}
	return logPath, nil
}

// usageDir is the state directory whose usage file the reviewer's runs go
// to: the one cage up names (Usage), else the parent of LogDir, which cage
// up makes state/reviews.
func usageDir(cfg review.Config) string {
	if cfg.Usage != "" {
		return cfg.Usage
	}
	return filepath.Dir(cfg.LogDir)
}

// pullTask is the developer's task whose pull request t is, so that a
// review's cost counts toward the task; empty for a pull request that is
// no task's (from another repository, or the user's own).
func pullTask(t review.Target) string {
	if name, ok := agent.TaskOfBranch(t.Branch); ok && strings.EqualFold(t.HeadRepo, t.Repo) {
		return name
	}
	return ""
}

// recordFollowUps takes the follow-ups section from the body of the
// review that was posted, and appends the items, with the pull request's
// state now, to the follow-ups file.
func recordFollowUps(ctx context.Context, gh *gate.GitHub, file, report string, t review.Target) error {
	if !strings.Contains(report, review.FollowUpsMarker) {
		return errors.New("the review has no follow-ups section")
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

// endFollowUps keeps the follow-ups' pull request states up to date: for each pull request of repo whose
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
// for later, until cage's tasks hold them. It reads the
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
		// The item is the reviewer's text, a line of it: nothing in it
		// may rewrite the terminal or start a line of its own.
		fmt.Fprintf(env.Stdout, "%s#%d\t%s\n", printable(r.Repo), r.N, strings.Join(strings.Fields(printable(r.Item)), " "))
	}
	fmt.Fprintf(env.Stderr, "%d follow-ups\n", len(items))
	return nil
}

// gaveUp reports whether cage review gave up on t's head. A give-up on
// another head is forgotten: the head has moved, and the reviewer is
// started on the new one. A dry run only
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
	k, ok, err := s.Reviews().Of(ctx, t.Repo, t.N)
	switch {
	case err != nil || !ok || k.GaveUpHead == "":
		return false, err
	case k.GaveUpHead == t.Head:
		return true, nil
	case !dry:
		if err := s.Reviews().ForgetGaveUp(ctx, k.Name, k.GaveUpHead); err != nil && !errors.Is(err, state.ErrNotGivenUp) {
			return false, err
		}
	}
	return false, nil
}

// giveUp keeps t's head on its pull request's review row as the head cage
// review gave up on. A pull request whose worktree could never be made has
// no row (reviewTask): it gets one, or nobody but the log would be told.
func giveUp(ctx context.Context, ac agent.Config, t review.Target) error {
	s, err := openStore(ac)
	if err != nil {
		return err
	}
	defer s.Close()
	k, ok, err := s.Reviews().Of(ctx, t.Repo, t.N)
	if err != nil {
		return err
	}
	if !ok {
		if k, err = s.Reviews().Add(ctx, t.Repo, t.N); err != nil {
			return err
		}
	}
	return s.Reviews().SetGaveUp(ctx, k.Name, t.Head)
}

// reviewTask returns the name of the review row of t's pull request, and
// makes its worktree anew: the way a developer's task is made, from the base clone, with the same guarded git and checks. The
// next head of the pull request finds the row and its generated files, and gets a worktree of its own.
// The row is in the review queue of the state store,
// which names it; a pull request opened again gets a new one. A row made
// here whose worktree cannot be made is removed, not left behind. The
// caller makes one at a time, as the base clone is fetched into.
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
	// and is open again): it is not used again.
	k, ok, err := s.Reviews().Of(ctx, t.Repo, t.N)
	if err != nil {
		return "", err
	}
	name := k.Name
	made := false
	if !ok {
		k, err := s.Reviews().Add(ctx, t.Repo, t.N)
		if err != nil {
			return "", err
		}
		name, made = k.Name, true
	}
	// A worktree an earlier review ran in is not used again: what that
	// review ran could write all of it, .git too, and git would read what
	// it left there for the next head (a replace ref that names it, a
	// bit in the index that hides a file, a lock that stops every
	// checkout). It is removed without running git in it, as an ended
	// pull request's is, and made again from the base clone.
	if err := removeReviewWorktree(ac, name); err != nil {
		return "", fmt.Errorf("worktree of %s: %w", t.String(), err)
	}
	if _, err := os.Lstat(ac.TaskWorktree(name)); err != nil {
		if err := createTask(ctx, ac, name, agent.TaskBranch(name), func(ctx context.Context) (string, error) { return tok(ctx, ac.Tasks.Repository) }); err != nil {
			err = fmt.Errorf("worktree of %s: %w", t.String(), err)
			if made {
				if cerr := s.Reviews().Abandon(context.WithoutCancel(ctx), name); cerr != nil {
					err = errors.Join(err, fmt.Errorf("removing %s: %w", name, cerr))
				}
			}
			return "", err
		}
	}
	return name, nil
}

// removeReviewWorktree removes the worktree of the review name, and leaves
// its generated files. It refuses while an agent runs in it (a reviewer
// that outlived the cage review that started it).
func removeReviewWorktree(ac agent.Config, name string) error {
	wt := ac.TaskWorktree(name)
	if _, err := os.Lstat(wt); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err := ac.EnsureClaim(name); err != nil {
		return err
	}
	lock, err := ac.LockTask(name)
	if err != nil {
		return err
	}
	defer lock.Close()
	return agent.RemoveAll(wt)
}

// cleanReviews removes the worktree and generated files of each open review
// row of repo whose pull request is merged or closed, and that keep does
// not name, and ends the row. The files an ended row still has (one closed
// when the review tasks were moved to the queue) go too. It runs no git, and leaves a row an agent runs in. A pull request whose state
// cannot be read is left.
func cleanReviews(ctx context.Context, ac agent.Config, gh *gate.GitHub, repo string, keep func(int) bool, log interface{ Info(string, ...any) }) error {
	s, err := openStore(ac)
	if err != nil {
		return err
	}
	defer s.Close()
	rows, err := s.Reviews().List(ctx, false)
	if err != nil {
		return err
	}
	var errs []error
	for _, k := range rows {
		n := k.Number
		if !strings.EqualFold(k.Repo, repo) {
			continue
		}
		var to state.ReviewState
		var prState string
		if k.State != state.ReviewOpen {
			if !ac.TaskPresent(k.Name) {
				continue
			}
			prState = string(k.State) // ended: only its files are left
		} else if keep(n) {
			continue
		} else {
			if prState, err = gh.State(ctx, repo, n); err != nil {
				errs = append(errs, err)
				continue
			}
			switch prState {
			case gate.StateMerged:
				to = state.ReviewMerged
			case gate.StateClosed:
				to = state.ReviewClosed
			default:
				continue
			}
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
		if err == nil && to != "" {
			err = s.Reviews().End(ctx, k.Name, to)
		}
		if err != nil {
			errs = append(errs, err)
			continue
		}
		log.Info("removed the worktree of an ended pull request", "pr", k.String(), "review", k.Name, "state", prState)
	}
	return errors.Join(errs...)
}

const reviewRetryUsage = "cage review retry OWNER/NAME#N [--config agent.yaml] (in a project directory, the project's reviews without --config)"

// runReviewRetry is cage review retry: it forgets the head cage review gave
// up on for a pull request, so that the reviewer is
// started on it again at cage review's next round. A pull request of a
// task is retried with cage task retry, which also moves the task out of
// review_stuck.
func runReviewRetry(ctx context.Context, env Env, args []string) error {
	fs := newFlagSet(env, "review", "cage review retry", "usage: "+reviewRetryUsage)
	configPath := fs.String("config", "agent.yaml", "the agent configuration file (its data_dir holds the state store); in a project directory, without it, the project's")
	// The pull request, before or after the flags.
	var pull string
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		pull, args = args[0], args[1:]
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if pull == "" && fs.NArg() == 1 {
		pull = fs.Arg(0)
	} else if fs.NArg() != 0 || pull == "" {
		fs.Usage()
		return exitCode(2)
	}
	repo, num, ok := strings.Cut(pull, "#")
	n, err := strconv.Atoi(num)
	if !ok || err != nil || n <= 0 || !repoPattern.MatchString(repo) {
		return fmt.Errorf("%q: give the pull request as owner/name#number", pull)
	}
	explicit := false
	fs.Visit(func(f *flag.Flag) { explicit = explicit || f.Name == "config" })
	s, err := openTaskStore(env, *configPath, explicit)
	if err != nil {
		return err
	}
	defer s.Close()
	head, err := s.Reviews().Retry(ctx, repo, n)
	switch {
	case errors.Is(err, state.ErrNotGivenUp):
		return fmt.Errorf("cage review has not given up on %s#%d", repo, n)
	case errors.Is(err, state.ErrNoReview):
		return fmt.Errorf("%s#%d has no open review", repo, n)
	case err != nil:
		return err
	}
	fmt.Fprintf(env.Stdout, "%s#%d\tthe reviewer is started on %.12s again\n", repo, n, head)
	return nil
}

// usageHeld reads, in the state directory dir, whether the dispatcher holds
// every agent for the Claude account's usage. What cannot be read holds nothing: the
// dispatcher, which reads the streams, is what holds.
func usageHeld(dir string, log *slog.Logger) (string, bool) {
	if dir == "" {
		return "", false
	}
	s, err := quota.Read(dir)
	if err != nil {
		log.Warn("cannot read whether the agents are held for the usage", "err", err)
		return "", false
	}
	h, held := s.Held(time.Now())
	if !held {
		return "", false
	}
	return h.String(), true
}
