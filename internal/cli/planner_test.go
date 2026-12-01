package cli

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/yagihash/cage/internal/state"
)

// ADR-061: the planner is told the goals and the dev
// tasks, without the bodies of those that ended and without review tasks.
func TestPlanMessage(t *testing.T) {
	msg, err := planMessage("Build a todo CLI.", []state.Task{
		{Name: "00001-a", Title: "done", State: state.Merged, Kind: state.Dev, Body: "old"},
		{Name: "00002-b", Title: "next", State: state.Waiting, Kind: state.Dev, Position: 1, Body: "do it",
			DependsOn: []state.Dependency{{Name: "00001-a"}}},
		{Name: "00003-c", Title: state.ReviewTitle("o/r", 1), State: state.Running, Kind: state.Review},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Build a todo CLI.", `"name": "00002-b"`, `"position": 1`, `"depends_on": [`, `"body": "do it"`, "- reached:"} {
		if !strings.Contains(msg, want) {
			t.Errorf("no %q in:\n%s", want, msg)
		}
	}
	for _, not := range []string{`"body": "old"`, "00003-c"} {
		if strings.Contains(msg, not) {
			t.Errorf("%q in:\n%s", not, msg)
		}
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

// With no tasks yet, the planner is shown an empty list; bodies are not
// escaped for HTML.
func TestPlanMessageEmptyAndPlain(t *testing.T) {
	msg, err := planMessage("g", nil)
	if err != nil || !strings.Contains(msg, "```json\n[]\n```") {
		t.Errorf("no tasks:\n%s (%v)", msg, err)
	}
	msg, _ = planMessage("g", []state.Task{{Name: "00001-a", Title: "t", State: state.Waiting, Kind: state.Dev, Body: "a < b && c"}})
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
	keep := filepath.Join(dir, "dev")
	os.MkdirAll(keep, 0o700)
	if _, _, err := runPlanner(ctx0, "cage", write("dev.yaml", "dev"), "o/r", dir, "p", "m", dir, nil, env); err == nil || !strings.Contains(err.Error(), "not a planner's") {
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
	if _, _, err := runPlanner(ctx0, "cage", plan, "o/r", dir, "p", "m", dir, nil, env); !errors.Is(err, ErrPlannerRuns) {
		t.Errorf("with the lock held: %v", err)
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
