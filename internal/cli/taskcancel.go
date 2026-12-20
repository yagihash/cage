package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/yagihash/cage/internal/agent"
	"github.com/yagihash/cage/internal/config"
	"github.com/yagihash/cage/internal/gate"
	"github.com/yagihash/cage/internal/github"
	"github.com/yagihash/cage/internal/layout"
	"github.com/yagihash/cage/internal/state"
)

// taskAgentConfig is the developer's agent configuration for the store
// openTaskStore opens: in a project directory without --config, the one
// cage up wrote (its data_dir is the store's); else the agent.yaml at
// configPath.
func taskAgentConfig(env Env, configPath string, explicit bool) (agent.Config, error) {
	if !explicit {
		wd, err := env.Getwd()
		if err != nil {
			return agent.Config{}, err
		}
		if _, err := os.Lstat(filepath.Join(wd, config.ProjectFile)); err == nil {
			w, err := config.Load(wd)
			if err != nil {
				return agent.Config{}, err
			}
			l, err := layout.For(w.Project.Name)
			if err != nil {
				return agent.Config{}, err
			}
			p := config.DeveloperPart(l)
			c, err := agent.LoadConfig(p)
			if errors.Is(err, os.ErrNotExist) {
				return c, fmt.Errorf("%s is not there: cage up writes it, at its start", p)
			}
			return c, err
		}
	}
	return loadAgentConfig(env, configPath)
}

// runnerPoll is how often forceCancel looks whether the developer has
// stopped. A variable for tests.
var runnerPoll = 500 * time.Millisecond

// forceCancel is cage task cancel --force: the task ends as cancelled
// whatever it is doing. The store is told first, so that nothing starts or
// wakes its developer again; then the developer that runs in it is
// stopped, its open pull requests are closed with a comment, and its
// worktree is removed (its branches stay). Each of these is done again
// when it is run again, so a force cancel cut short is finished by running
// it again.
func forceCancel(ctx context.Context, env Env, s *state.Store, c agent.Config, name string) error {
	from, err := s.ForceCancel(ctx, name)
	if err != nil {
		return notATask(ctx, s, name, err)
	}
	again := fmt.Sprintf("the task is cancelled; run cage task cancel --force %s again to finish", name)
	if err := stopRunner(ctx, c, name, env.Stdout); err != nil {
		return fmt.Errorf("%w: %s", err, again)
	}
	// A task never claimed here was never started: it has no branches.
	if fi, err := os.Lstat(filepath.Join(c.TaskClaims(), name)); err == nil && fi.IsDir() && c.HasTasks() {
		gh := github.New(&gate.GitHub{Base: "https://api.github.com", Token: ghLoginToken(env), HTTPClient: env.httpClient()})
		if err := closeTaskPulls(ctx, gh, c.Tasks.Repository, name, env.Stdout); err != nil {
			return fmt.Errorf("closing its pull requests: %w: %s", err, again)
		}
	}
	if err := removeCancelled(c, name); err != nil {
		return fmt.Errorf("removing its worktree: %w: %s", err, again)
	}
	fmt.Fprintf(env.Stdout, "%s\tcancelled (was %s)\n", name, from)
	return nil
}

// stopRunner stops the cage agent run that holds the task's lock, and
// waits until the lock is free, for as long as a stopped developer may
// take (stopGrace). The lock may be held for a moment by others (cage up's
// clean, cage review): only a process that is the task's cage agent run
// (MarkRunner, checked with ps) is sent SIGTERM, which it passes on to the
// developer.
func stopRunner(ctx context.Context, c agent.Config, name string, out io.Writer) error {
	if fi, err := os.Lstat(filepath.Join(c.TaskClaims(), name)); err != nil || !fi.IsDir() {
		return nil // never started here: nothing holds a lock
	}
	deadline := time.Now().Add(stopGrace)
	stopped := 0
	for {
		busy, err := c.TaskLocked(name)
		if err != nil {
			return err
		}
		if !busy {
			return nil
		}
		if pid, err := c.TaskRunner(name); err == nil && pid > 0 && pid != stopped && isRunner(ctx, pid, name) {
			// Under cage up the run leads a process group of its own: the
			// group is signalled, so that what it runs before its own
			// handler is in place (a fetch, a clone) stops with it.
			target := pid
			if pg, err := syscall.Getpgid(pid); err == nil && pg == pid {
				target = -pid
			}
			if err := syscall.Kill(target, syscall.SIGTERM); err == nil {
				fmt.Fprintf(out, "%s\tstopping its developer (pid %d)\n", name, pid)
				stopped = pid
			}
		}
		if time.Now().After(deadline) {
			return errors.New("its developer has not stopped")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(runnerPoll):
		}
	}
}

