package dispatch

import (
	"context"
	"fmt"
	"maps"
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
	return endedRigSaying(t, pulls, func() string { return "[]" })
}

// endedRigSaying is endedRig whose pull requests' timelines (a JSON list)
// are what timeline says; "" fails the read.
func endedRigSaying(t *testing.T, pulls string, timeline func() string) *rig {
	t.Helper()
	testenv.NeedsPorts(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if branch, ok := strings.CutPrefix(r.URL.Path, "/repos/o/r/git/matching-refs/heads/"); ok {
			fmt.Fprintf(w, `[{"ref":"refs/heads/%s","object":{"sha":"h1"}}]`, branch)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/repos/o/r/issues/") && strings.HasSuffix(r.URL.Path, "/timeline") {
			tl := timeline()
			if tl == "" {
				http.Error(w, "down", http.StatusBadGateway)
			}
			w.Write([]byte(tl))
			return
		}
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

// A run that ends saying ready, with the pull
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
	if !strings.Contains(r.notify.what[0], "Pull requests #7 were left ready") || !strings.Contains(r.notify.what[0], "A or B?") {
		t.Errorf("the user was told %q", r.notify.what[0])
	}
}

// A question with no text in its question field is read from the report;
// one with text keeps it; with neither, the user is told to see the
// session.
func TestEndedQuestionFallsBackToTheReport(t *testing.T) {
	const none = "(the developer asked a question with no text: see its session)"
	for name, c := range map[string]struct {
		question, report, want string
	}{
		"report only": {" \n\t", "  A or B?\n", "A or B?"},
		"both":        {"A or B?", "I did X.", "A or B?"},
		"neither":     {"", " ", none},
		"no question": {"", "C or D?", "C or D?"},
	} {
		t.Run(name, func(t *testing.T) {
			r := endedRig(t, `[]`)
			n := r.add(t, state.PROpen)
			if err := r.d.Ended(ctx, n, Outcome{Status: StatusQuestion, Question: c.question, Report: c.report}); err != nil {
				t.Fatal(err)
			}
			got, _ := r.store.Get(ctx, n)
			if got.State != state.DesignQuestion || got.Question != c.want {
				t.Errorf("task = %s, question %q; want %q", got.State, got.Question, c.want)
			}
			if len(r.notify.what) != 1 || !strings.HasSuffix(r.notify.what[0], "\n\n"+c.want) {
				t.Errorf("the user was told %q", r.notify.what)
			}
		})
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

// A stack is ready only when every open pull request is: a draft left
// among them keeps nothing; all ready keeps each one's head.
func TestEndedReadyOnAStack(t *testing.T) {
	for name, c := range map[string]struct {
		draft bool
		want  map[int]string
	}{
		"all ready":    {false, map[int]string{7: "h1", 8: "h2"}},
		"one is draft": {true, nil},
	} {
		t.Run(name, func(t *testing.T) {
			testenv.NeedsPorts(t)
			r := newRig(t, 2)
			n := r.add(t, state.PROpen)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				switch req.URL.Query().Get("head") {
				case "":
					fmt.Fprintf(w, `[{"ref":"refs/heads/%s","object":{"sha":"h1"}},{"ref":"refs/heads/%s","object":{"sha":"h2"}}]`, agent.StackBranch(n, 1), agent.StackBranch(n, 2))
				case "o:" + agent.StackBranch(n, 1):
					w.Write([]byte(`[{"number":7,"head":{"sha":"h1"},"base":{"ref":"main"}}]`))
				default:
					fmt.Fprintf(w, `[{"number":8,"draft":%v,"head":{"sha":"h2"},"base":{"ref":"%s"}}]`, c.draft, agent.StackBranch(n, 1))
				}
			}))
			t.Cleanup(srv.Close)
			r.d.Repo = "o/r"
			r.d.GitHub = github.New(&gate.GitHub{Base: srv.URL, Token: func(context.Context, string) (string, error) { return "t", nil }, HTTPClient: srv.Client()})
			if err := r.d.Ended(ctx, n, Outcome{Status: StatusReady}); err != nil {
				t.Fatal(err)
			}
			if got, _ := r.store.Get(ctx, n); !maps.Equal(got.ReadyHeads, c.want) {
				t.Errorf("ready heads = %v; want %v", got.ReadyHeads, c.want)
			}
		})
	}
}

// A run that ends to wait for CI keeps the heads of its open pull requests,
// drafts too, and when it ended; with none open, it changes nothing.
func TestEndedWaitingForCI(t *testing.T) {
	for name, c := range map[string]struct {
		pulls string
		want  map[int]string
	}{
		"draft": {`[{"number":7,"draft":true,"head":{"sha":"h1"}}]`, map[int]string{7: "h1"}},
		"none":  {`[]`, nil},
	} {
		t.Run(name, func(t *testing.T) {
			r := endedRig(t, c.pulls)
			n := r.add(t, state.PROpen)
			if err := r.d.Ended(ctx, n, Outcome{Status: StatusCI}); err != nil {
				t.Fatal(err)
			}
			got, _ := r.store.Get(ctx, n)
			if !maps.Equal(got.CIHeads, c.want) || got.CISince.IsZero() != (c.want == nil) || len(got.ReadyHeads) != 0 {
				t.Errorf("CI heads = %v since %v, ready heads %v; want %v", got.CIHeads, got.CISince, got.ReadyHeads, c.want)
			}
		})
	}
}
