package dispatch

import (
	"context"
	"log/slog"

	"github.com/yagihash/cage/internal/github"
	"github.com/yagihash/cage/internal/task"
)

// Actor is how the dispatcher acts on the world. A later part implements
// it with cage agent run; this version has only LogActor.
//
// Both methods return when the developer runs (it holds the task's lock,
// which is how the dispatcher counts developers), or with an error. They do
// not wait for it to end.
type Actor interface {
	// Start starts the developer on a task that waits, with the developer
	// prompt.
	Start(ctx context.Context, t task.Task) error
	// Wake wakes the developer of a task that has started. It resumes the
	// developer's session; it makes a new one (given the pull request and
	// the task) only when the session is too long or resuming fails
	// (ADR-037). That choice is the actor's, not the dispatcher's.
	Wake(ctx context.Context, w Wake) error
}

// Cleaner ends a task whose pull request has ended: it tells the store, and
// removes the worktree and the generated files, as cage agent clean does
// (ADR-035). It takes the task's lock, and leaves a task alone in which a
// developer runs (done is false then).
type Cleaner interface {
	Clean(ctx context.Context, t task.Task, to task.State) (done bool, err error)
}

// PullReader reads what became of the pull requests of a branch.
type PullReader interface {
	PullsOfBranch(ctx context.Context, repo, branch string) (github.BranchPulls, error)
}

// Notifier tells the user that a task needs a decision. Until the auditor
// exists it is the log (ADR-037).
type Notifier interface {
	Notify(ctx context.Context, t task.Task, msg string)
}

// LogActor only logs what it would do.
type LogActor struct{ Log *slog.Logger }

func (a LogActor) Start(_ context.Context, t task.Task) error {
	a.Log.Info("would start the developer", "task", t.Name, "title", t.Title)
	return nil
}

func (a LogActor) Wake(_ context.Context, w Wake) error {
	pull, head := w.Pull()
	a.Log.Info("would wake the developer", "task", w.Task.Name, "reasons", w.Reasons(), "pull", pull, "head", head, "message", w.Message())
	return nil
}

// LogNotifier tells the user in the log.
type LogNotifier struct{ Log *slog.Logger }

func (n LogNotifier) Notify(_ context.Context, t task.Task, msg string) {
	n.Log.Error("the user is needed", "task", t.Name, "title", t.Title, "msg", msg)
}
