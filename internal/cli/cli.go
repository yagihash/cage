// Package cli dispatches the cage command line to the parts and the harness.
package cli

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/yagihash/cage/internal/agent"
	"github.com/yagihash/cage/internal/config"
	"github.com/yagihash/cage/internal/events"
	"github.com/yagihash/cage/internal/gitcheck"
	"github.com/yagihash/cage/internal/identity"
	"github.com/yagihash/cage/internal/layout"
	"github.com/yagihash/cage/internal/proxy"
	"github.com/yagihash/cage/internal/remotehelper"
	"github.com/yagihash/cage/internal/state"
	"github.com/yagihash/cage/internal/token"
)

// Version is set at build time.
var Version = "dev"

// The state store keeps the version that upgrades its form: set it once,
// before anything runs. A cage built without the version (go install)
// takes its module's.
func init() {
	if Version == "dev" {
		if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
			Version = bi.Main.Version
		}
	}
	state.CageVersion = Version
}

// Env is what a command runs with.
type Env struct {
	Stdin          io.Reader
	Stdout, Stderr io.Writer
	Getwd          func() (string, error)
	// HTTPClient sends cage's own requests (not the proxy's). Nil means a
	// client that ignores HTTPS_PROXY (token.DirectClient).
	HTTPClient *http.Client
	// MachineUUID returns this Mac's hardware UUID. Nil means
	// identity.MachineUUID.
	MachineUUID func(context.Context) (string, error)
	// GH runs the gh command with args and returns its standard output.
	// Nil means the gh in PATH.
	GH func(ctx context.Context, args ...string) ([]byte, error)
	// GHStream runs the gh command with args and calls line for each line
	// of its standard output as it comes, until it ends. Nil means the gh
	// in PATH.
	GHStream func(ctx context.Context, line func(string), args ...string) error
	// Cage is the cage binary that cage dispatch runs to start a developer
	// or the planner. Empty means this one (self).
	Cage string
	// events is GitHub's event subscriptions, which the parts of cage up
	// share. Nil outside cage up, and where the project turned them off.
	events *events.Hub
}

// self is the cage binary to run for an agent: Cage, or this one.
func (env Env) self() (string, error) {
	if env.Cage != "" {
		return env.Cage, nil
	}
	return os.Executable()
}

func (e Env) gh(ctx context.Context, args ...string) ([]byte, error) {
	if e.GH != nil {
		return e.GH(ctx, args...)
	}
	cmd := ghCommand(ctx, args...)
	var out, errb limitedBuffer
	out.max, errb.max = 1<<20, 4<<10
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		if msg := strings.TrimSpace(errb.String()); msg != "" {
			return nil, fmt.Errorf("%s", printable(msg))
		}
		return nil, err
	}
	if out.overflow {
		return nil, errors.New("gh's answer is too long")
	}
	return out.Bytes(), nil
}

// ghCommand is the gh in PATH with args. Like cage's other requests, it
// never goes through a proxy from the environment, which may be cage's own.
func ghCommand(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "gh", args...)
	for _, kv := range os.Environ() {
		switch k, _, _ := strings.Cut(kv, "="); strings.ToUpper(k) {
		case "HTTPS_PROXY", "HTTP_PROXY", "ALL_PROXY":
		default:
			cmd.Env = append(cmd.Env, kv)
		}
	}
	return cmd
}

// limitedBuffer keeps up to max bytes and notes whether more came.
type limitedBuffer struct {
	b        []byte
	max      int
	overflow bool
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	if room := l.max - len(l.b); len(p) > room {
		l.b = append(l.b, p[:max(room, 0)]...)
		l.overflow = true
		return len(p), nil
	}
	l.b = append(l.b, p...)
	return len(p), nil
}

func (l *limitedBuffer) Bytes() []byte  { return l.b }
func (l *limitedBuffer) String() string { return string(l.b) }

// printable replaces control characters, so that what a command printed
// cannot rewrite the terminal.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' || unicode.IsPrint(r) {
			return r
		}
		return '?'
	}, s)
}

func (e Env) machineUUID(ctx context.Context) (string, error) {
	if e.MachineUUID != nil {
		return e.MachineUUID(ctx)
	}
	return identity.MachineUUID(ctx)
}

func (e Env) httpClient() *http.Client {
	if e.HTTPClient != nil {
		return e.HTTPClient
	}
	// Not http.DefaultClient: cage's own requests never go through a proxy
	// from the environment, which may be cage's own.
	return token.DirectClient()
}

type command struct {
	summary string
	run     func(ctx context.Context, env Env, args []string) error
}

var errNotImplemented = errors.New("not implemented yet")

func notYet(name, phase string) func(context.Context, Env, []string) error {
	return func(_ context.Context, env Env, args []string) error {
		if err := parseAll(newFlagSet(env, name, "cage "+name, "usage: cage "+name), args); err != nil {
			return err
		}
		return fmt.Errorf("%w (%s)", errNotImplemented, phase)
	}
}

// commands is set in init, because the commands' help (newFlagSet) reads it.
var commands map[string]command

