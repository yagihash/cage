package dispatch

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/yagihash/cage/internal/agent"
	"github.com/yagihash/cage/internal/gate"
	"github.com/yagihash/cage/internal/github"
	"github.com/yagihash/cage/internal/state"
	"github.com/yagihash/cage/internal/testenv"
)

// endedRig is a rig whose GitHub has the task branch's open pull request as
// pulls says (a JSON list).
func endedRig(t *testing.T, pulls string) *rig {
	t.Helper()
	testenv.NeedsPorts(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/o/r/pulls" {
			t.Errorf("unexpected %s", r.URL)
			return
		}
		w.Write([]byte(pulls))
	}))
	t.Cleanup(srv.Close)
	r := newRig(t, 2)
	r.d.Repo = "o/r"
	r.d.GitHub = github.New(&gate.GitHub{
		Base: srv.URL, Token: func(context.Context, string) (string, error) { return "t", nil }, HTTPClient: srv.Client(),
	})
	return r
}

// ADR-057: a run that ends saying ready, with the pull
// request ready for review, makes its head the task's ready head; one that
// said nothing (killed), or left a draft or no pull request, changes nothing.
func TestEndedReadyKeepsTheHead(t *testing.T) {
	for name, c := range map[string]struct {
		pulls, status, want string
	}{
		"ready":               {`[{"number":7,"draft":false,"head":{"sha":"h1"}}]`, StatusReady, "h1"},
		"ready, said nothing": {`[{"number":7,"draft":false,"head":{"sha":"h1"}}]`, "", ""},
		"draft, said ready":   {`[{"number":7,"draft":true,"head":{"sha":"h1"}}]`, StatusReady, ""},
		"no pull, said ready": {`[]`, StatusReady, ""},
	} {
		t.Run(name, func(t *testing.T) {
			r := endedRig(t, c.pulls)
			n := r.add(t, state.PROpen)
			if err := r.d.Ended(ctx, n, Outcome{Status: c.status}); err != nil {
				t.Fatal(err)
			}
			got, _ := r.store.Get(ctx, n)
			if got.ReadyHeads[7] != c.want || got.State == state.DesignQuestion {
				t.Errorf("task = %s, ready head %q; want %q", got.State, got.ReadyHeads[7], c.want)
			}
		})
	}
}

// A question sends the task to the user with its text, also when the pull
// request was left ready: the gate stops that one, as there is no ready
// head.
func TestEndedQuestionAsksTheUser(t *testing.T) {
	r := endedRig(t, `[{"number":7,"draft":false,"head":{"sha":"h1"}}]`)
	n := r.add(t, state.PROpen)
	if err := r.store.SetReadyHeads(ctx, n, []state.Pull{{Number: 7, Branch: agent.TaskBranch(n), Head: "h0"}}, 1); err != nil {
		t.Fatal(err)
	}
	if err := r.d.Ended(ctx, n, Outcome{Status: StatusQuestion, Question: "A or B?"}); err != nil {
		t.Fatal(err)
	}
	got, _ := r.store.Get(ctx, n)
	if got.State != state.DesignQuestion || got.Question != "A or B?" || got.ReadyHeads[7] != "" {
		t.Errorf("task = %+v", got)
	}
	if len(r.notify.told) != 1 {
		t.Errorf("told %v", r.notify.told)
	}
	if !strings.Contains(r.notify.what[0], "#7 was left ready") || !strings.Contains(r.notify.what[0], "A or B?") {
		t.Errorf("the user was told %q", r.notify.what[0])
	}
}

// A task that is no longer started (ended, cancelled, asked) is left alone.
func TestEndedLeavesATaskNotStarted(t *testing.T) {
	r := endedRig(t, `[]`)
	n := r.add(t, state.Waiting)
	if err := r.d.Ended(ctx, n, Outcome{Status: StatusQuestion, Question: "q"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := r.store.Get(ctx, n); got.State != state.Waiting || got.Question != "" {
		t.Errorf("task = %+v", got)
	}
}

// A wake forgets the ready head: the gate passes nothing while the
// developer works again.
func TestAWakeForgetsTheReadyHead(t *testing.T) {
	ci := &reasonOf{name: "ci", on: map[string]bool{}, head: "aaa"}
	r := newRig(t, 2, ci)
	n := r.add(t, state.PROpen)
	if err := r.store.SetReadyHeads(ctx, n, []state.Pull{{Number: 7, Branch: agent.TaskBranch(n), Head: "aaa"}}, 1); err != nil {
		t.Fatal(err)
	}
	ci.on[n] = true
	if err := r.d.Round(ctx); err != nil {
		t.Fatal(err)
	}
	if got, _ := r.store.Get(ctx, n); got.ReadyHeads[7] != "" || len(r.actor.wakes) != 1 {
		t.Errorf("ready head %q after %d wakes", got.ReadyHeads[7], len(r.actor.wakes))
	}
}
