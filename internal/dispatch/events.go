package dispatch

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/yagihash/cage/internal/gate"
)

// EventSource is GitHub's event subscriptions (gate.GitHub).
type EventSource interface {
	Subscribe(ctx context.Context, repo string, n int) (gate.Subscription, error)
	Unsubscribe(ctx context.Context, repo, id string) error
	Stream(ctx context.Context, repo, eventsURL string, fn func(gate.Event)) error
}

// Events lets GitHub tell dispatch that a pull request changed, so a round
// runs at once and not at the next interval. An event is only a sign: the
// round reads the state from GitHub as it always does, and the interval
// stays as the net for what is missed (a subscription lasts 24 hours, none
// is kept while the stream is down, and an event may come twice).
//
// A subscription is kept for each open pull request of a started task, no
// more, because an account may have only so many. The one GitHub refuses
// is tried again later, and the interval alone serves it meanwhile.
type Events struct {
	Source EventSource
	Repo   string
	Log    *slog.Logger
	// Retry is how long to wait after a failure of a subscription or its
	// stream; zero means 1 minute.
	Retry time.Duration

	wake chan struct{}
	mu   sync.Mutex
	subs map[int]context.CancelFunc
	wg   sync.WaitGroup
	ctx  context.Context
}

// Wake is signalled when a pull request changed.
func (e *Events) Wake() <-chan struct{} {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.init()
	return e.wake
}

func (e *Events) init() {
	if e.wake == nil {
		e.wake = make(chan struct{}, 1)
		e.subs = map[int]context.CancelFunc{}
	}
}

// Sync makes the subscriptions those of pulls: it starts one for a pull
// request that has none and ends the ones of pull requests no longer there.
func (e *Events) Sync(ctx context.Context, pulls []int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.init()
	if e.ctx == nil {
		e.ctx = ctx
	}
	want := map[int]bool{}
	for _, n := range pulls {
		want[n] = true
		if _, ok := e.subs[n]; ok {
			continue
		}
		c, cancel := context.WithCancel(e.ctx)
		e.subs[n] = cancel
		e.wg.Add(1)
		go func() { defer e.wg.Done(); e.keep(c, n) }()
	}
	for n, cancel := range e.subs {
		if !want[n] {
			cancel()
			delete(e.subs, n)
		}
	}
}

// Close ends every subscription and waits for the unsubscribing.
func (e *Events) Close() {
	e.mu.Lock()
	e.init()
	for n, cancel := range e.subs {
		cancel()
		delete(e.subs, n)
	}
	e.mu.Unlock()
	e.wg.Wait()
}

func (e *Events) retry() time.Duration {
	if e.Retry > 0 {
		return e.Retry
	}
	return time.Minute
}

// keep holds the subscription of pull request n until ctx is done: it
// subscribes, reads the stream, and subscribes again when the stream ends or
// the subscription runs out.
func (e *Events) keep(ctx context.Context, n int) {
	log := e.Log.With("pull", n)
	var failed string // what was last logged, to log each failure once
	first := true
	for ctx.Err() == nil {
		sub, err := e.Source.Subscribe(ctx, e.Repo, n)
		if err == nil {
			if failed != "" {
				log.Info("the event subscription works again")
				failed = ""
			}
			var expired bool
			expired, err = e.read(ctx, sub, !first)
			first = false
			e.drop(n, sub)
			if err == nil && !expired && ctx.Err() == nil && !sleep(ctx, streamGap) {
				return // a stream that ends at once is not asked again at once
			}
		}
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			if msg := errMsg(err); msg != failed {
				failed = msg
				log.Warn("no event subscription; the interval serves the pull request until it works", "err", err)
			}
			if !sleep(ctx, e.retry()) {
				return
			}
		}
	}
}

func errMsg(err error) string {
	var se *gate.SubscribeError
	if errors.As(err, &se) {
		return fmt.Sprint(se.Status)
	}
	return err.Error()
}

// read reads the stream of sub until it ends or sub expires (a little
// before, so that none is missed).
func (e *Events) read(ctx context.Context, sub gate.Subscription, again bool) (expired bool, err error) {
	rctx := ctx
	if !sub.ExpiresAt.IsZero() {
		var cancel context.CancelFunc
		rctx, cancel = context.WithDeadline(ctx, sub.ExpiresAt.Add(-5*time.Minute))
		defer cancel()
	}
	if again {
		// A change may have come while there was no stream: a round reads it.
		e.signal()
	}
	err = e.Source.Stream(rctx, e.Repo, sub.EventsURL, func(gate.Event) { e.signal() })
	if rctx.Err() != nil && ctx.Err() == nil {
		return true, nil // it ran out: subscribe again
	}
	return false, err
}

// streamGap is the wait after a stream that ended without a failure.
const streamGap = 5 * time.Second

func (e *Events) signal() {
	select {
	case e.wake <- struct{}{}:
	default:
	}
}

// drop deletes the subscription of a pull request that is no more watched.
// One that stays for a stream that only ended is the same when it is made again.
func (e *Events) drop(n int, sub gate.Subscription) {
	e.mu.Lock()
	_, kept := e.subs[n]
	e.mu.Unlock()
	if kept {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := e.Source.Unsubscribe(ctx, e.Repo, sub.ID); err != nil {
		e.Log.Warn("cannot delete the event subscription", "pull", n, "err", err)
	}
}

func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