// isRunner reports whether the process pid is cage agent run for the task
// name: a pid the lock file kept from an earlier run may be another
// process's now.
var isRunner = func(ctx context.Context, pid int, name string) bool {
	out, err := exec.CommandContext(ctx, "ps", "-p", fmt.Sprint(pid), "-o", "command=").Output()
	if err != nil {
		return false
	}
	return runsTask(strings.Fields(string(out)), name)
}

// runsTask reports whether args, a command line split at spaces, are cage
// agent run's for the task name: --task (or -task) NAME, or new, which
// became the task, in either of the flag package's forms. Only the
// arguments before "--" are cage's own.
func runsTask(args []string, name string) bool {
	if i := slices.Index(args, "--"); i >= 0 {
		args = args[:i]
	}
	run := false
	for i := 1; i < len(args); i++ {
		if args[i-1] == "agent" && args[i] == "run" {
			run = true
		}
	}
	if !run {
		return false
	}
	for i, a := range args {
		flag := strings.TrimLeft(a, "-")
		if len(a)-len(flag) < 1 || len(a)-len(flag) > 2 {
			continue
		}
		v, ok := "", false
		if f, val, eq := strings.Cut(flag, "="); eq && f == "task" {
			v, ok = val, true
		} else if flag == "task" && i+1 < len(args) {
			v, ok = args[i+1], true
		}
		if ok && (v == name || v == agent.TaskNew) {
			return true
		}
	}
	return false
}

// pullCloser is what closeTaskPulls needs of GitHub.
type pullCloser interface {
	TaskBranches(ctx context.Context, repo, name string) (map[string]string, error)
	OpenTaskPulls(ctx context.Context, repo string, branches []string) ([]github.TaskPull, error)
	ClosePull(ctx context.Context, repo string, n int, comment string) error
	PullsOfBranch(ctx context.Context, repo, branch string) (github.BranchPulls, error)
}

// closeTaskPulls closes the open pull requests of the task's branches, the
// top of a stack first, with a comment that says why.
func closeTaskPulls(ctx context.Context, gh pullCloser, repo, name string, out io.Writer) error {
	branches, err := gh.TaskBranches(ctx, repo, name)
	if err != nil || len(branches) == 0 {
		return err
	}
	open, err := gh.OpenTaskPulls(ctx, repo, slices.Sorted(maps.Keys(branches)))
	if err != nil {
		return err
	}
	comment := fmt.Sprintf("Closed by `cage task cancel --force %s`: the task was cancelled. Its branch is kept.", name)
	for i := len(open) - 1; i >= 0; i-- {
		if err := gh.ClosePull(ctx, repo, open[i].Number, comment); err != nil {
			return fmt.Errorf("#%d: %w", open[i].Number, err)
		}
		fmt.Fprintf(out, "%s\tclosed %s#%d\n", name, repo, open[i].Number)
	}
	// One may have merged before it was closed (auto-merge, with the gate
	// passed already): the task stays cancelled, and the user is told.
	for _, b := range slices.Sorted(maps.Keys(branches)) {
		bp, err := gh.PullsOfBranch(ctx, repo, b)
		if err != nil {
			return err
		}
		if bp.Merged > 0 {
			fmt.Fprintf(out, "%s\twarning: a pull request of %s merged; the task stays cancelled, and a task that depends on it waits until cage task depend --remove %s\n", name, b, name)
		}
	}
	return nil
}

// removeCancelled removes the cancelled task's worktree and generated
// files, holding its lock, as cage agent clean does.
// The lock may be held for a moment by cage up, which removes the same
// files at its rounds: a busy lock is tried again for a while, and once
// nothing is left the work is done.
func removeCancelled(c agent.Config, name string) error {
	if fi, err := os.Lstat(filepath.Join(c.TaskClaims(), name)); err != nil || !fi.IsDir() {
		return c.RemoveTask(name)
	}
	for deadline := time.Now().Add(10 * time.Second); ; {
		if !c.TaskPresent(name) {
			return nil
		}
		lock, err := c.LockTask(name)
		if errors.Is(err, agent.ErrTaskBusy) && time.Now().Before(deadline) {
			time.Sleep(runnerPoll)
			continue
		}
		if err != nil {
			return err
		}
		err = c.RemoveTask(name)
		lock.Close()
		return err
	}
}