func init() {
	commands = map[string]command{
		"up":         {"run the harness for the project in the current directory", runUp},
		"setup":      {"set up a new project in a cages repository", notYet("setup", "Phase 9")},
		"proxy":      {"run the MITM proxy on its own", runProxy},
		"gate":       {"watch pull requests and report the cage/gate check", runGate},
		"review":     {"start the reviewer agent on pull requests that wait for its review", runReview},
		"dispatch":   {"start developers on the tasks that wait, and wake them when a pull request needs them", runDispatch},
		"skill":      {"check that an operator's skill (its SKILL.md) goes with this cage (skill check)", runSkill},
		"project":    {"print the facts a project's setup fills in (project info), or check its GitHub side (project check)", runProject},
		"agent":      {"run Claude Code for a role in its sandbox (agent run)", runAgent},
		"task":       {"add, list, show, cancel, move, depend, revise or retry the project's tasks", runTask},
		"goal":       {"name the project's goals, and say which one each task is for, so that cage counts the tasks of each", runGoal},
		"promise":    {"keep what the user decided, a policy or work put off until later, with the goals it goes to, so that no goal ends with it forgotten", runPromise},
		"pr":         {"review a cage task's pull request in the user's place, where cage.yaml lets the operator (pr approve, pr request-changes)", runPR},
		"key":        {"create or show the machine's Secure Enclave key for ID tokens", runKey},
		"token":      {"issue an ID token (token id), or check that ghmint mints a GitHub App token for it (token mint)", runToken},
		"jwks":       {"export the JWKS and the OIDC discovery document", runJWKS},
		"notices":    {"print what cage told the operator (design questions, stuck reviews, the planner, pull requests that wait for the user's review, the reminders of cage remind), one line each; --follow keeps printing new ones, --next waits for the next and exits", runNotices},
		"remind":     {"keep a reminder that cage tells the operator of, once, at a time or when a task has ended (a reminder in cage notices); list or drop those kept", runRemind},
		"usage":      {"print the tokens and the cost of the agents' runs, summed by role and by task", runUsage},
		"watch":      {"show the project's screen beside a running cage up: tasks, what its developers do, its parts", runWatch},
		"version":    {"print the version", runVersion},
		"completion": {"print the shell completion script (bash, zsh or fish)", runCompletion},
	}
}

// newFlagSet returns the flag set of the command key in commands, shown as
// name (such as "cage key create"). Its help is the command's summary, as
// cage alone shows it, then usageLine and the flags.
func newFlagSet(env Env, key, name, usageLine string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(env.Stderr)
	fs.Usage = func() {
		fmt.Fprintf(env.Stderr, "%s: %s\n\n%s\n", name, commands[key].summary, usageLine)
		n := 0
		fs.VisitAll(func(*flag.Flag) { n++ })
		if n > 0 {
			fmt.Fprintln(env.Stderr, "\nflags:")
			fs.PrintDefaults()
		}
	}
	return fs
}

// parseAll parses args, which must all be flags.
func parseAll(fs *flag.FlagSet, args []string) error {
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}
	return nil
}

// subcommand splits args into a subcommand and the rest. When args are
// empty or start with a flag, there is no subcommand ("") and the rest is
// all of args: the flag package then decides whether they ask for help.
func subcommand(args []string) (sub string, rest []string) {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return "", args
	}
	return args[0], args[1:]
}

