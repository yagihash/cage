package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/yagihash/cage/internal/dispatch"
	"github.com/yagihash/cage/internal/notice"
	"github.com/yagihash/cage/internal/state"
)

// The planner is told the goals and the tasks that have not ended, without
// their bodies; of those that ended, only the latest few and those the
// others depend on. It is told how to read the rest.
func TestPlanMessage(t *testing.T) {
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	var tasks []state.Task
	// 30 merged tasks, one a minute: 00001 is the oldest.
	for i := 1; i <= 30; i++ {
		tasks = append(tasks, state.Task{Number: i, Name: fmt.Sprintf("%05d-done-task", i), Title: fmt.Sprintf("done %d", i), State: state.Merged,
			Body: "old body", UpdatedAt: at.Add(time.Duration(i) * time.Minute)})
	}
	tasks = append(tasks,
		state.Task{Number: 31, Name: "00031-next-task", Title: "next", State: state.Waiting, Position: 1, Body: "do it",
			DependsOn: []state.Dependency{{Name: "00002-done-task", State: state.Merged}}},
		state.Task{Number: 32, Name: "00032-asked-task", Title: "asked", State: state.DesignQuestion, Body: "long body", Question: "which?"},
	)
	msg, err := planMessage("Build a todo CLI.", nil, tasks, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Build a todo CLI.", `"name": "00031-next-task"`, `"position": 1`, `"depends_on": [`, `"name": "00032-asked-task"`,
		`"state": "design_question"`, "- reached:", "cage task show NAME", "cage task list --ended",
		`"name": "00030-done-task"`, `"name": "00011-done-task"`, // the latest 20
		`"name": "00002-done-task"`, // a task that has not ended depends on it
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("no %q in:\n%s", want, msg)
		}
	}
	for _, not := range []string{`"body"`, "old body", "do it", "long body", "which?",
		`"name": "00010-done-task"`, `"name": "00001-done-task"`, `"name": "00003-done-task"`} {
		if strings.Contains(msg, not) {
			t.Errorf("%q in:\n%s", not, msg)
		}
	}
	// The latest first.
	if i, j := strings.Index(msg, "00030-done-task"), strings.Index(msg, "00011-done-task"); i > j {
		t.Errorf("00030 comes after 00011:\n%s", msg)
	}
	// It does not grow with the tasks that ended.
	more := append([]state.Task{}, tasks...)
	for i := 33; i <= 1000; i++ {
		more = append(more, state.Task{Number: i, Name: fmt.Sprintf("%05d-gone-task", i), Title: "gone", State: state.Closed, UpdatedAt: at})
	}
	big, err := planMessage("Build a todo CLI.", nil, more, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(big) > len(msg)+200 {
		t.Errorf("the message grew from %d to %d bytes with 968 more ended tasks", len(msg), len(big))
	}
}

// The answer becomes a plan: a stack adds tasks, a wait adds none, and
// anything else is no answer.
func TestPlanAnswer(t *testing.T) {
	parse := func(s string) PlanAnswer {
		var a PlanAnswer
		if err := json.Unmarshal([]byte(s), &a); err != nil {
			t.Fatal(err)
		}
		return a
	}
	p, err := parse(`{"status":"stack","tasks":[{"key":"x","title":"X","body":"b","depends_on":["00001-a"]}],"order":["x"],"report":"r"}`).Plan()
	if err != nil || len(p.Tasks) != 1 || p.Tasks[0].DependsOn[0] != "00001-a" || p.Order[0] != "x" {
		t.Errorf("stack = %+v, %v", p, err)
	}
	for _, bad := range []string{`{"status":"stack","report":"r"}`, `{"status":"reached","order":["x"],"report":"r"}`, `{"status":"wait","tasks":[{"key":"x","title":"X","body":""}],"report":"r"}`, `{"status":"maybe","report":"r"}`} {
		if _, err := parse(bad).Plan(); err == nil {
			t.Errorf("%s was taken", bad)
		}
	}
}

