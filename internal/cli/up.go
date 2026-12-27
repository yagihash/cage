package cli

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/yagihash/cage/internal/config"
	"github.com/yagihash/cage/internal/events"
	"github.com/yagihash/cage/internal/gitcheck"
	"github.com/yagihash/cage/internal/layout"
	"github.com/yagihash/cage/internal/project"
	"github.com/yagihash/cage/internal/state"
)

// upParts are the parts cage up runs, each as its own command would with
// the configuration cage up wrote. A variable for tests.
var upParts = struct {
	proxy, gate, review, dispatch func(context.Context, Env, []string) error
}{runProxy, runGate, runReview, runDispatch}

// ensureBase makes the base clone of repo when there is none. A variable
// for tests.
var ensureBase = cloneBase

// proxyReady waits until the proxy listens on addrs. A variable for tests.
var proxyReady = waitListening

// upCheck checks the project's GitHub side, as cage project check does. A
// variable for tests.
var upCheck = func(ctx context.Context, env Env, w *config.Workspace) ([]project.Result, error) {
	info, err := projectInfo(ctx, env, w)
	if err != nil {
		return nil, err
	}
	return project.Check(ctx, projectGitHub(env), info, projectMint(env, w, info)), nil
}

// runUp loads the project in the current directory, writes the parts'
// configuration, and runs the proxy, the gate, the reviewer's and the
// dispatcher's loops in this one process until ctx is done (Ctrl-C) or one
// of them stops.
func runUp(ctx context.Context, env Env, args []string) (err error) {
	if err := parseAll(newFlagSet(env, "up", "cage up", "usage: cage up"), args); err != nil {
		return err
	}
	dir, err := env.Getwd()
	if err != nil {
		return err
	}
	w, err := config.Load(dir)
	if err != nil {
		return err
	}
	if err := layout.CheckRoot(); err != nil {
		return err
	}
	l, err := layout.For(w.Project.Name)
	if err != nil {
		return err
	}
	if err := l.Ensure(); err != nil {
		return err
	}
	// Before anything of the project is written: with another cage up of
	// the project running, this one must not start a run in its log (the
	// screen would take it for the live one) nor write the configuration
	// its parts read again.
	if err := portsFree(upPorts(w)); err != nil {
		return err
	}
	// The ports do not tell all: the other one may not listen yet, or listen
	// on the ports of another cage.yaml. The lock does. It is held until
	// nothing more is written.
	lock, err := lockUp(l.State(), w.Project.Name)
	if err != nil {
		return err
	}
	defer lock.Close()
	// Everything cage up prints also goes to logs/up.log, rotated by cage.
	// The log is best effort: one that cannot be opened or written never
	// stops the parts nor what the terminal shows; it is tried again.
	upLog, logErr := openUpLog(l.Logs())
	if logErr != nil {
		newLogger(env.Stderr).Warn("cannot open the log; going on, and trying it again", "component", "up", "err", logErr)
	}
	defer upLog.Close()
	// Main prints the error cage up ends with on the terminal; the log
	// keeps it too, in the same form as the rest.
	defer func() {
		if err != nil {
			newLogger(upLog).Error("cage up ended", "component", "up", "err", err, "pid", os.Getpid())
		}
	}()
	// On a terminal, with the log open, cage up shows the screen, drawn
	// from up.log and the state: what it logs goes to up.log only. Otherwise it logs on the terminal
	// too.
	// From the background (cage up &) it does not take the terminal.
	if logErr == nil && foregroundTerminal(env.Stdin) && terminal(env.Stdout) {
		tty, ttyErr := env.Stdout, env.Stderr
		out, errOut := &swapWriter{w: bestEffort{upLog}}, &swapWriter{w: bestEffort{upLog}}
		env.Stdout, env.Stderr = out, errOut
		stopScreen := showScreen(env.Stdin, tty, l.State(), upLog.path, func(err error) {
			// The screen is gone: cage up logs on the terminal again, as
			// without it.
			out.set(io.MultiWriter(bestEffort{upLog}, tty))
			errOut.set(io.MultiWriter(bestEffort{upLog}, ttyErr))
			newLogger(errOut).Warn("the screen ended; logging on the terminal", "component", "up", "err", err)
		})
		defer func() {
			stopScreen()
			// Why it ended, in detail, was logged only there.
			if err != nil {
				err = fmt.Errorf("%w (see %s)", err, upLog.path)
			}
		}()
	} else {
		// The log comes first: a terminal that fails (gone, a full disk)
		// stops MultiWriter at it, and the log is then the only record
		// left.
		env.Stdout = io.MultiWriter(bestEffort{upLog}, env.Stdout)
		env.Stderr = io.MultiWriter(bestEffort{upLog}, env.Stderr)
	}
	// The parts write at once: their lines must not mix, and a writer that
	// is not safe for that (a test's buffer) must not see two at a time.
	env.Stdout, env.Stderr = &lockedWriter{w: env.Stdout}, &lockedWriter{w: env.Stderr}
	// cage up logs as the parts do (logfmt on stderr), so that the terminal
	// and up.log read alike. Each run starts with this line.
	ulog := newLogger(env.Stderr).With("component", "up")
	// The pid tells a reader of the log (the TUI) whether this run is still
	// alive: one killed writes no "stopped" line. The line of the end has it
	// too, to tell whose end it is.
	ulog.Info("cage up started", "version", Version, "project", w.Project.Name, "pid", os.Getpid())
	// A rotation drops the oldest file, and with it, at last, the line
	// above: each new file starts with what it said.
	started := time.Now()
	upLog.setHeader(func() []byte {
		var b bytes.Buffer
		newLogger(&b).Info("cage up running", "component", "up", "version", Version, "project", w.Project.Name, "pid", os.Getpid(), "started", started.Format(time.RFC3339Nano))
		return b.Bytes()
	})
	ps, err := w.WriteParts(l)
	if err != nil {
		return err
	}
	stopped := func() error {
		ulog.Info("stopped", "pid", os.Getpid())
		return nil
	}
	// The GitHub side must hold, all of it: a check that cannot
	// decide stops cage up as one that fails does. The setup is made again
	// until cage can tell.
	rs, err := upCheck(ctx, env, w)
	if err != nil {
		if ctx.Err() != nil {
			return stopped()
		}
		return fmt.Errorf("checking the GitHub side: %w", err)
	}
	if ctx.Err() != nil {
		return stopped() // Ctrl-C while checking: its answers are not the GitHub side's
	}
	for _, r := range rs {
		if r.State == project.Warns {
			ulog.Warn("a check warns; cage up starts all the same", "repository", r.Repository, "check", r.Check, "reason", r.Reason)
		}
	}
	if !project.Ready(rs) {
		for _, r := range rs {
			if r.State != project.Holds && r.State != project.Warns {
				ulog.Error("a check does not hold", "state", r.State, "repository", r.Repository, "check", r.Check, "reason", r.Reason)
			}
		}
		return errors.New("the GitHub side does not hold; set the project up again (see cage project check)")
	}
	repo := w.Project.Repositories[0] // WriteParts takes one only, for now
	ulog.Info("project", "repositories", strings.Join(w.Project.Repositories, ","), "runtime_data", l.Base, "log", upLog.path, "parts_config", ps.Dir)
	if err := ensureBase(ctx, env, repo, filepath.Join(l.Repos(), filepath.FromSlash(repo))); err != nil {
		if ctx.Err() != nil {
			return stopped() // Ctrl-C while cloning
		}
		return fmt.Errorf("base clone of %s: %w", repo, err)
	}
	// Readiness is told by the ports taking connections: something else on
	// them would pass for this proxy. They were free at the start; the
	// checks and the clone since took a while.
	ports := upPorts(w)
	if err := portsFree(ports); err != nil {
		return err
	}

	// The state store of an older cage moves to its name now, before any
	// part opens it.
	moved, err := state.MoveOld(l.State())
	if errors.Is(err, state.ErrStoreInUse) {
		return fmt.Errorf("cannot move the state store to its new name: %w; stop the other cage processes of the project (an older cage's too) and start cage up again", err)
	}
	if err != nil {
		return fmt.Errorf("move the state store: %w", err)
	}
	if moved {
		ulog.Info("moved the state store to its new name; the old one is kept as a backup", "dir", l.State())
	}
	// The gate does not start without a store: make it now if there is none.
	st, err := state.Open(l.State(), filepath.Join(l.State(), "tasks"))
	if err != nil {
		return fmt.Errorf("state store: %w", err)
	}
	st.Close()

	if on := w.Project.Events; on == nil || *on {
		env.events = &events.Hub{Source: ghEvents{env: env}, Repo: repo, Log: newLogger(env.Stderr).With("component", "events")}
	}
	outer := ctx
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	// The proxy stops last: the developers a stopping dispatch waits for
	// reach the network through it.
	proxyCtx, stopProxy := context.WithCancel(context.WithoutCancel(ctx))
	defer stopProxy()
	var (
		wg    sync.WaitGroup // every part
		parts sync.WaitGroup // every part but the proxy
		mu    sync.Mutex
		errs  []error
	)
	start := func(name string, run func(context.Context, Env, []string) error, cfg string) {
		runCtx := ctx
		if name == "proxy" {
			runCtx = proxyCtx
		} else {
			parts.Add(1)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			if name != "proxy" {
				defer parts.Done()
			}
			err := run(runCtx, env, []string{"--config", cfg})
			if ctx.Err() != nil && (err == nil || errors.Is(err, context.Canceled)) {
				return // stopped with the rest
			}
			if err == nil {
				err = errors.New("stopped")
			}
			err = fmt.Errorf("%s: %w", name, err)
			mu.Lock()
			errs = append(errs, err)
			mu.Unlock()
			// One part down stops the rest: cage up runs all or none.
			cancel(err)
		}()
	}
	failed := func() error {
		mu.Lock()
		defer mu.Unlock()
		return errors.Join(errs...)
	}
	// The agents reach GitHub through the proxy: it listens before the
	// reviewer or a developer can start.
	start("proxy", upParts.proxy, ps.Proxy)
	if err := proxyReady(ctx, ports); err != nil {
		cancel(err)
		stopProxy()
		wg.Wait()
		if err := failed(); err != nil {
			return err // the proxy's own error says it all
		}
		if outer.Err() != nil {
			return stopped() // Ctrl-C while the proxy started
		}
		return fmt.Errorf("the proxy did not start: %w", err)
	}
	start("gate", upParts.gate, ps.Gate)
	start("review", upParts.review, ps.Review)
	start("dispatch", upParts.dispatch, ps.Dispatch)
	ulog.Info("running the proxy, the gate, review and dispatch; press Ctrl-C to stop")
	<-ctx.Done()
	parts.Wait()
	if env.events != nil {
		env.events.Wait() // a part that failed did not wait for its subscriptions
	}
	stopProxy()
	wg.Wait()
	if err := failed(); err != nil {
		return err
	}
	return stopped()
}

