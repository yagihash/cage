package dispatch

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/yagihash/cage/internal/gate"
	"github.com/yagihash/cage/internal/github"
	"github.com/yagihash/cage/internal/task"
	"github.com/yagihash/cage/internal/testenv"
)

// stalledInput answers the open pull requests of cage/t with pulls, and the
// branch's refs with refs.
func stalledInput(t *testing.T, state task.State, pulls, refs string) Input {
	t.Helper()
	testenv.NeedsPorts(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.EscapedPath() {
		case "/repos/o/r/pulls":
			if r.URL.Query().Get("head") != "o:cage/t" || r.URL.Query().Get("state") != "open" {
				t.Errorf("unexpected %s", r.URL)
			}
			w.Write([]byte(pulls))
		case "/repos/o/r/git/matching-refs/heads/cage/t":
			w.Write([]byte(refs))
		default:
			t.Errorf("unexpected %s", r.URL)
		}
	}))
	t.Cleanup(srv.Close)
	return Input{Task: task.Task{Name: "t", State: state}, Repo: "o/r", Branch: "cage/t", GitHub: github.New(&gate.GitHub{
		Base: srv.URL, Token: func(context.Context, string) (string, error) { return "t", nil }, HTTPClient: srv.Client(),
	})}
}

func TestNoPullReason(t *testing.T) {
	const branch = `[{"ref":"refs/heads/cage/t","object":{"sha":"abc"}},{"ref":"refs/heads/cage/t2","object":{"sha":"zzz"}}]`
	for name, c := range map[string]struct {
		state       task.State
		pulls, refs string
		head        string // "" for no finding
	}{
		"no pull, a branch":      {task.Running, `[]`, branch, "abc"},
		"no pull, no branch":     {task.Running, `[]`, `[{"ref":"refs/heads/cage/t2","object":{"sha":"zzz"}}]`, noBranch},
		"no pull, nothing":       {task.Running, `[]`, `[]`, noBranch},
		"an open pull":           {task.Running, `[{"number":7,"head":{"sha":"abc"}}]`, branch, ""},
		"pr_open is not running": {task.PROpen, `[]`, branch, ""},
	} {
		in := stalledInput(t, c.state, c.pulls, c.refs)
		f, err := NoPull{}.Check(context.Background(), in)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if c.head == "" {
			if f != nil {
				t.Errorf("%s: %+v", name, f)
			}
			continue
		}
		if f == nil || f.Reason != "no-pr" || f.Kind != Fix || f.Head != c.head || !strings.Contains(f.Message, "open the pull request as a draft") {
			t.Errorf("%s: %+v", name, f)
		}
	}
}

func TestDraftReason(t *testing.T) {
	for name, c := range map[string]struct {
		pulls string
		hold  bool
	}{
		"a draft": {`[{"number":7,"draft":true,"head":{"sha":"abc"}}]`, true},
		"ready":   {`[{"number":7,"draft":false,"head":{"sha":"abc"}}]`, false},
		"no pull": {`[]`, false},
	} {
		f, err := Draft{}.Check(context.Background(), stalledInput(t, task.PROpen, c.pulls, ""))
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if (f != nil) != c.hold {
			t.Errorf("%s: %+v", name, f)
			continue
		}
		if f != nil && (f.Reason != "draft" || f.Pull != 7 || f.Head != "abc" || !strings.Contains(f.Message, "gh pr ready") || !strings.Contains(f.Message, "waiting for the user's decision")) {
			t.Errorf("%s: %+v", name, f)
		}
	}
}

// A developer that never takes the task (claude not found) is woken once
// more, and then the task goes to the user: the wake that did not start
// counts, and the head (no branch) did not move.
func TestNotStartedWakesGoToTheUser(t *testing.T) {
	np := &reasonOf{name: "no-pr", on: map[string]bool{}, head: noBranch}
	r := newRig(t, 2, np)
	name := r.add(t, task.Running)
	np.on[name] = true
	r.actor.err = fmt.Errorf("%w: exit status 127", ErrNotStarted)
	if err := r.d.Round(ctx); err == nil || !strings.Contains(err.Error(), "before it held the lock") {
		t.Fatalf("Round = %v", err)
	}
	if got, _ := r.store.Wakes(ctx, name); got["no-pr"] != (task.WakeCount{N: 1, Head: noBranch}) {
		t.Fatalf("a wake that did not start is not counted: %v", got)
	}
	if err := r.d.Round(ctx); err != nil {
		t.Fatal(err)
	}
	if len(r.actor.wakes) != 1 || len(r.notify.told) != 1 || r.state(t, name) != task.DesignQuestion {
		t.Errorf("%d wakes, told %v, state %s; want 1 wake, the user told, a design question", len(r.actor.wakes), r.notify.told, r.state(t, name))
	}
}

// Another failed wake (a lock wait that timed out: it may have started
// late) is not counted.
func TestOtherFailedWakesAreNotCounted(t *testing.T) {
	np := &reasonOf{name: "no-pr", on: map[string]bool{}, head: noBranch}
	r := newRig(t, 2, np)
	name := r.add(t, task.Running)
	np.on[name] = true
	r.actor.err = fmt.Errorf("the developer does not hold the lock after 5m0s")
	r.d.Round(ctx)
	if got, _ := r.store.Wakes(ctx, name); got["no-pr"].N != 0 {
		t.Errorf("counted: %v", got)
	}
}