// The answer is the structured output of claude's JSON result; a run that
// ended in an error, or without one, has none.
func TestReadPlan(t *testing.T) {
	dir := t.TempDir()
	write := func(s string) string {
		p := filepath.Join(dir, "out.json")
		if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	a, err := readPlan(write(`{"is_error":false,"structured_output":{"status":"reached","report":" done \n"}}`))
	if err != nil || a.Status != PlanReached || a.Report != "done" {
		t.Errorf("answer = %+v, %v", a, err)
	}
	for _, bad := range []string{`{"is_error":true,"structured_output":{"status":"wait","report":""}}`, `{"is_error":false}`, `not json`} {
		if _, err := readPlan(write(bad)); err == nil {
			t.Errorf("%s was taken", bad)
		}
	}
}

// With no tasks yet, the planner is shown empty lists; titles are not
// escaped for HTML.
func TestPlanMessageEmptyAndPlain(t *testing.T) {
	msg, err := planMessage("g", nil, nil, nil)
	if err != nil || strings.Count(msg, "```json\n[]\n```") != 2 {
		t.Errorf("no tasks:\n%s (%v)", msg, err)
	}
	msg, _ = planMessage("g", nil, []state.Task{{Name: "00001-a", Title: "a < b && c", State: state.Waiting}}, nil)
	if !strings.Contains(msg, "a < b && c") {
		t.Errorf("escaped:\n%s", msg)
	}
}

// runPlanner removes only a planner's own clone, and one planner runs at a
// time.
func TestRunPlannerGuards(t *testing.T) {
	dir := t.TempDir()
	write := func(name, worktree string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("proxy: proxy.yaml\nworktree: "+worktree+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	env, _, _ := testEnv(dir)
	prompt := filepath.Join(dir, "prompt.md")
	if err := os.WriteFile(prompt, []byte("p"), 0o600); err != nil {
		t.Fatal(err)
	}
	keep := filepath.Join(dir, "dev")
	os.MkdirAll(keep, 0o700)
	if _, _, err := runPlanner(ctx0, "cage", write("dev.yaml", "dev"), "o/r", dir, prompt, "m", "{}", dir, nil, env); err == nil || !strings.Contains(err.Error(), "not a planner's") {
		t.Errorf("another role's config: %v", err)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Errorf("removed: %v", err)
	}
	plan := write("plan.yaml", "plan")
	lock, err := os.OpenFile(filepath.Join(dir, "plan.lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runPlanner(ctx0, "cage", plan, "o/r", dir, prompt, "m", "{}", dir, nil, env); !errors.Is(err, ErrPlannerRuns) {
		t.Errorf("with the lock held: %v", err)
	}
}

// A link a run left in the place of the planner's clone is removed, and what
// it names stays: it is neither the clone to remove nor the next one.
func TestRunPlannerRemovesALinkInTheClonesPlace(t *testing.T) {
	dir := t.TempDir()
	config, prompt := filepath.Join(dir, "plan.yaml"), filepath.Join(dir, "prompt.md")
	for p, s := range map[string]string{config: "proxy: proxy.yaml\nworktree: plan\n", prompt: "p"} {
		if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Of the same name, so that the check of the name does not tell it.
	other := filepath.Join(dir, "other", "plan")
	keep := filepath.Join(other, "keep")
	if err := os.MkdirAll(other, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keep, []byte("k"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, filepath.Join(dir, "plan")); err != nil {
		t.Fatal(err)
	}
	env, _, _ := testEnv(dir)
	// The base is no clone, so it ends right after the removal.
	if _, _, err := runPlanner(ctx0, "cage", config, "o/r", filepath.Join(dir, "none"), prompt, "m", "{}", dir, nil, env); err == nil || !strings.Contains(err.Error(), "clone of main") {
		t.Errorf("err = %v", err)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Errorf("what the link names was removed: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "plan")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the link stays: %v", err)
	}
}

// With no Cage set, as under cage up, the planner and the developers run
// this binary: an empty name would run nothing ("exec: no command").
func TestSelfIsThisBinary(t *testing.T) {
	this, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if got, err := (Env{}).self(); err != nil || got != this {
		t.Errorf("self = %q, %v; want %q", got, err, this)
	}
	if got, _ := (Env{Cage: "/x/cage"}).self(); got != "/x/cage" {
		t.Errorf("self = %q", got)
	}
}

// The planner is shown what it asked before, in the words the operator was
// told, so that it can ask again in the same ones: only the latest, and
// none of the other notices.
func TestPlanMessageShowsEarlierAsks(t *testing.T) {
	path := filepath.Join(t.TempDir(), notice.File)
	if asked, err := toldAsks(path); err != nil || len(asked) != 0 {
		t.Fatalf("no file: %q, %v", asked, err)
	}
	add := func(k notice.Kind, text string) {
		if err := notice.Write(path, time.Now, notice.Notice{Task: "planner", Kind: k, Text: text}); err != nil {
			t.Fatal(err)
		}
	}
	add(notice.PlannerStopped, "the planner is stopped")
	for i := range dispatch.ToldAsks + 1 {
		add(notice.PlannerAsk, fmt.Sprintf("Make 00001-a wait on <%d>.", i))
	}
	asked, err := toldAsks(path)
	if err != nil || len(asked) != dispatch.ToldAsks {
		t.Fatalf("asked = %q, %v", asked, err)
	}
	msg, err := planMessage("g", nil, nil, asked)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(msg, "Make 00001-a wait on <1>.") || strings.Contains(msg, "wait on <0>") || strings.Contains(msg, "is stopped") {
		t.Errorf("message:\n%s", msg)
	}
	if msg, _ := planMessage("g", nil, nil, nil); strings.Contains(msg, "told of already") {
		t.Errorf("no asks, but a list of them:\n%s", msg)
	}
}

// asks may come with every status, and an answer without them, as from a
// prompt that does not know of them, is as good.
func TestPlanAnswerAsks(t *testing.T) {
	for _, s := range []string{`"status":"wait"`, `"status":"reached"`, `"status":"stack","tasks":[{"key":"x","title":"X","body":"b"}]`} {
		for asks, want := range map[string]int{"": 0, `,"asks":["a","b"]`: 2} {
			p := filepath.Join(t.TempDir(), "out.json")
			if err := os.WriteFile(p, []byte(`{"structured_output":{`+s+`,"report":"r"`+asks+`}}`), 0o600); err != nil {
				t.Fatal(err)
			}
			a, err := readPlan(p)
			if err != nil || len(a.Asks) != want {
				t.Errorf("%s%s: %+v, %v", s, asks, a, err)
			}
			if _, err := a.Plan(); err != nil {
				t.Errorf("%s%s: %v", s, asks, err)
			}
		}
	}
}
