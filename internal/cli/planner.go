package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/yagihash/cage/internal/agent"
	cfgpkg "github.com/yagihash/cage/internal/config"
	"github.com/yagihash/cage/internal/dispatch"
	"github.com/yagihash/cage/internal/notice"
	"github.com/yagihash/cage/internal/state"
	agentusage "github.com/yagihash/cage/internal/usage"
)

// The planner's answers, as the state store keeps them.
const (
	PlanStack   = state.PlanStack
	PlanWait    = state.PlanWait
	PlanReached = state.PlanReached
)

// planSchema is the JSON schema of the planner's structured output. Its
// limits are the store's (state.MaxPlanTasks, state.MaxPlanDeps), which
// refuses an answer beyond them.
//
// Where the project has open goals (names), each task names one of them, or
// none, and says where it came from.
//
// The limits of asks are not in it: an answer beyond them is kept, and its
// asks are cut (dispatch.MaxAsks, dispatch.MaxAsk).
func planSchema(names []string) string {
	label, need := "", ""
	if len(names) > 0 {
		enum, _ := json.Marshal(append(slices.Clone(names), state.GoalNone)) // strings
		origins, _ := json.Marshal(state.Origins)
		label = `,"goal":{"type":"string","enum":` + string(enum) + `},"origin":{"type":"string","enum":` + string(origins) + `},"origin_ref":{"type":"string"}`
		need = `,"goal","origin"`
	}
	return `{"type":"object","properties":{` +
		`"status":{"type":"string","enum":["stack","wait","reached"]},` +
		`"tasks":{"type":"array","maxItems":` + strconv.Itoa(state.MaxPlanTasks) + `,"items":{"type":"object","properties":{` +
		`"key":{"type":"string"},"title":{"type":"string"},"body":{"type":"string"},` +
		`"depends_on":{"type":"array","maxItems":` + strconv.Itoa(state.MaxPlanDeps) + `,"items":{"type":"string"}}` + label + `},"required":["key","title","body"` + need + `]}},` +
		`"order":{"type":"array","items":{"type":"string"}},` +
		`"asks":{"type":"array","items":{"type":"string"}},` +
		`"report":{"type":"string"}},` +
		`"required":["status","report"]}`
}

// PlanAnswer is the planner's answer to planSchema.
type PlanAnswer struct {
	Status string `json:"status"`
	Tasks  []struct {
		Key       string   `json:"key"`
		Title     string   `json:"title"`
		Body      string   `json:"body"`
		DependsOn []string `json:"depends_on"`
		state.Label
	} `json:"tasks"`
	Order  []string `json:"order"`
	Asks   []string `json:"asks"`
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
		p.Tasks = append(p.Tasks, state.PlanTask{Key: t.Key, Title: t.Title, Body: t.Body, DependsOn: t.DependsOn, Label: t.Label})
	}
	p.Order = a.Order
	return p, nil
}

// plannerTask is a task as the planner is told of it. It is given no body,
// which it reads with cage task show when it needs it.
type plannerTask struct {
	Name      string   `json:"name"`
	Title     string   `json:"title"`
	State     string   `json:"state"`
	Position  int      `json:"position,omitempty"`
	DependsOn []string `json:"depends_on,omitempty"`
	Goal      string   `json:"goal,omitempty"`
}

// recentEnded is how many of the tasks that ended the planner is told of,
// the latest first, besides those the others depend on.
const recentEnded = 20

// toldAsks is the latest asks of the planner (dispatch.ToldAsks) in the
// notices file at path, oldest first.
func toldAsks(path string) ([]string, error) {
	ns, err := notice.Read(path, time.Time{})
	if err != nil {
		return nil, err
	}
	var asks []string
	for _, n := range ns {
		if n.Kind == notice.PlannerAsk {
			asks = append(asks, n.Text)
		}
	}
	return asks[max(0, len(asks)-dispatch.ToldAsks):], nil
}

