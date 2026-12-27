package events

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"
)

type fakeSource struct {
	mu       sync.Mutex
	subbed   []int
	unsubbed []string
	refuse   bool
	streams  map[string]chan struct{}
}

func (f *fakeSource) Subscribe(_ context.Context, _ string, n int) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.refuse {
		return "", errors.New("HTTP 403: not enabled for this account")
	}
	f.subbed = append(f.subbed, n)
	id := string(rune('a' + n))
	if f.streams == nil {
		f.streams = map[string]chan struct{}{}
	}
	f.streams[id] = make(chan struct{}, 4)
	return id, nil
}

func (f *fakeSource) Unsubscribe(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.unsubbed = append(f.unsubbed, id)
	return nil
}

func (f *fakeSource) Listen(ctx context.Context, id string, fn func()) error {
	f.mu.Lock()
	ch := f.streams[id]
	f.mu.Unlock()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ch:
			fn()
		}
	}
}

func (f *fakeSource) counts() (int, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.subbed), len(f.unsubbed)
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for i := 0; i < 200; i++ {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out: %s", what)
}

func newEvents(src Source) *Part {
	return (&Hub{Source: src, Repo: "o/r", Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Retry: 20 * time.Millisecond}).Part(false)
}

func TestEventsWakeAndUnsubscribe(t *testing.T) {
	src := &fakeSource{}
	e := newEvents(src)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	wake := e.Wake()
	e.Sync(ctx, []int{1, 2})
	eventually(t, "two subscriptions", func() bool { s, _ := src.counts(); return s == 2 })
	select {
	case <-wake:
		t.Fatal("woken before any event")
	default:
	}
	src.mu.Lock()
	src.streams["b"] <- struct{}{}
	src.mu.Unlock()
	select {
	case <-wake:
	case <-time.After(2 * time.Second):
		t.Fatal("an event did not wake")
	}
	// Sync again with the same pull requests makes no more subscriptions.
	e.Sync(ctx, []int{1, 2})
	// Pull request 2 closes: its subscription is deleted.
	e.Sync(ctx, []int{1})
	eventually(t, "unsubscribed", func() bool { _, u := src.counts(); return u == 1 })
	e.Close()
	if s, u := src.counts(); s != 2 || u != 2 {
		t.Fatalf("subscribed %d, unsubscribed %d", s, u)
	}
}

func TestEventsRefusedIsRetried(t *testing.T) {
	src := &fakeSource{refuse: true}
	e := newEvents(src)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e.Sync(ctx, []int{1})
	time.Sleep(60 * time.Millisecond)
	src.mu.Lock()
	src.refuse = false
	src.mu.Unlock()
	eventually(t, "subscribed after the refusal", func() bool { s, _ := src.counts(); return s == 1 })
	e.Close()
}

type shortSource struct{ fakeSource }

func (s *shortSource) Listen(context.Context, string, func()) error { return nil }

// A listening that ends at once is not started again at once, and wakes nothing.
func TestEventsShortListeningBacksOff(t *testing.T) {
	src := &shortSource{}
	e := newEvents(src)
	e.hub.Retry = 200 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	wake := e.Wake()
	e.Sync(ctx, []int{1})
	time.Sleep(100 * time.Millisecond)
	if s, _ := src.counts(); s != 1 {
		t.Errorf("subscribed %d times", s)
	}
	select {
	case <-wake:
		t.Error("woken by a listening that did nothing")
	default:
	}
	e.Close()
}

// A stop that comes before Close (in a round) still deletes the
// subscriptions; a stream that only ended keeps its own.
func TestEventsAreUnsubscribedWhenCageStops(t *testing.T) {
	src := &fakeSource{}
	e := newEvents(src)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e.Sync(ctx, []int{1, 2})
	eventually(t, "two subscriptions", func() bool { s, _ := src.counts(); return s == 2 })
	cancel()
	e.hub.wg.Wait()
	e.Close()
	if s, u := src.counts(); s != 2 || u != 2 {
		t.Errorf("subscribed %d, unsubscribed %d", s, u)
	}
	short := &shortSource{}
	e = newEvents(short)
	e.Sync(context.Background(), []int{1})
	eventually(t, "a second subscription", func() bool { s, _ := short.counts(); return s >= 2 })
	if _, u := short.counts(); u != 0 {
		t.Errorf("%d deleted while the pull request is watched", u)
	}
	e.Close()
}

// Parts share one subscription of a pull request: it ends once none asks for
// it. A part is woken by what it asks for, or by all.
func TestPartsShareTheSubscriptions(t *testing.T) {
	src := &fakeSource{}
	tasks := newEvents(src)
	gate, review := tasks.hub.Part(true), tasks.hub.Part(true)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tasks.Sync(ctx, []int{1})
	gate.Sync(ctx, []int{1, 2})
	eventually(t, "two subscriptions", func() bool { s, _ := src.counts(); return s == 2 })
	send := func(id string) {
		src.mu.Lock()
		defer src.mu.Unlock()
		src.streams[id] <- struct{}{}
	}
	woken := func(p *Part) bool {
		select {
		case <-p.Wake():
			return true
		case <-time.After(100 * time.Millisecond):
			return false
		}
	}
	eventually(t, "the streams", func() bool { src.mu.Lock(); defer src.mu.Unlock(); return len(src.streams) == 2 })
	send("c") // pull request 2, which is no task's
	if !woken(gate) || !woken(review) || woken(tasks) {
		t.Error("pull request 2 is the gate's and the review's, not dispatch's")
	}
	send("b")
	if !woken(gate) || !woken(review) || !woken(tasks) {
		t.Error("pull request 1 is everyone's")
	}
	// The task ended; the gate still asks for its pull request.
	tasks.Sync(ctx, nil)
	tasks.Close()
	time.Sleep(20 * time.Millisecond)
	if _, u := src.counts(); u != 0 {
		t.Errorf("%d deleted while the gate asks for them", u)
	}
	gate.Close() // does not wait for the last part
	review.Close()
	if s, u := src.counts(); s != 2 || u != 2 {
		t.Errorf("subscribed %d, unsubscribed %d", s, u)
	}
}

func TestNext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	tick := make(chan time.Time, 1)
	p := newEvents(&fakeSource{})
	const gap = 10 * time.Millisecond
	p.wake <- struct{}{}
	if interval, ok := next(ctx, tick, p, gap); interval || !ok {
		t.Errorf("an event: %v, %v", interval, ok)
	}
	tick <- time.Now()
	if interval, ok := next(ctx, tick, nil, gap); !interval || !ok {
		t.Errorf("the interval, with no events: %v, %v", interval, ok)
	}
	// Both: the round is the interval's, and the event is taken with it.
	p.wake <- struct{}{}
	go func() { time.Sleep(gap); tick <- time.Now() }()
	start := time.Now()
	if interval, ok := next(ctx, tick, p, 5*gap); !interval || !ok || time.Since(start) < 5*gap {
		t.Errorf("both: %v, %v after %s", interval, ok, time.Since(start))
	}
	select {
	case <-p.wake:
		t.Error("the event was not taken")
	default:
	}
	cancel()
	if _, ok := next(ctx, tick, p, gap); ok {
		t.Error("ctx is done")
	}
}
