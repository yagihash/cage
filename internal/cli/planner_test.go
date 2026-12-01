package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yagihash/cage/internal/task"
)

// ADR-20261201T141137Z-d5d381f0: the planner is told the goals and the dev
// tasks, without the bodies of those that ended and without review tasks.
func TestPlanMessage(t *testing.T) {
	msg, err := planMessage("Build a todo CLI.", []task.Task{
		{Name: "00001-a", Title: "done", State: task.Merged, Kind: task.Dev, Body: "old"},
		{Name: "00002-b", Title: "next", State: task.Waiting, Kind: task.Dev, Position: 1, Body: "do it",
			DependsOn: []task.Dependency{{Name: "00001-a"}}},
		{Name: "00003-c", Title: task.ReviewTitle("o/r", 1), State: task.Running, Kind: task.Review},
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
	for _, bad := range []string{`{"status":"stack","report":"r"}`, `{"status":"wait","tasks":[{"key":"x","title":"X","body":""}],"report":"r"}`, `{"status":"maybe","report":"r"}`} {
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