// planMessage is what the planner is started with: the goals, and the
// tasks, which it cannot read from the store itself. It stays about the
// same size however many tasks have ended: every task that has not ended,
// without its body; of the tasks that ended, only the latest few and those
// a task that has not ended depends on, by name, title and state. The rest
// the planner reads through its proxy (cage task show and cage task list).
// asked is what earlier runs asked of the operator: an ask is told once by
// its words, and a run knows those of the others only from here.
func planMessage(goals string, names []string, tasks []state.Task, asked []string) (string, error) {
	open, ended := []plannerTask{}, []plannerTask{}
	needed := map[string]bool{}
	for _, t := range tasks {
		if t.State.Ended() {
			continue
		}
		pt := plannerTask{Name: t.Name, Title: t.Title, State: string(t.State), Position: t.Position, Goal: t.Goal}
		for _, d := range t.DependsOn {
			pt.DependsOn = append(pt.DependsOn, d.Name)
			needed[d.Name] = true
		}
		open = append(open, pt)
	}
	var done []state.Task
	for _, t := range tasks {
		if t.State.Ended() {
			done = append(done, t)
		}
	}
	// The latest first: an ended task is last updated when it ends.
	slices.SortFunc(done, latestFirst)
	for i, t := range done {
		if i < recentEnded || needed[t.Name] {
			ended = append(ended, plannerTask{Name: t.Name, Title: t.Title, State: string(t.State)})
		}
	}
	list := func(ts any) (string, error) {
		var b strings.Builder
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(false) // titles are read by the planner, not a browser
		enc.SetIndent("", "  ")
		err := enc.Encode(ts)
		return b.String(), err
	}
	openList, err := list(open)
	if err != nil {
		return "", err
	}
	endedList, err := list(ended)
	if err != nil {
		return "", err
	}
	askedList := ""
	if len(asked) > 0 {
		l, err := list(asked)
		if err != nil {
			return "", err
		}
		askedList = "\n## Asks the operator was told of already (the latest, done or not)\n\n```json\n" + l + "```\n"
	}
	label := ""
	if len(names) > 0 {
		label = "For each task you add, say its goal, one of: " + strings.Join(names, ", ") + ", or " + state.GoalNone + " for a task that is for none of them; " +
			"and its origin: follow-up (of a review), answer (to a developer's question), split (a piece of a task that was too large) or other, with what it came from (a task's name, or #N) in origin_ref when there is one. cage counts the tasks of each goal by them.\n\n"
	}
	return "You are started to plan the next tasks toward the goals below. The goals are the user's; the tasks are cage's, as the state store has them now (position is the place in the queue of a task that waits).\n\n" +
		"The tasks are listed without their bodies, and of the tasks that ended only the latest few and those the others depend on. Read what you need, and only that, with cage task show NAME (a task's body, its question, when it ended) and cage task list --ended (with --since or --grep to narrow it) in your sandbox.\n\n" +
		"Answer with one of:\n" +
		"- stack: the next few tasks (a key of your own for each, which depends_on and order may name), and the new order of the tasks that wait (names, or keys of your new tasks);\n" +
		"- wait: nothing to add now (say why in the report); you may still give a new order;\n" +
		"- reached: the goals are reached.\n\n" +
		fmt.Sprintf("With any of them, put in asks what the goals need and only the operator or the user can do: a change to .claude/, .github/ghmint/, rulesets or repository settings, a task there is that has to be split, or what it depends on changed. "+
			"One ask an item, complete on its own (what to change, and why), at most %d besides those asked before, each under %d characters. "+
			"cage tells the operator of an ask at once, and only once by its words: write one that was asked before and is still not done in the same words as then, and leave out what is done. One that was done and is needed again takes new words: say that it is needed again.\n\n", dispatch.NewAsks, dispatch.MaxAsk) +
		label +
		"## Goals\n\n" + goals + "\n\n## Tasks that have not ended\n\n```json\n" + openList + "```\n\n" +
		fmt.Sprintf("## Tasks that ended (the latest %d, and those the tasks above depend on), the latest first\n\n```json\n", recentEnded) + endedList + "```\n" + askedList, nil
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
	// notices is the notices file, where the planner's earlier asks are.
	notices string
}

