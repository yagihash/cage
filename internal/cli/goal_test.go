package cli

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/yagihash/cage/internal/state"
)

func cageGoal(t *testing.T, dir string, args ...string) (string, string, int) {
	t.Helper()
	env, out, errb := testEnv(dir)
	code := Main(context.Background(), append([]string{"cage", "goal"}, args...), env)
	return out.String(), errb.String(), code
}

func TestGoalCommands(t *testing.T) {
	dir := agentFixture(t, "/nonexistent/claude")
	add := func(args ...string) string {
		t.Helper()
		out, e, code := cageTask(t, dir, "", append([]string{"add"}, args...)...)
		if code != 0 {
			t.Fatalf("%v: %s", args, e)
		}
		return strings.TrimSpace(out)
	}
	if out, _, code := cageGoal(t, dir, "list", "--json"); code != 0 || strings.TrimSpace(out) != "[]" {
		t.Errorf("no store: %d %q", code, out)
	}
	a, b, gone := add("a"), add("b"), add("gone")
	if _, e, code := cageGoal(t, dir, "add", "G1"); code != 0 {
		t.Fatal(e)
	}
	if _, e, code := cageGoal(t, dir, "assign", "G1", a, gone); code != 0 {
		t.Fatal(e)
	}
	cageTask(t, dir, "", "cancel", gone)
	if out, e, code := cageGoal(t, dir, "list"); code != 0 || out != "G1\topen 1\tplanned not counted\n" || !strings.HasPrefix(e, "1 tasks") {
		t.Errorf("list: %d %q %q", code, out, e)
	}
	if out, _, code := cageGoal(t, dir, "planned", "G1"); code != 0 || out != "G1\tplanned with 1\n" {
		t.Errorf("planned: %d %q", code, out)
	}
	if out, _, code := cageGoal(t, dir, "planned", "G1", "--count", "16"); code != 0 || out != "G1\tplanned with 16\n" {
		t.Errorf("planned --count: %d %q", code, out)
	}
	env := func(f func(s *state.Store) error) {
		t.Helper()
		e, _, _ := testEnv(dir)
		s, err := openTaskStore(e, "agent.yaml", true)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if err := f(s); err != nil {
			t.Fatal(err)
		}
	}
	// One that merged was planned too.
	env(func(s *state.Store) error {
		return errors.Join(s.Start(context.Background(), a), s.End(context.Background(), a, state.Merged))
	})
	if out, _, code := cageGoal(t, dir, "planned", "G1"); code != 0 || out != "G1\tplanned with 1\n" {
		t.Errorf("planned after a merge: %d %q", code, out)
	}
	cageGoal(t, dir, "planned", "G1", "--count", "16")
	// Now a task needs its goal: the error says which there are.
	if _, e, code := cageTask(t, dir, "", "add", "c"); code == 0 || !strings.Contains(e, "--goal (G1 or none)") {
		t.Errorf("no goal: %d %q", code, e)
	}
	if _, e, code := cageTask(t, dir, "", "add", "c", "--goal", "G1", "--from", "elsewhere"); code == 0 || !strings.Contains(e, "follow-up") {
		t.Errorf("a bad origin: %d %q", code, e)
	}
	c := add("c", "--goal", "G1", "--from", "split:"+b)
	if out, _, _ := cageTask(t, dir, "", "show", c); !strings.Contains(out, "goal: G1\nfrom: split ("+b+")\n") {
		t.Errorf("show %q", out)
	}
	out, _, _ := cageGoal(t, dir, "list", "--json")
	var gs []goalCount
	if err := json.Unmarshal([]byte(out), &gs); err != nil || len(gs) != 1 || gs[0].Open != 1 || gs[0].Planned != 16 {
		t.Errorf("list --json: %v %+v", err, gs)
	}
	if _, _, code := cageGoal(t, dir, "end", "G1"); code != 0 {
		t.Error("end failed")
	}
	add("d")
	for _, bad := range [][]string{{"add"}, {"assign", "G1"}, {"list", "x"}, {"end", "G9"}, {"x"}} {
		if _, _, code := cageGoal(t, dir, bad...); code == 0 {
			t.Errorf("%v was taken", bad)
		}
	}
}

// With open goals, the planner must name one of them, or none, for each
// task, and is told so; without, nothing changes.
func TestThePlannerSaysTheGoalOfATask(t *testing.T) {
	for _, names := range [][]string{nil, {"G1", "G2"}} {
		schema := planSchema(names)
		var v any
		if err := json.Unmarshal([]byte(schema), &v); err != nil {
			t.Fatalf("not JSON: %v\n%s", err, schema)
		}
		msg, err := planMessage("g", names, []state.Task{{Name: "00001-a", State: state.Waiting, Label: state.Label{Goal: "G1"}}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		has := len(names) > 0
		if strings.Contains(schema, `"enum":["G1","G2","none"]`) != has || strings.Contains(schema, `"body","goal","origin"]`) != has {
			t.Errorf("%v: schema %s", names, schema)
		}
		if strings.Contains(msg, "one of: G1, G2, or none") != has || !strings.Contains(msg, `"goal": "G1"`) {
			t.Errorf("%v: message %s", names, msg)
		}
	}
	var a PlanAnswer
	if err := json.Unmarshal([]byte(`{"status":"stack","tasks":[{"key":"x","title":"X","body":"","goal":"G1","origin":"split","origin_ref":"00001-a"}]}`), &a); err != nil {
		t.Fatal(err)
	}
	p, err := a.Plan()
	if err != nil || p.Tasks[0].Label != (state.Label{Goal: "G1", Origin: state.FromSplit, OriginRef: "00001-a"}) {
		t.Errorf("plan %+v, %v", p, err)
	}
}