// Main runs cage with os-style arguments: args[0] is the program name. When
// it is git-remote-cage, cage acts as the remote helper.
func Main(ctx context.Context, args []string, env Env) int {
	if len(args) > 0 && filepath.Base(args[0]) == remotehelper.Name {
		return remotehelper.Main(args[1:], env.Stdin, env.Stdout, env.Stderr)
	}
	if len(args) < 2 || args[1] == "help" || args[1] == "-h" || args[1] == "--help" {
		usage(env.Stderr)
		if len(args) < 2 {
			return 2
		}
		return 0
	}
	name := args[1]
	if name == completeCommand {
		return runComplete(ctx, env, args[2:])
	}
	cmd, ok := commands[name]
	if !ok {
		fmt.Fprintf(env.Stderr, "cage: unknown command %q\n\n", name)
		usage(env.Stderr)
		return 2
	}
	if err := cmd.run(ctx, env, args[2:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		var exit exitCode
		if errors.As(err, &exit) {
			return int(exit)
		}
		fmt.Fprintf(env.Stderr, "cage %s: %v\n", name, err)
		return 1
	}
	return 0
}

func usage(w io.Writer) {
	fmt.Fprintln(w, "usage: cage <command> [arguments]")
	fmt.Fprintln(w)
	names := make([]string, 0, len(commands))
	for n := range commands {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		fmt.Fprintf(w, "  %-14s %s\n", n, commands[n].summary)
	}
}

func runVersion(_ context.Context, env Env, args []string) error {
	if err := parseAll(newFlagSet(env, "version", "cage version", "usage: cage version"), args); err != nil {
		return err
	}
	fmt.Fprintln(env.Stdout, "cage", Version)
	return nil
}

// exitCode is a command's exit status passed on as it is (an agent's).
type exitCode int

func (e exitCode) Error() string { return fmt.Sprintf("exit status %d", int(e)) }

// runAgent runs Claude Code for a role inside its sandbox.
func runAgent(ctx context.Context, env Env, args []string) error {
	const usageLine = "usage: cage agent run --config agent.yaml --role ROLE [--task new|NAME | --review NAME] [--model MODEL] [--dry-run] [-- claude arguments] | cage agent clean [--config agent.yaml] [--task NAME] [--dry-run] | cage agent check --worktree DIR"
	sub, rest := subcommand(args)
	if sub == "check" {
		return runAgentCheck(env, rest)
	}
	if sub == "clean" {
		return runAgentClean(ctx, env, rest)
	}
	if sub != "" && sub != "run" {
		return errors.New(usageLine)
	}
	fs := newFlagSet(env, "agent", "cage agent run", usageLine)
	configPath := fs.String("config", "agent.yaml", "the agent configuration file")
	role := fs.String("role", "", "the role, as in proxy.yaml (required)")
	dryRun := fs.Bool("dry-run", false, "write the settings and show how the agent would start, without starting it")
	task := fs.String("task", "", "\"new\" makes a task and runs the agent in it; a task's name runs it there again")
	rev := fs.String("review", "", "the name of an open review of the review queue, whose worktree cage review made: runs the agent there")
	pausable := fs.Bool("pausable", false, "with --task: the agent stops at the end of its tool when cage up pauses the developers (cage dispatch sets it)")
	model := fs.String("model", "", "the model to run on, in place of the configuration file's (cage dispatch sets it for the task in the extra place)")
	if err := fs.Parse(rest); err != nil {
		return err
	}
	if sub == "" || *role == "" || (*task != "" && *rev != "") {
		return errors.New(usageLine)
	}
	if *model != "" {
		if err := state.CheckModel(*model); err != nil {
			return fmt.Errorf("--model: %w", err)
		}
	}
	if *task == agent.TaskNew && *dryRun {
		return errors.New("--dry-run does not make a task: give the name of one")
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
	if *model != "" {
		c.Model = *model // claude is given one --model
	}
	p, err := proxy.LoadConfig(c.Proxy)
	if err != nil {
		return err
	}
	if *task != "" {
		var lock *os.File
		if c, lock, err = openTask(ctx, env, c, *task); err != nil {
			return err
		}
		// Held until the agent has ended: no second agent in the task, and
		// agent clean does not remove it from under this one.
		defer lock.Close()
		c.Pausable = *pausable
	}
	if *rev != "" {
		var lock *os.File
		if c, lock, err = openReview(ctx, env, c, *rev); err != nil {
			return err
		}
		// Held until the agent has ended, as a task's: cage review does
		// not remove the worktree from under it.
		defer lock.Close()
	}
	tmp, err := agent.NewTempDir()
	if err != nil {
		return err
	}
	extra := fs.Args()
	// An agent in a task or a review gets the repository's memory, from the
	// default branch: the setting sources
	// that would bring it bring the repository's settings and hooks too.
	if (*task != "" || *rev != "") && c.HasTasks() {
		mem, err := memoryArgs(ctx, c.Tasks.Base, tmp)
		if err != nil {
			os.RemoveAll(tmp)
			return fmt.Errorf("the repository's memory: %w", err)
		}
		extra = append(mem, extra...)
	}
	l, err := agent.Plan(c, p, *role, tmp, extra)
	if err != nil {
		os.RemoveAll(tmp)
		return err
	}
	if err := agent.Write(l); err != nil {
		os.RemoveAll(tmp)
		return err
	}
	if *dryRun {
		exe, err := agent.Executable(l)
		if err != nil {
			exe = l.Claude
		}
		fmt.Fprintf(env.Stdout, "settings: %s\ngit config: %s\ntemp directory: %s (left for you; remove it when done)\nworking directory: %s\n\nenv -i \\\n", filepath.Join(l.Dir, "settings.json"), filepath.Join(l.Dir, "gitconfig"), l.TmpDir, l.Worktree)
		for _, kv := range l.Env {
			fmt.Fprintf(env.Stdout, "  %s \\\n", shellQuote(kv))
		}
		name, args := l.Resources.Command(exe, l.Args)
		fmt.Fprintf(env.Stdout, "  %s", shellQuote(name))
		for _, a := range args {
			fmt.Fprintf(env.Stdout, " %s", shellQuote(a))
		}
		fmt.Fprintln(env.Stdout)
		return nil
	}
	// The worktree must be a plain clone before and after the agent: git run there outside the sandbox must not act on what the
	// agent left.
	if err := gitcheck.Check(l.Worktree); err != nil {
		os.RemoveAll(l.TmpDir)
		return err
	}
	code, err := agent.Run(ctx, l, env.Stdin, env.Stdout, env.Stderr)
	if cerr := gitcheck.Check(l.Worktree); cerr != nil {
		return errors.Join(err, fmt.Errorf("the agent left its worktree changed; do not run git there outside the sandbox: %w", cerr))
	}
	if err != nil {
		return err
	}
	if code != 0 {
		return exitCode(code)
	}
	return nil
}

// openTask finds or makes the task for cage agent run --task, takes its
// lock, makes its worktree if it has none, moves it to running, and returns
// c as it is for the task. The name is the store's: the
// caller can only ask for a new task or name one the store has.
func openTask(ctx context.Context, env Env, c agent.Config, name string) (agent.Config, *os.File, error) {
	if !c.HasTasks() {
		return c, nil, errors.New("agent.yaml has no tasks: section (repository and base)")
	}
	if name != agent.TaskNew && !agent.ValidTaskName(name) {
		return c, nil, fmt.Errorf("--task %q: use new, or the name of a task (like 00042-brave-otter)", name)
	}
	s, err := openStore(c)
	if err != nil {
		return c, nil, err
	}
	defer s.Close()
	var t state.Task
	made := name == agent.TaskNew
	if made {
		t, err = s.Add(ctx, "(started with cage agent run --task new)", "")
	} else {
		t, err = s.Get(ctx, name)
	}
	if err != nil {
		return c, nil, err
	}
	name = t.Name
	if t.State.Ended() {
		return c, nil, fmt.Errorf("task %s is %s", name, t.State)
	}
	if t.State == state.DesignQuestion {
		return c, nil, fmt.Errorf("task %s waits for a design decision: answer it with cage task revise %s --body FILE, which puts it back in the queue", name, name)
	}
	if t.State == state.ReviewStuck {
		return c, nil, fmt.Errorf("task %s is %s: cage review gave up on its head; cage task retry %s starts the reviewer on it again", name, t.State, name)
	}
	if err := c.EnsureClaim(name); err != nil {
		return c, nil, err
	}
	lock, err := c.LockTask(name)
	if err != nil {
		return c, nil, err
	}
	// cage task cancel --force finds this run by it.
	if err := agent.MarkRunner(lock); err != nil {
		lock.Close()
		if made {
			if cerr := s.Cancel(context.WithoutCancel(ctx), name); cerr != nil {
				err = errors.Join(err, fmt.Errorf("cancelling %s: %w", name, cerr))
			}
		}
		return c, nil, err
	}
	branch := "" // the branch made now, if the worktree is
	if fi, err := os.Lstat(c.TaskWorktree(name)); err != nil || !fi.IsDir() {
		// A task that waits has no worktree yet. One that was started has
		// had one, and was removed.
		if t.State != state.Waiting {
			lock.Close()
			return c, nil, fmt.Errorf("task %s has no worktree (removed?)", name)
		}
		token := func(ctx context.Context) (string, error) {
			out, err := env.gh(ctx, "auth", "token", "--hostname", "github.com")
			if err != nil {
				return "", fmt.Errorf("gh auth token: %w", err)
			}
			return strings.TrimSpace(string(out)), nil
		}
		branch = agent.StackBranch(name, 1)
		if err := createTask(ctx, c, name, branch, token); err != nil {
			err = fmt.Errorf("task %s: %w", name, err)
			// A placeholder made for this run is not left waiting for a
			// developer to take: it has no worktree.
			if made {
				if cerr := s.Cancel(context.WithoutCancel(ctx), name); cerr != nil {
					err = errors.Join(err, fmt.Errorf("cancelling %s: %w", name, cerr))
				}
			}
			lock.Close()
			return c, nil, err
		}
	}
	// The move to running is the one that wins against a cancel made at
	// the same time; if it fails, the worktree just made goes. One made
	// before stays: a task that waits again (a revised one) has work in it
	// that may not be pushed.
	if err := s.Start(ctx, name); err != nil {
		if branch != "" {
			c.RemoveTask(name)
		}
		lock.Close()
		return c, nil, err
	}
	tc, err := c.ForTask(name)
	if err != nil {
		lock.Close()
		return c, nil, err
	}
	if branch == "" {
		branch = "its branches under " + agent.TaskBranch(name) // made before
	} else {
		branch = "branch " + branch
	}
	fmt.Fprintf(env.Stderr, "cage: task %s (%s, worktree %s)\n", name, branch, tc.Worktree)
	return tc, lock, nil
}

// openReview takes the open review row name for an agent: its worktree, which cage review made, is the
// agent's, and its lock is held until the agent ends.
func openReview(ctx context.Context, env Env, c agent.Config, name string) (agent.Config, *os.File, error) {
	if !c.HasTasks() {
		return c, nil, errors.New("agent.yaml has no tasks: section (repository and base)")
	}
	if !agent.ValidReviewName(name) {
		return c, nil, fmt.Errorf("--review %q: use the name of a review (like review-00042)", name)
	}
	s, err := openStore(c)
	if err != nil {
		return c, nil, err
	}
	defer s.Close()
	// A name the queue does not have makes no claim.
	if _, err := s.Reviews().Get(ctx, name); err != nil {
		return c, nil, err
	}
	if err := c.EnsureClaim(name); err != nil {
		return c, nil, err
	}
	lock, err := c.LockTask(name)
	if err != nil {
		return c, nil, err
	}
	// Read again under the lock: cage review ends a review and removes its
	// worktree holding the lock, so what is seen now holds while the agent
	// runs.
	r, err := s.Reviews().Get(ctx, name)
	if err == nil && r.State != state.ReviewOpen {
		err = fmt.Errorf("review %s of %s is %s", name, r, r.State)
	}
	if err == nil {
		if fi, lerr := os.Lstat(c.TaskWorktree(name)); lerr != nil || !fi.IsDir() {
			err = fmt.Errorf("review %s has no worktree (cage review makes it)", name)
		}
	}
	var rc agent.Config
	if err == nil {
		rc, err = c.ForTask(name)
	}
	if err != nil {
		lock.Close()
		return c, nil, err
	}
	fmt.Fprintf(env.Stderr, "cage: review %s of %s (worktree %s)\n", name, r, rc.Worktree)
	return rc, lock, nil
}

// shellQuote quotes s for a POSIX shell.
func shellQuote(s string) string {
	if s != "" && strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_./=:@+,") == "" {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// runProxy runs the proxy on its own with proxy.yaml.
func runProxy(ctx context.Context, env Env, args []string) error {
	fs := newFlagSet(env, "proxy", "cage proxy", "usage: cage proxy [--config proxy.yaml]")
	configPath := fs.String("config", "proxy.yaml", "the proxy configuration file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}
	path := *configPath
	if !filepath.IsAbs(path) {
		wd, err := env.Getwd()
		if err != nil {
			return err
		}
		path = filepath.Join(wd, path)
	}
	cfg, err := proxy.LoadConfig(path)
	if err != nil {
		return err
	}
	logger := newLogger(env.Stderr).With("component", "proxy")
	var gh *proxy.GitHub
	if cfg.GitHub != nil {
		if gh, err = newGitHub(ctx, env, cfg); err != nil {
			return err
		}
	}
	// A role with tasks has them answered at proxy.LocalHost: the
	// planner's cage task show and list.
	var local map[string]http.Handler
	for role, rc := range cfg.Roles {
		if rc.Tasks == "" {
			continue
		}
		ac, err := agent.LoadConfig(rc.Tasks)
		if err != nil {
			return fmt.Errorf("roles.%s.tasks: %w", role, err)
		}
		if local == nil {
			local = map[string]http.Handler{}
		}
		local[role] = taskAnswers(ac.StateDir(), logger.With("role", role))
	}
	return proxy.Run(ctx, cfg, logger, gh, local)
}

// newGitHub wires the proxy's token injection.
func newGitHub(ctx context.Context, env Env, cfg proxy.Config) (*proxy.GitHub, error) {
	cache, err := newTokenCache(ctx, env, cfg.GitHub)
	if err != nil {
		return nil, err
	}
	return &proxy.GitHub{
		Repositories: cfg.GitHub.Repositories,
		Token: func(ctx context.Context, role, repo string) (string, error) {
			rc, ok := cfg.Roles[role]
			if !ok {
				return "", fmt.Errorf("no role %q", role)
			}
			return cache.Token(ctx, token.Request{Role: role, Repository: repo, Policy: rc.Policy})
		},
		Refused: func(role, repo, tok string) {
			if rc, ok := cfg.Roles[role]; ok {
				cache.Forget(token.Request{Role: role, Repository: repo, Policy: rc.Policy}, tok)
			}
		},
	}, nil
}

// newTokenCache mints GitHub App tokens for g's repositories: ID tokens
// signed with the machine's key, exchanged at ghmint, cached in memory. The repositories' IDs are looked up once, at start.
func newTokenCache(ctx context.Context, env Env, g *proxy.GitHubConfig) (*token.Cache, error) {
	aud := g.Audience
	if aud == "" {
		aud = defaultAudience
	}
	endpoint := g.Endpoint
	if endpoint == "" {
		if !hostPattern.MatchString(aud) {
			return nil, fmt.Errorf("github.audience %q is not a host name; give github.endpoint", aud)
		}
		endpoint = "https://" + aud + "/token"
	}
	type ids struct{ repo, owner string }
	known := map[string]ids{}
	for _, r := range g.Repositories {
		name, rid, oid, err := lookupRepository(ctx, env, r)
		if err != nil {
			return nil, fmt.Errorf("github.repositories: %w", err)
		}
		if name != r {
			return nil, fmt.Errorf("github.repositories: GitHub names %s %s; write that", r, name)
		}
		known[r] = ids{rid, oid}
	}
	host, err := os.Hostname()
	if err != nil {
		return nil, err
	}
	machine, err := env.machineUUID(ctx)
	if err != nil {
		return nil, err
	}
	blob, err := keyBlob(env, g.KeyBlob)
	if err != nil {
		return nil, err
	}
	s, jwk, err := openKey(ctx, blob)
	if err != nil {
		return nil, err
	}
	cache := &token.Cache{Minter: &token.Minter{
		Endpoint:   endpoint,
		HTTPClient: env.httpClient(),
		IDToken: func(_ context.Context, r token.Request) (string, error) {
			id, ok := known[r.Repository]
			if !ok {
				return "", fmt.Errorf("%s is not in github.repositories", r.Repository)
			}
			t, _, err := identity.Issue(s, jwk.Kid, identity.TokenRequest{
				Issuer: g.Issuer, Audience: aud, Role: r.Role, Repository: r.Repository,
				RepositoryID: id.repo, RepositoryOwnerID: id.owner, Host: host, MachineUUID: machine,
			}, time.Now())
			return t, err
		},
	}}
	return cache, nil
}

// keyFile is the blob of the machine's ID token key in layout.Keys().
const keyFile = "id-token.blob"

// keyBlob resolves --blob: empty means keyFile in layout.Keys(), and a
// relative path is relative to the working directory.
func keyBlob(env Env, blob string) (string, error) {
	if blob == "" {
		if err := layout.CheckRoot(); err != nil {
			return "", err
		}
		dir, err := layout.Keys()
		if err != nil {
			return "", err
		}
		return filepath.Join(dir, keyFile), nil
	}
	if filepath.IsAbs(blob) {
		return blob, nil
	}
	wd, err := env.Getwd()
	if err != nil {
		return "", err
	}
	return filepath.Join(wd, blob), nil
}

// openKey opens the machine's key in blob and returns it with its JWK.
func openKey(ctx context.Context, blob string) (*identity.Signer, identity.JWK, error) {
	if err := layout.CheckPrivateDir(filepath.Dir(blob)); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, identity.JWK{}, fmt.Errorf("there is no key at %s yet; create one with cage key create", blob)
		}
		return nil, identity.JWK{}, fmt.Errorf("the key blob must be in a private directory: %w", err)
	}
	if _, err := os.Lstat(blob); errors.Is(err, os.ErrNotExist) {
		return nil, identity.JWK{}, fmt.Errorf("there is no key at %s yet; create one with cage key create", blob)
	}
	helper, err := identity.FindHelper()
	if err != nil {
		return nil, identity.JWK{}, err
	}
	s, err := identity.Open(ctx, helper, blob)
	if err != nil {
		return nil, identity.JWK{}, err
	}
	jwk, err := identity.PublicJWK(s.Public().(*ecdsa.PublicKey))
	if err != nil {
		return nil, identity.JWK{}, err
	}
	return s, jwk, nil
}

// runKey creates or shows the machine's Secure Enclave key and prints its
// public JWK, whose kid is the RFC 7638 thumbprint.
func runKey(ctx context.Context, env Env, args []string) error {
	const usageLine = "usage: cage key create|show [--blob path]"
	sub, rest := subcommand(args)
	display := "cage key create|show"
	switch sub {
	case "":
	case "create", "show":
		display = "cage key " + sub
	default:
		return fmt.Errorf("unknown subcommand %q\n%s", sub, usageLine)
	}
	fs := newFlagSet(env, "key", display, usageLine)
	blobFlag := fs.String("blob", "", "the key blob (default: "+keyFile+" in the cage key directory)")
	if err := parseAll(fs, rest); err != nil {
		return err
	}
	if sub == "" {
		return errors.New(usageLine)
	}
	blob, err := keyBlob(env, *blobFlag)
	if err != nil {
		return err
	}
	var jwk identity.JWK
	switch sub {
	case "show":
		if _, jwk, err = openKey(ctx, blob); err != nil {
			return err
		}
	case "create":
		if *blobFlag == "" {
			if err := layout.EnsurePrivateDir(filepath.Dir(blob)); err != nil {
				return err
			}
		}
		// The blob signs as this machine: it must sit where only the user
		// can read or replace it, for --blob as well.
		if err := layout.CheckPrivateDir(filepath.Dir(blob)); err != nil {
			return fmt.Errorf("the key blob must be in a private directory: %w", err)
		}
		helper, err := identity.FindHelper()
		if err != nil {
			return err
		}
		s, err := identity.Create(ctx, helper, blob)
		if err != nil {
			return err
		}
		if jwk, err = identity.PublicJWK(s.Public().(*ecdsa.PublicKey)); err != nil {
			return err
		}
		fmt.Fprintf(env.Stderr, "cage: created a key in the Secure Enclave; its blob is %s\n", blob)
	}
	// What a ghmint policy matches to accept this machine's tokens.
	if machine, err := env.machineUUID(ctx); err == nil {
		fmt.Fprintf(env.Stderr, "cage: ID tokens from this machine have sub %s\n", identity.MachineSubject(machine))
	} else {
		fmt.Fprintf(env.Stderr, "cage: cannot tell this machine's sub: %v\n", err)
	}
	enc := json.NewEncoder(env.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(jwk)
}

var hostPattern = regexp.MustCompile(`(?i)^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)*(:[0-9]+)?$`)

// defaultAudience is the aud of ID tokens when --aud is not given: the ghmint
// that cage's tokens are exchanged at. ghmint's audience is its plain host
// name, without a scheme.
const defaultAudience = "sts.yagihash.dev"

// runToken issues an ID token signed by the machine's key (cage token id).
func runToken(ctx context.Context, env Env, args []string) error {
	const usageLine = "usage: cage token id|mint --issuer URL [--aud AUDIENCE] --role ROLE --repo OWNER/NAME [--repo-id N --owner-id N] [--blob path]\n" +
		"       cage token mint ... --policy NAME [--endpoint URL]"
	sub, rest := subcommand(args)
	display, mintOnly := "cage token id|mint", " (mint only)"
	switch sub {
	case "":
	case "id", "mint":
		display, mintOnly = "cage token "+sub, ""
	default:
		return errors.New(usageLine)
	}
	fs := newFlagSet(env, "token", display, usageLine)
	issuer := fs.String("issuer", "", "the issuer URL, where the JWKS is published (required)")
	aud := fs.String("aud", defaultAudience, "the audience: ghmint's host name")
	role := fs.String("role", "", "the role the token is for, such as dev (required)")
	repo := fs.String("repo", "", "the repository, as owner/name (required)")
	repoID := fs.String("repo-id", "", "the repository ID (looked up on GitHub when empty)")
	ownerID := fs.String("owner-id", "", "the owner ID (looked up on GitHub when empty)")
	blobFlag := fs.String("blob", "", "the key blob (default: "+keyFile+" in the cage key directory)")
	var policy, endpoint *string
	if sub != "id" {
		policy = fs.String("policy", "", "the ghmint policy in the repository, such as cage-developer (required)"+mintOnly)
		endpoint = fs.String("endpoint", "", "ghmint's token endpoint (default: https://<aud>/token)"+mintOnly)
	}
	if err := parseAll(fs, rest); err != nil {
		return err
	}
	if sub == "" || *issuer == "" || *aud == "" || *role == "" || *repo == "" || (sub == "mint" && *policy == "") {
		return errors.New(usageLine)
	}
	if (*repoID == "") != (*ownerID == "") {
		return errors.New("give both --repo-id and --owner-id, or neither")
	}
	if *repoID == "" {
		name, rid, oid, err := lookupRepository(ctx, env, *repo)
		if err != nil {
			return err
		}
		if name != *repo {
			fmt.Fprintf(env.Stderr, "cage: GitHub names %s %s; the token uses that\n", *repo, name)
		}
		*repo, *repoID, *ownerID = name, rid, oid
	}
	host, err := os.Hostname()
	if err != nil {
		return err
	}
	machine, err := env.machineUUID(ctx)
	if err != nil {
		return err
	}
	blob, err := keyBlob(env, *blobFlag)
	if err != nil {
		return err
	}
	s, jwk, err := openKey(ctx, blob)
	if err != nil {
		return err
	}
	issue := func(role, repo string) (string, error) {
		t, _, err := identity.Issue(s, jwk.Kid, identity.TokenRequest{
			Issuer: *issuer, Audience: *aud, Role: role, Repository: repo,
			RepositoryID: *repoID, RepositoryOwnerID: *ownerID, Host: host, MachineUUID: machine,
		}, time.Now())
		return t, err
	}
	if sub == "id" {
		t, err := issue(*role, *repo)
		if err != nil {
			return err
		}
		fmt.Fprintln(env.Stdout, t)
		return nil
	}
	ep := *endpoint
	if ep == "" {
		// ghmint's audience is its host name; the endpoint is made from it.
		if !hostPattern.MatchString(*aud) {
			return fmt.Errorf("--aud %q is not a host name (ghmint's audience has no scheme or path); give --endpoint, or a host name such as sts.yagihash.dev", *aud)
		}
		ep = "https://" + *aud + "/token"
	}
	m := &token.Minter{
		Endpoint:   ep,
		HTTPClient: env.httpClient(),
		IDToken:    func(_ context.Context, r token.Request) (string, error) { return issue(r.Role, r.Repository) },
	}
	tok, err := m.Mint(ctx, token.Request{Role: *role, Repository: *repo, Policy: *policy})
	if err != nil {
		return err
	}
	// Only that it worked: the token itself never reaches the terminal.
	fmt.Fprintf(env.Stdout, "cage: ghmint gave a token for %s on %s (%s), valid until %s\n",
		*role, *repo, *policy, tok.Expiry.Local().Format(time.RFC3339))
	return nil
}

// lookupRepository returns GitHub's own name of a public repository (the
// case and owner GitHub has, after a rename or a transfer) and the IDs of
// the repository and its owner, without authentication.
func lookupRepository(ctx context.Context, env Env, repo string) (name, repoID, ownerID string, err error) {
	if err := identity.CheckRepository(repo); err != nil {
		return "", "", "", err
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	// Through gh, with the user's own GitHub login: only to read the IDs,
	// never for anything an agent does. The name is checked above, so it
	// is a plain path.
	out, err := env.gh(ctx, "api", "--hostname", "github.com", "-H", "Accept: application/vnd.github+json", "repos/"+repo)
	if err != nil {
		return "", "", "", fmt.Errorf("look up %s on GitHub with gh: %w (is gh logged in, and can its account see the repository?)", repo, err)
	}
	var r struct {
		ID       int64  `json:"id"`
		FullName string `json:"full_name"`
		Owner    struct {
			ID int64 `json:"id"`
		} `json:"owner"`
	}
	if err := json.Unmarshal(out, &r); err != nil {
		return "", "", "", fmt.Errorf("look up %s on GitHub with gh: the answer is not the expected JSON", repo)
	}
	if r.ID <= 0 || r.Owner.ID <= 0 || identity.CheckRepository(r.FullName) != nil {
		return "", "", "", fmt.Errorf("look up %s on GitHub with gh: the answer has no name or IDs", repo)
	}
	return r.FullName, strconv.FormatInt(r.ID, 10), strconv.FormatInt(r.Owner.ID, 10), nil
}

// runJWKS writes the JWKS and the OIDC discovery document for the issuer
// into a directory to publish (cage jwks export). An existing jwks.json
// keeps its keys: the machine's key is added, never replacing another.
// jwksIssuer fills in the issuer from cages.yaml in wd, a cages repository's
// root, when --issuer is left out. With both, they must agree: the files
// would otherwise publish an issuer the projects do not use.
func jwksIssuer(wd string, issuer *string) error {
	root, err := config.LoadRoot(wd)
	switch {
	case errors.Is(err, os.ErrNotExist):
		if *issuer == "" {
			return fmt.Errorf("no --issuer, and no %s in %s to read it from", config.RootFile, wd)
		}
		return nil
	case err != nil:
		return err
	case *issuer == "":
		*issuer = root.GitHub.Issuer
	case *issuer != root.GitHub.Issuer:
		return fmt.Errorf("--issuer %s is not github.issuer of %s (%s)", printable(*issuer), config.RootFile, printable(root.GitHub.Issuer))
	}
	return nil
}

func runJWKS(ctx context.Context, env Env, args []string) error {
	const usageLine = "usage: cage jwks export [--issuer URL] [--out dir] [--blob path]   (--issuer may be left out in a cages repository's root: cages.yaml's github.issuer)"
	sub, rest := subcommand(args)
	if sub != "" && sub != "export" {
		return errors.New(usageLine)
	}
	fs := newFlagSet(env, "jwks", "cage jwks export", usageLine)
	issuer := fs.String("issuer", "", "the issuer URL, where the files are served (default: github.issuer of cages.yaml in the current directory)")
	out := fs.String("out", ".", "the directory to write jwks.json and .well-known/openid-configuration into")
	blobFlag := fs.String("blob", "", "the key blob (default: "+keyFile+" in the cage key directory)")
	if err := parseAll(fs, rest); err != nil {
		return err
	}
	if sub == "" {
		return errors.New(usageLine)
	}
	wd, err := env.Getwd()
	if err != nil {
		return err
	}
	if err := jwksIssuer(wd, issuer); err != nil {
		return err
	}
	disc, err := identity.NewDiscovery(*issuer)
	if err != nil {
		return err
	}
	dir := *out
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(wd, dir)
	}
	blob, err := keyBlob(env, *blobFlag)
	if err != nil {
		return err
	}
	_, jwk, err := openKey(ctx, blob)
	if err != nil {
		return err
	}
	set := identity.JWKS{Keys: []identity.JWK{}}
	jwksPath := filepath.Join(dir, identity.JWKSPath)
	if b, err := os.ReadFile(jwksPath); err == nil {
		if set, err = identity.ParseJWKS(b); err != nil {
			return fmt.Errorf("%s: %w", jwksPath, err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	// The directory holds one issuer's files: a discovery document for
	// another issuer is a mistake in --issuer or --out, not something to
	// replace.
	discPath := filepath.Join(dir, filepath.FromSlash(identity.DiscoveryPath))
	if b, err := os.ReadFile(discPath); err == nil {
		have, err := identity.ParseDiscovery(b)
		if err != nil {
			return fmt.Errorf("%s: %w", discPath, err)
		}
		if have.Issuer != disc.Issuer {
			return fmt.Errorf("%s is for the issuer %s, not %s; check --issuer and --out", discPath, have.Issuer, disc.Issuer)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	before := len(set.Keys)
	set = set.Add(jwk)
	if err := writeJSON(discPath, disc); err != nil {
		return err
	}
	if err := writeJSON(jwksPath, set); err != nil {
		return err
	}
	// Pages built with Jekyll skip .well-known/; .nojekyll turns Jekyll off
	// when the directory is published from a branch.
	if err := writeFile(filepath.Join(dir, ".nojekyll"), nil); err != nil {
		return err
	}
	if len(set.Keys) > before {
		fmt.Fprintf(env.Stderr, "cage: added kid %s to %s (%d keys)\n", jwk.Kid, jwksPath, len(set.Keys))
	} else {
		fmt.Fprintf(env.Stderr, "cage: %s already has kid %s (%d keys)\n", jwksPath, jwk.Kid, len(set.Keys))
	}
	return nil
}

// writeJSON writes v as indented JSON. The files are published, so they
// are readable by everyone.
func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return writeFile(path, append(b, '\n'))
}

// writeFile replaces path with b through a temporary file and a rename, so
// a reader never sees half a file.
func writeFile(path string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Chmod(0o644); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// DefaultEnv is the environment of the running process.
func DefaultEnv() Env {
	return Env{Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr, Getwd: os.Getwd}
}

// runAgentCheck is cage agent check: is the worktree still a plain clone? With --hook, it is the agent's PostToolUse hook: exit code 2
// shows the agent what is wrong.
func runAgentCheck(env Env, args []string) error {
	usage := "usage: cage agent check [--hook] --worktree DIR | cage agent check --hook --pause-file FILE"
	fs := newFlagSet(env, "agent", "cage agent check", usage)
	worktree := fs.String("worktree", "", "the agent's worktree")
	hook := fs.Bool("hook", false, "run as Claude Code's hook: exit code 2 on a finding")
	pause := fs.String("pause-file", "", "with --hook: stop the agent at the end of its tool when this file is there")
	if err := parseAll(fs, args); err != nil {
		return err
	}
	if (*worktree == "") == (*pause == "") || (*pause != "" && !*hook) {
		return errors.New(usage)
	}
	if *pause != "" {
		// Not after the tool that gives the structured output: the run ends
		// with it, and a stop there could drop the developer's ready,
		// question or wait. A question or a wait after a stop is taken as
		// the stop itself (stoppedRun).
		var in struct {
			Tool string `json:"tool_name"`
		}
		if env.Stdin != nil {
			json.NewDecoder(io.LimitReader(env.Stdin, 1<<20)).Decode(&in)
		}
		if _, err := os.Lstat(*pause); err == nil && in.Tool != "StructuredOutput" {
			// Claude Code ends the run after this tool's result; the
			// session is kept, and cage resumes it.
			fmt.Fprintln(env.Stdout, `{"continue":false,"stopReason":"cage is stopping: your work is paused, and goes on when cage starts again"}`)
		}
		return nil
	}
	err := gitcheck.Check(*worktree)
	if err != nil && *hook {
		fmt.Fprintf(env.Stderr, "%v\nUndo this: cage refuses to start an agent on a worktree that is not a plain clone, and nothing in .git but what git itself writes may change.\n", err)
		return exitCode(2)
	}
	return err
}