func (p cliPlanner) Plan(ctx context.Context, goals string, names []string, tasks []state.Task) (string, state.Plan, string, []string, error) {
	asked, err := toldAsks(p.notices)
	if err != nil {
		// Without them an ask may be told twice, which is no reason not to plan.
		newLogger(p.env.Stderr).With("component", "plan").Warn("cannot read what the planner asked before", "err", err)
	}
	msg, err := planMessage(goals, names, tasks, asked)
	if err != nil {
		return "", state.Plan{}, "", nil, err
	}
	token := func(ctx context.Context) (string, error) { return ghLoginToken(p.env)(ctx, p.cfg.Repository) }
	self, err := p.env.self()
	if err != nil {
		return "", state.Plan{}, "", nil, err
	}
	a, logPath, err := runPlanner(ctx, self, p.cfg.Planner, p.cfg.Repository, p.base, p.cfg.PlannerPrompt, msg, planSchema(names), p.logs, token, p.env)
	if err != nil {
		if logPath != "" {
			err = fmt.Errorf("%w (output: %s)", err, logPath)
		}
		return "", state.Plan{}, "", nil, err
	}
	plan, err := a.Plan()
	if err != nil {
		err = fmt.Errorf("%w: %w", dispatch.ErrNoAnswer, err)
	}
	return a.Status, plan, a.Report, a.Asks, err
}

// runPlanner starts the planner of the agent configuration at config on a
// fresh clone of repo's main (from its base clone), with the prompt file
// and the message, for an answer of the JSON schema, and returns its answer and where its output is kept, in
// logDir. The clone is made anew for every run, so that nothing a run
// wrote is read by the next; a lock next to it lets one planner run at a
// time (ErrPlannerRuns).
func runPlanner(ctx context.Context, self, config, repo, base, prompt, message, schema, logDir string, token func(context.Context) (string, error), env Env) (a PlanAnswer, logPath string, err error) {
	p, err := os.ReadFile(prompt)
	if err != nil {
		return a, "", err
	}
	c, err := agent.LoadConfig(config)
	if err != nil {
		return a, "", err
	}
	// What is removed below must be the planner's own clone, and nothing
	// a task or another role works in.
	if filepath.Base(c.Worktree) != cfgpkg.PlannerRole || c.HasTasks() {
		return a, "", fmt.Errorf("%s is not a planner's configuration", config)
	}
	lock, err := os.OpenFile(c.Worktree+".lock", os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return a, "", err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); errors.Is(err, syscall.EWOULDBLOCK) {
		return a, "", ErrPlannerRuns
	} else if err != nil {
		return a, "", err
	}
	if err := agent.RemoveAll(c.Worktree); err != nil {
		return a, "", err
	}
	if err := cloneOfMain(ctx, repo, base, c.Worktree, "", token); err != nil {
		return a, "", fmt.Errorf("the planner's clone of main: %w", err)
	}
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		return a, "", err
	}
	out, err := os.CreateTemp(logDir, "plan-"+time.Now().UTC().Format("20060102T150405Z")+"-*.json")
	if err != nil {
		return a, "", err
	}
	defer out.Close()
	logPath = out.Name()
	parent := ctx
	ctx, cancel := context.WithTimeout(ctx, plannerTimeout)
	defer cancel()
	// The message goes on stdin: it holds the tasks that have not ended,
	// and could outgrow what one argument may hold. claude takes stdin with -p.
	cmd := exec.CommandContext(ctx, self, "agent", "run", "--config", config, "--role", cfgpkg.PlannerRole, "--",
		"--append-system-prompt", string(p), "--output-format", "json", "--json-schema", schema,
		"-p", "Answer as cage's input with this message asks.")
	cmd.Stdin = strings.NewReader(message)
	// As the reviewer's: its own process group, ended with the run.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	cmd.WaitDelay = reviewWaitDelay
	lines := newLineLog(newLogger(env.Stderr).With("component", "plan", "stream", "stderr"))
	defer lines.Close()
	cmd.Stdout, cmd.Stderr = out, lines
	err = cmd.Run()
	if cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	// logDir is state/planner: the usage file is in state.
	keepUsage(newLogger(env.Stderr).With("component", "plan"), filepath.Dir(logDir), logPath, agentusage.Record{Role: "planner"}, err == nil)
	if err != nil {
		if parent.Err() == nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return a, logPath, fmt.Errorf("the planner took longer than %s: %w: %w", plannerTimeout, dispatch.ErrNoAnswer, err)
		}
		return a, logPath, err
	}
	if a, err = readPlan(logPath); err != nil {
		err = fmt.Errorf("%w: %w", dispatch.ErrNoAnswer, err)
	}
	return a, logPath, err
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
