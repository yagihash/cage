package cli

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yagihash/cage/internal/agent"
	"github.com/yagihash/cage/internal/dispatch"
	"github.com/yagihash/cage/internal/github"
	"github.com/yagihash/cage/internal/notice"
	"github.com/yagihash/cage/internal/state"
)

type noNotifier struct{}

func (noNotifier) Notify(context.Context, state.Task, notice.Kind, string) {}
func (noNotifier) NotifyOnce(context.Context, state.Task, notice.Kind, string, string) bool {
	return true
}
func (noNotifier) Remind(context.Context, string, string, string) error { return nil }

// limitRig is a dispatcher with the real actor, and one task in the extra
// place on fable, whose developer writes what out.txt has as its stream.
type limitRig struct {
	*actorRig
	d    *dispatch.Dispatcher
	name string
	now  time.Time // the dispatcher's clock
	head string    // of the task's pull request; "" for none
}

func newLimitRig(t *testing.T) *limitRig {
	t.Helper()
	r := &limitRig{actorRig: newActorRig(t, `echo run >> "$(dirname "$0")/runs.txt"; cat "$(dirname "$0")/out.txt"; exit 1`, true), now: time.Now()}
	tk, err := r.store.Add(ctx0, "t", "")
	if err != nil {
		t.Fatal(err)
	}
	r.name = tk.Name
	r.extra(t, "fable")
	one := 1
	r.d = &dispatch.Dispatcher{
		Store:  r.store,
		Config: func() (dispatch.Config, error) { return dispatch.Config{Developers: &one}, nil },
		Look: func(context.Context, state.Task) (dispatch.TaskSnapshot, dispatch.Mover, string, error) {
			var s dispatch.TaskSnapshot
			if r.head != "" {
				s.Pulls = []dispatch.Snapshot{{Pull: github.OpenPull{Number: 7, Head: r.head, Draft: true}}}
				s.Branches = map[string]string{agent.StackBranch(r.name, 1): r.head}
			}
			return s, dispatch.Developer, "CI failed", nil
		},
		Actor: r.a, Notify: noNotifier{}, Repo: "o/r",
		Busy:     func(name string) (bool, error) { return r.a.Running(name), nil },
		PullsDir: r.a.Agent.StateDir(), Sessions: filepath.Join(r.a.Agent.StateDir(), "sessions"),
		Now: func() time.Time { return r.now },
		Log: slog.New(slog.NewTextHandler(r.w, nil)),
	}
	r.a.Ended = func(context.Context, string, dispatch.Outcome) error { return nil }
	return r
}

func (r *limitRig) extra(t *testing.T, model string) {
	t.Helper()
	if err := r.store.GiveExtra(ctx0, r.name, model); err != nil {
		t.Fatal(err)
	}
}

