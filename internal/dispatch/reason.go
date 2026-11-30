package dispatch

import (
	"context"
	"fmt"
	"strings"

	"github.com/yagihash/cage/internal/github"
	"github.com/yagihash/cage/internal/task"
)

// Input is what a reason is asked about: one task that has started.
type Input struct {
	Task   task.Task
	Repo   string
	Branch string
	// GitHub reads with the user's gh login. It is nil in a test that
	// does not need it.
	GitHub *github.Client
}

// Kind says what the task waits for.
type Kind int

const (
	// Fix: the developer can mend it, so it is woken.
	Fix Kind = iota
	// Waiting: someone else's move (the user's approval, the gate). No
	// developer can mend it, so nobody is woken.
	Waiting
	// Mended: the reason has been mended, not just gone for a while. It
	// wakes nobody; the dispatcher forgets the reason's count of wakes
	// (ADR-20261129T113403Z-792ee6fb, which partly replaces ADR-037). A reason that is only absent (CI still running, GitHub has
	// not computed mergeable, no review yet on the new head) returns nil
	// instead, and its count stays.
	Mended
)

// Finding is what a reason answers when it has something to say: it holds
// (Fix or Waiting), or it has been mended (Mended, which carries only Kind;
// Reason, Pull, Head and Message are empty). A reason that neither holds nor
// was mended answers nil.
type Finding struct {
	// Reason is the reason's name, which counts the wakes (ADR-037).
	Reason string
	Kind   Kind
	// Pull is the number of the pull request, 0 if the reason has none.
	Pull int
	// Head is the head commit of the pull request the reason saw. A Fix
	// that holds again on the same head, after a wake, is not mended by
	// waking (ADR-037). Empty if the reason has no pull request.
	Head string
	// Message is what the developer is told for this reason: its own,
	// with what it needs to act (the pull request, what failed).
	Message string
}

// Reason is one cause to wake a developer, or a thing a task waits for.
// Each is asked once a round for each task that has started and has no
// developer running. It reads; it never acts.
type Reason interface {
	// Name is stable: it keys the count of wakes in the store.
	Name() string
	// Check returns nil when the reason does not hold now, and a Finding of
	// kind Mended when it does not hold because it is mended: the reason
	// itself says which, as only it knows what mending is (CI passed on the
	// head, the reviewer approved, the pull request is mergeable). An error
	// means it could not be told: the task is left alone this round.
	Check(ctx context.Context, in Input) (*Finding, error)
}

// Noop is a reason that never holds. It is the only one in this version;
// the others plug in later, one pull request each (ADR-037).
type Noop struct{}

func (Noop) Name() string                                   { return "noop" }
func (Noop) Check(context.Context, Input) (*Finding, error) { return nil, nil }

// Wake is the developer to wake, and what to tell it.
type Wake struct {
	Task     task.Task
	Findings []Finding
}

// Reasons are the names of the findings.
func (w Wake) Reasons() []string {
	var out []string
	for _, f := range w.Findings {
		out = append(out, f.Reason)
	}
	return out
}

// Pull is the pull request the wake is about (0 if none), and Head its head
// commit at the time; the findings read the same pull request.
func (w Wake) Pull() (n int, head string) {
	for _, f := range w.Findings {
		if f.Pull != 0 {
			return f.Pull, f.Head
		}
	}
	return 0, ""
}

// Message is the one message that wakes the developer: every reason found
// at once goes in it, each with its own text (ADR-037).
func (w Wake) Message() string {
	var b strings.Builder
	fmt.Fprintf(&b, "You are woken for task %s: %d thing(s) need you. Fix each, then push and go on as your instructions say.", w.Task.Name, len(w.Findings))
	for _, f := range w.Findings {
		fmt.Fprintf(&b, "\n\n## %s\n\n%s", f.Reason, strings.TrimSpace(f.Message))
	}
	return b.String()
}
