package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/yagihash/cage/internal/agent"
	cfgpkg "github.com/yagihash/cage/internal/config"
	"github.com/yagihash/cage/internal/dispatch"
	"github.com/yagihash/cage/internal/state"
	agentusage "github.com/yagihash/cage/internal/usage"
)

// The planner's answers, as the state store keeps them.
const (
	PlanStack   = state.PlanStack
	PlanWait    = state.PlanWait
	PlanReached = state.PlanReached
)

// planSchema is the JSON schema of the planner's structured output.
const planSchema = `{"type":"object","properties":{` +
	`"status":{"type":"string","enum":["stack","wait","reached"]},` +
	`"tasks":{"type":"array","items":{"type":"object","properties":{` +
	`"key":{"type":"string"},"title":{"type":"string"},"body":{"type":"string"},` +
	`"depends_on":{"type":"array","items":{"type":"string"}}},"required":["key","title","body"]}},` +
	`"order":{"type":"array","items":{"type":"string"}},` +
	`"report":{"type":"string"}},` +
	`"required":["status","report"]}`

// PlanAnswer is the planner's answer to planSchema.
type PlanAnswer struct {
	Status string `json:"status"`
	Tasks  []struct {
		Key       string   `json:"key"`
		Title     string   `json:"title"`
		Body      string   `json:"body"`
		DependsOn []string `json:"depends_on"`
	} `json:"tasks"`
	Order  []string `json:"order"`
	Report string   `json:"report"`
}

// Plan is the answer as the state store takes it. A "stack" answer adds at
// least one task; one that adds none is a "wait".
func (a PlanAnswer) Plan() (state.Plan, error) {
	var p state.Plan
	switch a.Status {
	case PlanStack:
		if len(a.Tasks) == 0 {
			return p, errors.New("a stack answer adds no task")
		}
	case PlanWait:
		if len(a.Tasks) > 0 {
			return p, errors.New("a wait answer adds tasks")
		}
	case PlanReached:
		if len(a.Tasks) > 0 || len(a.Order) > 0 {
			return p, errors.New("a reached answer adds tasks or orders them")
		}
		return p, nil
	default:
		return p, fmt.Errorf("the answer's status is %q", a.Status)
	}
	for _, t := range a.Tasks {
		p.Tasks = append(p.Tasks, state.PlanTask{Key: t.Key, Title: t.Title, Body: t.Body, DependsOn: t.DependsOn})
	}
	p.Order = a.Order
	return p, nil
}

// plannerTask is a task as the planner is told of it.
type plannerTask struct {
	Name      string   `json:"name"`
	Title     string   `json:"title"`
	State     string   `json:"state"`
	Position  int      `json:"position,omitempty"`
	DependsOn []string `json:"depends_on,omitempty"`
	Body      string   `json:"body,omitempty"`
}

// planMessage is what the planner is started with: the goals, and the
// tasks, which it does not read itself. The
// body of a task that has ended is left out: what it did is on main.
func planMessage(goals string, tasks []state.Task) (string, error) {
	ts := []plannerTask{}
	for _, t := range tasks {
		pt := plannerTask{Name: t.Name, Title: t.Title, State: string(t.State), Position: t.Position}
		for _, d := range t.DependsOn {
			pt.DependsOn = append(pt.DependsOn, d.Name)
		}
		if !t.State.Ended() {
			pt.Body = t.Body
		}
		ts = append(ts, pt)
	}
	var list strings.Builder
	enc := json.NewEncoder(&list)
	enc.SetEscapeHTML(false) // bodies are read by the planner, not a browser
	enc.SetIndent("", "  ")
	if err := enc.Encode(ts); err != nil {
		return "", err
	}
	return "You are started to plan the next tasks toward the goals below. The goals are the user's; the tasks are cage's, as the state store has them now (position is the place in the queue of a task that waits).\n\n" +
		"Answer with one of:\n" +
		"- stack: the next few tasks (a key of your own for each, which depends_on and order may name), and the new order of the tasks that wait (names, or keys of your new tasks);\n" +
		"- wait: nothing to add now (say why in the report); you may still give a new order;\n" +
		"- reached: the goals are reached.\n\n" +
		"## Goals\n\n" + goals + "\n\n## Tasks\n\n```json\n" + list.String() + "```\n", nil
}

// plannerTimeout bounds one planner's run.
const plannerTimeout = 30 * time.Minute

// ErrPlannerRuns means another planner of the project runs.
var ErrPlannerRuns = dispatch.ErrPlannerRuns

// cliPlanner runs the planner of dispatch.yaml (dispatch.Planner).
type cliPlanner struct {
	cfg  dispatch.Config
	base string // the developer's base clone, which the planner clones
	env  Env
	logs string
}

