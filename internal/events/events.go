// Package events lets GitHub tell cage's loops (dispatch, the gate, cage
// review) that a pull request changed, so that a round runs at once and not
// at the next interval.
package events

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"
)

// Source is GitHub's event subscriptions (a preview), as far as cage needs
// them. cli's ghEvents is its one implementation, which runs gh, with the
// user's gh login.
type Source interface {
	// Subscribe makes the subscription of pull request n of repo, or gets
	// the one that exists, and returns its ID.
	Subscribe(ctx context.Context, repo string, n int) (id string, err error)
	// Listen calls fn for each event of the subscription until ctx is done,
	// or the stream ends (the subscription ran out) or fails.
	Listen(ctx context.Context, id string, fn func()) error
	// Unsubscribe deletes the subscription.
	Unsubscribe(ctx context.Context, id string) error
}

// Hub holds the subscriptions, and wakes the parts that share them. An
// event is only a sign: a round reads the state from GitHub as it always
// does, and the interval stays as the net for what is missed (a subscription
// lasts 24 hours, none is kept while the stream is down, an event may come
// twice, and some changes make none, as a reaction).
//
// One subscription is kept for each pull request that a part asks for,
// however many do, because an account may have only so many. The one GitHub
// refuses is tried again later, and the interval alone serves it meanwhile.
type Hub struct {
	Source Source
	Repo   string
	Log    *slog.Logger
	// Retry is how long to wait after a failure of a subscription or its
	// stream (GitHub refuses one that is not allowed, or past the limit of
	// 100); zero means 5 minutes.
	Retry time.Duration

	mu    sync.Mutex
	parts map[*Part]bool
	subs  map[int]context.CancelFunc
	wg    sync.WaitGroup
	ctx   context.Context
}

// Part is one loop that is woken.
type Part struct {
	hub  *Hub
	wake chan struct{}
	all  bool
	want map[int]bool // guarded by hub.mu
}

// Part returns a part that is woken by the pull requests it asks for with
// Sync, or, with all, by those any part asks for.
func (h *Hub) Part(all bool) *Part {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.parts == nil {
		h.parts, h.subs = map[*Part]bool{}, map[int]context.CancelFunc{}
	}
	p := &Part{hub: h, wake: make(chan struct{}, 1), all: all}
	h.parts[p] = true
	return p
}

// Wake is signalled when a pull request changed.
func (p *Part) Wake() <-chan struct{} { return p.wake }

// Sync says which pull requests the part asks for: a subscription is made
// for each that has none, and those that no part asks for any more end.
func (p *Part) Sync(ctx context.Context, pulls []int) {
	h := p.hub
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.parts[p] {
		return // closed
	}
	if h.ctx == nil {
		h.ctx = ctx
	}
	p.want = map[int]bool{}
	for _, n := range pulls {
		p.want[n] = true
		if _, ok := h.subs[n]; ok {
			continue
		}
		c, cancel := context.WithCancel(h.ctx)
		h.subs[n] = cancel
		h.wg.Add(1)
		go func() { defer h.wg.Done(); h.keep(c, n) }()
	}
	h.endUnwanted()
}

// endUnwanted ends the subscriptions that no part asks for. h.mu is held.
func (h *Hub) endUnwanted() {
	for n, cancel := range h.subs {
		wanted := false
		for p := range h.parts {
			wanted = wanted || p.want[n]
		}
		if !wanted {
			cancel()
			delete(h.subs, n)
		}
	}
}

// Close takes the part out. The last one ends every subscription, and waits
// for the unsubscribing.
func (p *Part) Close() {
	h := p.hub
	h.mu.Lock()
	delete(h.parts, p)
	h.endUnwanted()
	last := len(h.parts) == 0
	h.mu.Unlock()
	if last {
		h.wg.Wait()
	}
}

// Wait returns when every subscription has ended, which they do once the ctx
// of the first Sync is done, whether or not each part was closed.
func (h *Hub) Wait() { h.wg.Wait() }

// Gap is how long a round waits after an event: for the events that follow
// it (a check suite, a review), and for GitHub's reads to show what it told.
const Gap = 5 * time.Second

// Next waits for the next round of a loop with an interval: tick is its
// ticker's, and p, which may be nil, wakes it earlier. It reports whether
// the round is the interval's, and false for ok once ctx is done.
func Next(ctx context.Context, tick <-chan time.Time, p *Part) (interval, ok bool) {
	return next(ctx, tick, p, Gap)
}

func next(ctx context.Context, tick <-chan time.Time, p *Part, gap time.Duration) (interval, ok bool) {
	var wake <-chan struct{}
	if p != nil {
		wake = p.wake
	}
	select {
	case <-ctx.Done():
		return false, false
	case <-tick:
		return true, true
	case <-wake:
	}
	// The interval's round, when it comes meanwhile, waits too, and takes the
	// events: at once, it may not read what they told of.
	if !sleep(ctx, gap) {
		return false, false
	}
	select {
	case <-tick:
		interval = true
	default:
	}
	select {
	case <-wake:
	default:
	}
	return interval, true
}

func (h *Hub) retry() time.Duration {
	if h.Retry > 0 {
		return h.Retry
	}
	return 5 * time.Minute
}

// keep holds the subscription of pull request n until ctx is done: it
// subscribes, listens, and does so again when the listening ends (the
// subscription lasts 24 hours). A failure is logged once, and tried again
// after Retry: the interval serves the pull request meanwhile.
func (h *Hub) keep(ctx context.Context, n int) {
	log := h.Log.With("pull", n)
	var failed string // what was last logged, to log each failure once
	first := true
	for ctx.Err() == nil {
		id, err := h.Source.Subscribe(ctx, h.Repo, n)
		if err == nil {
			if !first {
				// A change may have come while nothing listened: a round reads it.
				h.signal(n)
			}
			first = false
			start := time.Now()
			err = h.Source.Listen(ctx, id, func() { h.signal(n) })
			h.drop(n, id)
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
			if !sleep(ctx, h.retry()) {
				return
			}
		}
	}
}

// minListen is how long a listening must last to count as working.
const minListen = time.Minute

// signal wakes the parts that pull request n is for.
func (h *Hub) signal(n int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for p := range h.parts {
		if !p.all && !p.want[n] {
			continue
		}
		select {
		case p.wake <- struct{}{}:
		default:
		}
	}
}

// drop deletes the subscription of a pull request that is no more watched, or
// of any when cage stops (h.ctx is done, maybe before Close).
// One that stays for a stream that only ended is the same when it is made again.
func (h *Hub) drop(n int, id string) {
	h.mu.Lock()
	_, kept := h.subs[n]
	kept = kept && h.ctx.Err() == nil
	h.mu.Unlock()
	if kept {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := h.Source.Unsubscribe(ctx, id); err != nil {
		h.Log.Warn("cannot delete the event subscription", "pull", n, "err", err)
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