// says sets what the next runs write.
func (r *limitRig) says(t *testing.T, lines ...string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(r.dir, "out.txt"), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// round runs a round, waits for the developer it started, and checks how
// many have run by now and that the user was asked nothing.
func (r *limitRig) round(t *testing.T, what string, runs int) {
	t.Helper()
	if err := r.d.Round(ctx0); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	r.a.Wait()
	b, _ := os.ReadFile(filepath.Join(r.dir, "runs.txt"))
	if got := strings.Count(string(b), "run"); got != runs {
		t.Fatalf("%s: %d runs, want %d\n%s", what, got, runs, r.logged())
	}
	if tk, _ := r.store.Get(ctx0, r.name); tk.State == state.DesignQuestion {
		t.Fatalf("%s: the user is asked: %s", what, tk.Question)
	}
}

func (r *limitRig) message(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(r.dir, "args.txt"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

const (
	limitInit  = `{"type":"system","subtype":"init","session_id":"s1","model":"claude-fable-5-2"}`
	limitError = `{"type":"result","session_id":"s1","is_error":true,"result":"limit reached"}`
)

func limitEvent(atLimit bool, seen, resets time.Time) string {
	return fmt.Sprintf(`{"type":"rate_limit_event","rate_limit_info":{"status":"allowed","rateLimitType":"seven_day","usageScopes":{"claimed":{"usage_scope":"s1","utilization":1,"resets_at":%d,"at_limit":%v},"others":{}}},"written_at":"%s"}`,
		resets.Unix(), atLimit, seen.UTC().Format(time.RFC3339Nano))
}

// A run that the limit of the extra place's model cut off is gone on with,
// uncounted, once the limit resets or the task is on another model: the
// user is asked nothing.
func TestARunCutOffByItsModelsLimitIsGoneOnWith(t *testing.T) {
	for _, how := range []string{"the reset", "developer.model"} {
		for _, head := range []string{"h1", ""} {
			t.Run(how+" "+head, func(t *testing.T) {
				r := newLimitRig(t)
				if err := r.store.Start(ctx0, r.name); err != nil {
					t.Fatal(err)
				}
				r.head = head
				r.says(t, limitInit, limitEvent(true, time.Now(), r.now.Add(48*time.Hour)), limitError)
				r.round(t, "the wake", 1)
				r.round(t, "held", 1)
				r.round(t, "still held", 1)
				if w, _ := r.store.Wakes(ctx0, r.name); !w.Stopped || w.N != 1 {
					t.Errorf("wakes while held = %+v", w)
				}
				if how == "the reset" {
					r.now = r.now.Add(49 * time.Hour)
				} else {
					r.extra(t, "")
				}
				r.says(t, limitInit)
				r.round(t, how, 2)
				if w, _ := r.store.Wakes(ctx0, r.name); w.N != 1 {
					t.Errorf("going on was counted: %+v", w)
				}
				if msg := r.message(t); !strings.Contains(msg, "usage limit") || !strings.Contains(msg, "--resume\ns1\n") {
					t.Errorf("the developer is not told to go on:\n%s", msg)
				}
			})
		}
	}
}

// So is the first run of a task, which no wake began.
func TestAFirstRunCutOffByItsModelsLimit(t *testing.T) {
	r := newLimitRig(t)
	r.says(t, limitInit, limitEvent(true, time.Now(), r.now.Add(48*time.Hour)), limitError)
	r.round(t, "the start", 1)
	// cage agent run moves the task as it starts claude.
	if err := r.store.Start(ctx0, r.name); err != nil {
		t.Fatal(err)
	}
	r.round(t, "held", 1)
	r.now = r.now.Add(49 * time.Hour)
	r.says(t, limitInit)
	r.round(t, "the reset", 2)
	if w, _ := r.store.Wakes(ctx0, r.name); w.N != 0 {
		t.Errorf("going on with the first run was counted: %+v", w)
	}
}

// A run on the extra place's model is taken as cut off only when it ended
// with no structured output and its own stream says that the limit is used
// up; any other is judged as before.
func TestWhichRunsAModelsLimitCutsOff(t *testing.T) {
	now := time.Now()
	used := limitEvent(true, now, now.Add(48*time.Hour))
	ended := func(status string) string {
		return `{"type":"result","session_id":"s1","structured_output":{"status":"` + status + `","question":"q","wait_reason":"w","wait_minutes":5,"report":"r"}}`
	}
	for name, c := range map[string]struct {
		model  string
		lines  []string
		cut    bool
		status string // of the end that is judged
	}{
		"an error":             {"fable", []string{limitInit, used, limitError}, true, ""},
		"no result":            {"fable", []string{limitInit, used}, true, ""},
		"ready":                {"fable", []string{limitInit, used, ended("ready")}, false, "ready"},
		"ci":                   {"fable", []string{limitInit, used, ended("ci")}, false, "ci"},
		"wait":                 {"fable", []string{limitInit, used, ended("wait")}, false, "wait"},
		"question":             {"fable", []string{limitInit, used, ended("question")}, false, "question"},
		"room again":           {"fable", []string{limitInit, used, limitEvent(false, now, now.Add(48*time.Hour)), limitError}, false, ""},
		"nothing of the limit": {"fable", []string{limitInit, limitError}, false, ""},
		"does not read":        {"fable", []string{limitInit, `{"type":"rate_limit_event","rate_limit_info":"x"}`, limitError}, false, ""},
		"resets too late":      {"fable", []string{limitInit, limitEvent(true, now, now.Add(90*24*time.Hour)), limitError}, false, ""},
		"has reset":            {"fable", []string{limitInit, limitEvent(true, now, now.Add(-time.Minute)), limitError}, false, ""},
		"the project's model":  {"", []string{limitInit, used, limitError}, false, ""},
	} {
		t.Run(name, func(t *testing.T) {
			r := newLimitRig(t)
			r.extra(t, c.model)
			r.says(t, c.lines...)
			var judged []string
			r.a.Ended = func(_ context.Context, _ string, o dispatch.Outcome) error {
				judged = append(judged, o.Status)
				return nil
			}
			tk, _ := r.store.Get(ctx0, r.name)
			if err := r.a.Start(ctx0, tk); err != nil {
				t.Fatal(err)
			}
			r.a.Wait()
			if w, _ := r.store.Wakes(ctx0, r.name); w.Stopped != c.cut {
				t.Errorf("cut off = %v, want %v\n%s", w.Stopped, c.cut, r.logged())
			}
			if c.cut && len(judged) != 0 || !c.cut && (len(judged) != 1 || judged[0] != c.status) {
				t.Errorf("judged %q", judged)
			}
		})
	}
}

// A run that the limit cuts off at once may end before its wake is recorded,
// which forgets a stop: the actor waits for that.
func TestACutOffIsRecordedAfterItsWake(t *testing.T) {
	r := newLimitRig(t)
	r.says(t, limitInit, limitEvent(true, time.Now(), r.now.Add(48*time.Hour)), limitError)
	tk, _ := r.store.Get(ctx0, r.name)
	recorded := make(chan struct{})
	w := wakeOf(tk, "x")
	w.Recorded = recorded
	if err := r.a.Wake(ctx0, w); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Second); !strings.Contains(r.logged(), "its session is kept"); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the run did not end:\n%s", r.logged())
		}
	}
	time.Sleep(100 * time.Millisecond)
	if got, _ := r.store.Wakes(ctx0, r.name); got.Stopped || !r.a.Running(r.name) {
		t.Errorf("recorded before its wake: %+v, running %v", got, r.a.Running(r.name))
	}
	if err := r.store.RecordWake(ctx0, r.name, "h1", true); err != nil {
		t.Fatal(err)
	}
	close(recorded)
	r.a.Wait()
	if got, _ := r.store.Wakes(ctx0, r.name); got != (state.WakeCount{N: 1, Head: "h1", Stopped: true}) {
		t.Errorf("wakes = %+v", got)
	}
}

