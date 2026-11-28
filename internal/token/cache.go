package token

import (
	"context"
	"sync"
	"time"
)

// RefreshBefore is how long before its expiry a cached token is replaced. A
// token handed out is good for at least this long, so a request that is
// slow to reach GitHub does not arrive with an expired one. GitHub App
// tokens live an hour.
const RefreshBefore = 10 * time.Minute

// Source returns tokens.
type Source interface {
	Token(ctx context.Context, r Request) (string, error)
}

// Cache keeps one token per request and mints a new one when it is due.
// Concurrent calls for the same request share one mint and its outcome, a
// failure too; calls for different requests do not wait for each other. A
// failed mint is not kept: the next call after it tries again.
type Cache struct {
	Minter interface {
		Mint(ctx context.Context, r Request) (Token, error)
	}
	// Now is the clock; nil means time.Now.
	Now func() time.Time

	mu      sync.Mutex
	entries map[Request]*entry
}

type entry struct {
	tok       Token
	refreshAt time.Time
	mint      *mint // the mint in flight, if any
}

type mint struct {
	done chan struct{}
	tok  Token
	err  error
}

var _ Source = (*Cache)(nil)

// Token returns a token for r. It is good for at least RefreshBefore, or
// for half of its life when ghmint gave one that lives less than twice
// that.
func (c *Cache) Token(ctx context.Context, r Request) (string, error) {
	c.mu.Lock()
	if c.entries == nil {
		c.entries = map[Request]*entry{}
	}
	e, ok := c.entries[r]
	if !ok {
		e = &entry{}
		c.entries[r] = e
	}
	if e.tok.Value != "" && c.now().Before(e.refreshAt) {
		v := e.tok.Value
		c.mu.Unlock()
		return v, nil
	}
	m := e.mint
	if m == nil {
		m = &mint{done: make(chan struct{})}
		e.mint = m
		// Not tied to this caller: others wait for the same mint, and a
		// caller that gives up must not abort it for them. Mint has its
		// own time limit.
		go c.run(context.WithoutCancel(ctx), r, e, m)
	}
	c.mu.Unlock()
	select {
	case <-m.done:
		if m.err != nil {
			return "", m.err
		}
		return m.tok.Value, nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func (c *Cache) run(ctx context.Context, r Request, e *entry, m *mint) {
	start := c.now()
	m.tok, m.err = c.Minter.Mint(ctx, r)
	c.mu.Lock()
	defer c.mu.Unlock()
	e.mint = nil
	if m.err == nil {
		e.tok = m.tok
		e.refreshAt = refreshAt(start, m.tok.Expiry)
	}
	close(m.done)
}

// refreshAt is when a token minted at start and expiring at expiry is
// replaced: RefreshBefore before its expiry, or halfway through its life
// when it lives less than twice that (ghmint may hand out a token close to
// its end).
func refreshAt(start, expiry time.Time) time.Time {
	return expiry.Add(-min(RefreshBefore, expiry.Sub(start)/2))
}

func (c *Cache) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}
