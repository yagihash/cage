package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"github.com/yagihash/cage/internal/agent"
	"github.com/yagihash/cage/internal/dispatch"
	"github.com/yagihash/cage/internal/layout"
	"github.com/yagihash/cage/internal/task"
)

// developerRole is the role of a developer in proxy.yaml.
const developerRole = "dev"

// AgentActor starts developers with cage agent run (ADR-037). It is in
// internal/cli, not internal/dispatch, because it runs the cage binary and
// asks the agent's lock, which is what cli has; the dispatch package stays
// a loop over the store and the Actor it is given.
//
// Waking is LogActor's: a later part resumes the session this one records.
type AgentActor struct {
	dispatch.LogActor
	Store *task.Store
	Agent agent.Config
	// AgentYAML and Prompt are the paths of the developer's agent.yaml and
	// of its instructions; the prompt is read at each start.
	AgentYAML, Prompt string
	// Cage is the cage binary to run; empty means this one.
	Cage   string
	Stderr io.Writer
	// Busy reports whether a developer holds the task's lock.
	Busy func(name string) (bool, error)
	// LockWait is how long Start waits for the developer to hold the lock.
	LockWait time.Duration

	wg sync.WaitGroup
}

// Start runs the developer in the background and returns when it holds the
// task's lock, or when it has ended without (an error).
func (a *AgentActor) Start(_ context.Context, t task.Task) error {
	prompt, err := os.ReadFile(a.Prompt)
	if err != nil {
		return err
	}
	exe := a.Cage
	if exe == "" {
		if exe, err = os.Executable(); err != nil {
			return err
		}
	}
	dir := filepath.Join(a.Agent.StateDir(), "sessions")
	if err := layout.EnsurePrivateDir(dir); err != nil {
		return err
	}
	// The result is kept as cage/task.sh keeps it: one private file per run.
	resultPath := filepath.Join(dir, fmt.Sprintf("%s-%s.json", t.Name, time.Now().UTC().Format("20060102T150405Z")))
	result, err := os.OpenFile(resultPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	message := t.Title
	if t.Body != "" {
		message += "\n\n" + t.Body
	}
	cmd := exec.Command(exe, "agent", "run", "--config", a.AgentYAML, "--role", developerRole, "--task", t.Name,
		"--", "--append-system-prompt", string(prompt), "--output-format", "json", "-p", message)
	cmd.Stdout, cmd.Stderr = result, a.Stderr // stdin is /dev/null
	if err := cmd.Start(); err != nil {
		result.Close()
		return err
	}
	exited := make(chan error, 1)
	a.wg.Add(1)
	go func() {
		defer a.wg.Done()
		err := cmd.Wait()
		result.Close()
		exited <- err
		a.keepSession(t.Name, resultPath, err)
	}()

	wait := a.LockWait
	if wait == 0 {
		wait = 5 * time.Minute // the worktree is made first, which fetches and clones
	}
	deadline := time.After(wait)
	for {
		if busy, err := a.Busy(t.Name); err == nil && busy {
			return nil
		}
		select {
		case err := <-exited:
			return fmt.Errorf("the developer ended before it held the lock: %v (see %s)", err, resultPath)
		case <-deadline:
			return fmt.Errorf("the developer does not hold the lock after %s", wait)
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// keepSession records the session id of a developer that has ended on its
// task, so that a later part can resume it. A result with no session id is
// logged and the task is left as it is.
func (a *AgentActor) keepSession(name, resultPath string, runErr error) {
	log := a.Log.With("task", name, "result", resultPath)
	b, err := os.ReadFile(resultPath)
	if err != nil {
		log.Error("cannot read the developer's result", "err", err)
		return
	}
	var r struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal(b, &r); err != nil || r.SessionID == "" {
		log.Warn("the developer ended with no session id; the task is left as it is", "run_err", runErr, "parse_err", err)
		return
	}
	if err := a.Store.SetSession(context.Background(), name, r.SessionID); err != nil {
		log.Error("cannot record the session", "err", err)
		return
	}
	log.Info("the developer ended; its session is kept", "session", r.SessionID, "run_err", runErr)
}

// Wait waits for the developers started to end and their sessions to be
// kept.
func (a *AgentActor) Wait() {
	a.wg.Wait()
}