// A run that began before the limit that cut off the last one resets shows
// that the hold did not hold: it is judged, so that wakes that are not
// counted do not go on without end. One on another model is not.
func TestACutOffThatNothingHeldIsJudged(t *testing.T) {
	r := newLimitRig(t)
	r.says(t, limitInit, limitEvent(true, time.Now(), r.now.Add(48*time.Hour)), limitError)
	judged := 0
	r.a.Ended = func(context.Context, string, dispatch.Outcome) error { judged++; return nil }
	for i, c := range []struct {
		model string
		want  int
	}{{"fable", 0}, {"opus", 0}, {"fable", 1}, {"fable", 2}} {
		r.extra(t, c.model)
		tk, _ := r.store.Get(ctx0, r.name)
		if err := r.a.Wake(ctx0, wakeOf(tk, "x")); err != nil {
			t.Fatal(err)
		}
		r.a.Wait()
		if judged != c.want {
			t.Errorf("run %d on %s: judged %d, want %d", i, c.model, judged, c.want)
		}
	} // The limit was lifted early, and the run used it up again.
	now := time.Now()
	r.says(t, limitInit, limitEvent(false, now, r.now.Add(48*time.Hour)), limitEvent(true, now, r.now.Add(48*time.Hour)), limitError)
	tk, _ := r.store.Get(ctx0, r.name)
	if err := r.a.Wake(ctx0, wakeOf(tk, "x")); err != nil {
		t.Fatal(err)
	}
	r.a.Wait()
	if judged != 2 {
		t.Error("a run that had room, and used it up, was judged")
	}
}
