package dispatch

import (
	"context"
	"log/slog"
	"time"

	"github.com/yagihash/cage/internal/notice"
	"github.com/yagihash/cage/internal/state"
)

// Actor is how the dispatcher acts on the world. cage dispatch implements
// it with cage agent run; LogActor only logs.
//
// Both methods return when the developer runs (it holds the task's lock,
// which is how the dispatcher counts developers), or with an error. They do
// not wait for it to end.
type Actor interface {
	// Start starts the developer on a task that waits, with the developer
	// prompt.
	Start(ctx context.Context, t state.Task) error
	// Wake wakes the developer of a task that has started. It resumes the
	// developer's session; it makes a new one (given the pull request and
	// the task) only when the session is too long or resuming fails. That choice is the actor's, not the dispatcher's.
	Wake(ctx context.Context, w Wake) error
}

// Cleaner ends a task whose pull request has ended: it tells the store, and
// removes the worktree and the generated files, as cage agent clean does. It takes the task's lock, and leaves a task alone in which a
// developer runs (done is false then). With to cancelled, the task is
// cancelled already, whatever its pull requests are: only its files are
// removed, and a task with none left is done at once, without the lock.
type Cleaner interface {
	Clean(ctx context.Context, t state.Task, to state.State) (done bool, err error)
}

// Notifier tells the user that a task needs a decision. kind says what
// it is about, for whoever acts on it.
type Notifier interface {
	Notify(ctx context.Context, t state.Task, kind notice.Kind, msg string)
	// Remind tells the operator of a reminder, once for its key. Unlike
	// Notify, it says when it could not, so that it is tried again.
	Remind(ctx context.Context, task, msg, key string) error
	// NotifyOnce is Notify, unless key was told of already. It reports
	// whether key has been told of, now or before.
	NotifyOnce(ctx context.Context, t state.Task, kind notice.Kind, key, msg string) bool
}

// LogActor only logs what it would do.
type LogActor struct{ Log *slog.Logger }

func (a LogActor) Start(_ context.Context, t state.Task) error {
	a.Log.Info("would start the developer", "task", t.Name, "title", t.Title)
	return nil
}

func (a LogActor) Wake(_ context.Context, w Wake) error {
	a.Log.Info("would wake the developer", "task", w.Task.Name, "why", w.Why, "pull", w.Pull, "head", w.Head, "message", w.Message)
	return nil
}

// LogNotifier tells the user in the log.
type LogNotifier struct{ Log *slog.Logger }

func (n LogNotifier) Notify(_ context.Context, t state.Task, kind notice.Kind, msg string) {
	n.Log.Error("the user is needed", "task", t.Name, "title", t.Title, "kind", string(kind), "msg", msg)
}

func (n LogNotifier) Remind(_ context.Context, task, msg, _ string) error {
	n.Log.Info("a reminder of the operator's", "task", task, "msg", msg)
	return nil
}

func (n LogNotifier) NotifyOnce(ctx context.Context, t state.Task, kind notice.Kind, _, msg string) bool {
	n.Notify(ctx, t, kind, msg)
	return true
}

// FileNotifier tells the user in the log, and in the notices file, which
// the operator follows (cage notices --next, in the background) to hear of it at once. A
// notice that cannot be written is said in the log: the log has it either way.
type FileNotifier struct {
	LogNotifier
	Path string
	Now  func() time.Time
}

func (n FileNotifier) Notify(ctx context.Context, t state.Task, kind notice.Kind, msg string) {
	n.LogNotifier.Notify(ctx, t, kind, msg)
	if err := notice.Write(n.Path, n.now(), notice.Notice{Task: t.Name, Kind: kind, Text: msg}); err != nil {
		n.Log.Warn("cannot write the notice to its file", "path", n.Path, "err", err)
	}
}

func (n FileNotifier) Remind(ctx context.Context, task, msg, key string) error {
	wrote, err := notice.WriteOnce(n.Path, n.now(), notice.Notice{Task: task, Kind: notice.Reminder, Text: msg, Key: key})
	if err != nil || !wrote {
		return err
	}
	return n.LogNotifier.Remind(ctx, task, msg, key)
}

func (n FileNotifier) now() func() time.Time {
	if n.Now != nil {
		return n.Now
	}
	return time.Now
}

// NotifyOnce writes the notice under its key, and says it in the log if it
// is new. One that cannot be written is tried again at the next call.
func (n FileNotifier) NotifyOnce(_ context.Context, t state.Task, kind notice.Kind, key, msg string) bool {
	now := time.Now
	if n.Now != nil {
		now = n.Now
	}
	wrote, err := notice.WriteOnce(n.Path, now, notice.Notice{Task: t.Name, Kind: kind, Text: msg, Key: key})
	if err != nil {
		n.Log.Warn("cannot write the notice to its file", "path", n.Path, "err", err)
		return false
	}
	if wrote {
		n.Log.Info("told the operator", "task", t.Name, "title", t.Title, "kind", string(kind), "msg", msg)
	}
	return true
}