// waitListening waits until every address in addrs takes a connection, or
// ctx is done. It has no deadline of its own: the proxy does slow things
// before it listens (it looks the repositories up on GitHub), and a proxy
// that fails cancels ctx.
func waitListening(ctx context.Context, addrs []string) error {
	var d net.Dialer
	for _, a := range addrs {
		for {
			c, err := d.DialContext(ctx, "tcp", a)
			if err == nil {
				c.Close()
				break
			}
			select {
			case <-ctx.Done():
				if cause := context.Cause(ctx); cause != nil && !errors.Is(cause, context.Canceled) && !errors.Is(cause, context.DeadlineExceeded) {
					return cause
				}
				return fmt.Errorf("nothing listens on %s", a)
			case <-time.After(100 * time.Millisecond):
			}
		}
	}
	return nil
}

// baseRemote is where the base clone of repo comes from, and the options
// git needs to reach it. A variable for tests, which clone a local
// repository.
var baseRemote = func(repo string) (string, []string) { return "https://github.com/" + repo + ".git", nil }

// cloneBase makes the base clone of repo at base when there is none, with the user's gh login, outside the sandbox and with the
// guards of a task's clone. The tasks fetch main into it as they start;
// one that is there already is only checked. The clone is made beside base
// and moved into place when it is complete, so base is never half a clone,
// and a failure removes only what this call made.
func cloneBase(ctx context.Context, env Env, repo, base string) error {
	if _, err := os.Lstat(base); err == nil {
		return gitcheck.CheckBase(base)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	if err := layout.EnsurePrivateDir(filepath.Dir(base)); err != nil {
		return err
	}
	tmpParent, err := os.MkdirTemp(filepath.Dir(base), "."+filepath.Base(base)+".clone-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmpParent)
	tmp := filepath.Join(tmpParent, filepath.Base(base))
	url, opts := baseRemote(repo)
	var authEnv []string
	if strings.HasPrefix(url, "https://github.com/") {
		tok, err := ghLoginToken(env)(ctx, repo)
		if err != nil {
			return err
		}
		auth := "Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+tok))
		// The token reaches git through the environment, not the command
		// line, and is not kept in the clone's config.
		authEnv = []string{"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http.https://github.com/.extraHeader", "GIT_CONFIG_VALUE_0=" + auth}
	}
	g, err := newSafeGit(ctx, "")
	if err != nil {
		return err
	}
	// Tags too: --no-tags would write remote.origin.tagOpt, which a base
	// clone may not have (gitcheck.BaseCloneKey).
	if _, err := g.runWith(append([]string{"-c", "init.templateDir="}, opts...), authEnv, "clone", "--quiet", "--", url, tmp); err != nil {
		return err
	}
	bg, err := newSafeGitBase(ctx, tmp)
	if err != nil {
		return err
	}
	// The tasks' clones borrow its objects and chain their commit-graphs
	// onto its own: none may be removed or rewritten.
	for _, kv := range [][2]string{{"gc.auto", "0"}, {"gc.pruneExpire", "never"}, {"maintenance.auto", "false"}} {
		if _, err := bg.run(nil, "config", kv[0], kv[1]); err != nil {
			return err
		}
	}
	if err := gitcheck.CheckBase(tmp); err != nil {
		return err
	}
	if err := os.Rename(tmp, base); err != nil {
		// Another cage up made it at the same time: keep that one.
		if _, serr := os.Lstat(base); serr == nil {
			return gitcheck.CheckBase(base)
		}
		return err
	}
	newLogger(env.Stderr).Info("made the base clone", "component", "up", "repository", repo, "dir", base)
	return nil
}

// lockBase takes the base clone's lock, held while git writes into it:
// the reviewer and the developers fetch into it from processes of their
// own. Closing the file releases it.
func lockBase(ctx context.Context, base string) (*os.File, error) {
	f, err := os.OpenFile(base+".lock", os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return f, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			f.Close()
			return nil, err
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// upLockFile is the lock of the project's cage up, in the state directory.
const upLockFile = "up.lock"

// lockUp takes the lock that lets one cage up of the project run at a time.
// Closing the file releases it. It is the kernel's lock: it ends with the
// process, however that ends, and the file that stays holds nothing. Go opens
// the file close-on-exec, so an agent that outlives cage up does not keep it.
func lockUp(stateDir, project string) (*os.File, error) {
	path := filepath.Join(stateDir, upLockFile)
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("another cage up of the project %s is running (it holds %s): stop it first, or see what it does with cage watch", project, path)
		}
		return nil, fmt.Errorf("lock %s: %w", path, err)
	}
	return f, nil
}

// upPorts are the addresses the proxy listens on for the project's roles.
func upPorts(w *config.Workspace) []string {
	ports := []string{
		fmt.Sprintf("127.0.0.1:%d", w.Project.Developer.Port),
		fmt.Sprintf("127.0.0.1:%d", w.Project.Reviewer.Port),
	}
	if pl := w.Project.Planner; pl != nil {
		ports = append(ports, fmt.Sprintf("127.0.0.1:%d", pl.Port))
	}
	return ports
}

// portsFree fails when something takes connections on one of ports.
func portsFree(ports []string) error {
	for _, a := range ports {
		if c, err := net.DialTimeout("tcp", a, time.Second); err == nil {
			c.Close()
			return fmt.Errorf("%s is in use already (another cage up, or a proxy started by hand?)", a)
		}
	}
	return nil
}
