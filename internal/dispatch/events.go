package dispatch

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"
)

// EventSource is GitHub's event subscriptions (a preview), as far as
// dispatch needs them. cli's ghEvents is its one implementation, which runs
// gh: GitHub opens the preview to the GitHub CLI's own requests only. The
// first one, over REST and SSE with gate.GitHub, is in the history of the
// branch that added this (feat/event-subscriptions), for the day cage's own
// client is let in.
type EventSource interface {
	// Subscribe makes the subscription of pull request n of repo, or gets
	// the one that exists, and returns its ID.
	Subscribe(ctx context.Context, repo string, n int) (id string, err error)
	// Listen calls fn for each event of the subscription until ctx is done,
	// or the stream ends (the subscription ran out) or fails.
	Listen(ctx context.Context, id string, fn func()) error
	// Unsubscribe deletes the subscription.
	Unsubscribe(ctx context.Context, id string) error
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
	// stream (GitHub refuses one that is not allowed, or past the limit of
	// 100); zero means 5 minutes.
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
	return 5 * time.Minute
}

// keep holds the subscription of pull request n until ctx is done: it
// subscribes, listens, and does so again when the listening ends (the
// subscription lasts 24 hours). A failure is logged once, and tried again
// after Retry: the interval serves the pull request meanwhile.
func (e *Events) keep(ctx context.Context, n int) {
	log := e.Log.With("pull", n)
	var failed string // what was last logged, to log each failure once
	first := true
	for ctx.Err() == nil {
		id, err := e.Source.Subscribe(ctx, e.Repo, n)
		if err == nil {
			if !first {
				// A change may have come while nothing listened: a round reads it.
				e.signal()
			}
			first = false
			start := time.Now()
			err = e.Source.Listen(ctx, id, e.signal)
			e.drop(n, id)
			switch {
			case ctx.Err() != nil:
			case time.Since(start) < minListen:
				// A listening that ends at once (or fails) is not started again
				// at once, and does not count as working.
				if err == nil {
					err = errors.New("the listening ended at once")
				}
			default:
				if failed != "" {
					log.Info("the event subscription works again")
					failed = ""
				}
				err = nil
			}
		}
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			if msg := err.Error(); msg != failed {
				failed = msg
				log.Warn("no event subscription; the interval serves the pull request until it works", "err", err)
			}
			if !sleep(ctx, e.retry()) {
				return
			}
		}
	}
}

// minListen is how long a listening must last to count as working.
const minListen = time.Minute

func (e *Events) signal() {
	select {
	case e.wake <- struct{}{}:
	default:
	}
}

// drop deletes the subscription of a pull request that is no more watched, or
// of any when dispatch stops (e.ctx is done, maybe before Close).
// One that stays for a stream that only ended is the same when it is made again.
func (e *Events) drop(n int, id string) {
	e.mu.Lock()
	_, kept := e.subs[n]
	kept = kept && e.ctx.Err() == nil
	e.mu.Unlock()
	if kept {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := e.Source.Unsubscribe(ctx, id); err != nil {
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
