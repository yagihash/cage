package dispatch

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/yagihash/cage/internal/gate"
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

func newEvents(src EventSource) *Events {
	return &Events{Source: src, Repo: "o/r", Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Retry: 20 * time.Millisecond}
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
	e.Retry = 200 * time.Millisecond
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

func TestWakeOfRateLimit(t *testing.T) {
	w := make(chan struct{})
	if wakeOf(w, nil) == nil || wakeOf(w, &gate.RateLimitError{}) != nil {
		t.Fatal("wakeOf")
	}
}

// A stop that comes before Close (in a round) still deletes the
// subscriptions; a stream that only ended keeps its own.
func TestEventsAreUnsubscribedWhenDispatchStops(t *testing.T) {
	src := &fakeSource{}
	e := newEvents(src)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e.Sync(ctx, []int{1, 2})
	eventually(t, "two subscriptions", func() bool { s, _ := src.counts(); return s == 2 })
	cancel()
	e.wg.Wait()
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