func (p cliPlanner) Plan(ctx context.Context, goals string, tasks []state.Task) (string, state.Plan, string, error) {
	msg, err := planMessage(goals, tasks)
	if err != nil {
		return "", state.Plan{}, "", err
	}
	token := func(ctx context.Context) (string, error) { return ghLoginToken(p.env)(ctx, p.cfg.Repository) }
	self, err := p.env.self()
	if err != nil {
		return "", state.Plan{}, "", err
	}
	a, logPath, err := runPlanner(ctx, self, p.cfg.Planner, p.cfg.Repository, p.base, p.cfg.PlannerPrompt, msg, p.logs, token, p.env)
	if err != nil {
		if logPath != "" {
			err = fmt.Errorf("%w (output: %s)", err, logPath)
		}
		return "", state.Plan{}, "", err
	}
	plan, err := a.Plan()
	if err != nil {
		err = fmt.Errorf("%w: %w", dispatch.ErrNoAnswer, err)
	}
	return a.Status, plan, a.Report, err
}

// runPlanner starts the planner of the agent configuration at config on a
// fresh clone of repo's main (from its base clone), with the prompt file
// and the message, and returns its answer and where its output is kept, in
// logDir.
func runPlanner(ctx context.Context, self, config, repo, base, prompt, message, logDir string, token func(context.Context) (string, error), env Env) (a PlanAnswer, logPath string, err error) {
	p, err := os.ReadFile(prompt)
	if err != nil {
		return a, "", err
	}
	logPath, err = runReadOnly(ctx, self, config, repo, base, string(p), message, planSchema, "plan", logDir, token, env)
	if err != nil {
		return a, logPath, err
	}
	if a, err = readPlan(logPath); err != nil {
		err = fmt.Errorf("%w: %w", dispatch.ErrNoAnswer, err)
	}
	return a, logPath, err
}

// runReadOnly starts the planner's agent (the configuration at config: read
// only) on a fresh clone of repo's main, with the system prompt and the
// message, and returns where its JSON output is kept, a file of logDir that
// starts with kind. The clone is made anew for every run, so that nothing a
// run wrote is read by the next; a lock next to it lets one run at a time
// (ErrPlannerRuns): the planner's runs and the report's share it, as they
// share the agent.
func runReadOnly(ctx context.Context, self, config, repo, base, prompt, message, schema, kind, logDir string, token func(context.Context) (string, error), env Env) (logPath string, err error) {
	c, err := agent.LoadConfig(config)
	if err != nil {
		return "", err
	}
	// What is removed below must be the planner's own clone, and nothing
	// a task or another role works in.
	if filepath.Base(c.Worktree) != cfgpkg.PlannerRole || c.HasTasks() {
		return "", fmt.Errorf("%s is not a planner's configuration", config)
	}
	lock, err := os.OpenFile(c.Worktree+".lock", os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return "", err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); errors.Is(err, syscall.EWOULDBLOCK) {
		return "", ErrPlannerRuns
	} else if err != nil {
		return "", err
	}
	if err := agent.RemoveAll(c.Worktree); err != nil {
		return "", err
	}
	if err := cloneOfMain(ctx, repo, base, c.Worktree, "", token); err != nil {
		return "", fmt.Errorf("the %s's clone of main: %w", kind, err)
	}
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		return "", err
	}
	out, err := os.CreateTemp(logDir, kind+"-"+time.Now().UTC().Format("20060102T150405Z")+"-*.json")
	if err != nil {
		return "", err
	}
	defer out.Close()
	logPath = out.Name()
	parent := ctx
	ctx, cancel := context.WithTimeout(ctx, plannerTimeout)
	defer cancel()
	// The message goes on stdin: it holds every task, and would outgrow
	// what one argument may hold. claude takes stdin with -p.
	cmd := exec.CommandContext(ctx, self, "agent", "run", "--config", config, "--role", cfgpkg.PlannerRole, "--",
		"--append-system-prompt", prompt, "--output-format", "json", "--json-schema", schema,
		"-p", "Answer as cage's input with this message asks.")
	cmd.Stdin = strings.NewReader(message)
	// As the reviewer's: its own process group, ended with the run.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	cmd.WaitDelay = reviewWaitDelay
	lines := newLineLog(newLogger(env.Stderr).With("component", kind, "stream", "stderr"))
	defer lines.Close()
	cmd.Stdout, cmd.Stderr = out, lines
	err = cmd.Run()
	if cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	// logDir is state/planner or state/report: the usage file is in state.
	// The report runs the planner's agent, but is counted apart (its role is
	// "report"), so that what the planner costs can be told.
	role := "planner"
	if kind != "plan" {
		role = kind
	}
	keepUsage(newLogger(env.Stderr).With("component", kind), filepath.Dir(logDir), logPath, agentusage.Record{Role: role}, err == nil)
	if err != nil {
		if parent.Err() == nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return logPath, fmt.Errorf("the %s took longer than %s: %w: %w", kind, plannerTimeout, dispatch.ErrNoAnswer, err)
		}
		return logPath, err
	}
	return logPath, nil
}

// readPlan reads the planner's answer from its JSON output.
func readPlan(logPath string) (PlanAnswer, error) {
	var a PlanAnswer
	b, err := os.ReadFile(logPath)
	if err != nil {
		return a, err
	}
	var r struct {
		IsError    bool        `json:"is_error"`
		Structured *PlanAnswer `json:"structured_output"`
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return a, fmt.Errorf("the planner's output: %w", err)
	}
	if r.IsError || r.Structured == nil {
		return a, errors.New("the planner ended without an answer")
	}
	a = *r.Structured
	a.Report = strings.TrimSpace(a.Report)
	return a, nil
}
