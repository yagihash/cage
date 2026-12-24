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

// StaleAfter is how long before its expiry a cached token stops being
// handed out while a new one is being minted.
const StaleAfter = time.Minute

// Source returns tokens.
type Source interface {
	Token(ctx context.Context, r Request) (string, error)
}

// Cache keeps one token per request and mints a new one when it is due.
// Concurrent calls for the same request share one mint and its outcome, a
// failure too; calls for different requests do not wait for each other. A
// failed mint is not kept: the next call after it tries again, and a token
// that is still usable stays.
type Cache struct {
	Minter interface {
		Mint(ctx context.Context, r Request) (Token, error)
	}
	// Now is the clock; nil means time.Now.
	Now func() time.Time

	mu      sync.Mutex
	entries map[Request]*entry
	waiting func() // for tests: called when a call starts waiting for a mint
}

type entry struct {
	tok       Token
	minted    time.Time // when the mint of tok started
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
// that. Past that point a new one is minted in the background, and the old
// one is handed out until StaleAfter before its expiry: a slow or failing
// ghmint does not hold up or fail requests while a usable token is in hand.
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
	now := c.now()
	if e.tok.Value != "" && now.Before(e.refreshAt) {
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
	if e.tok.Value != "" && now.Before(e.tok.Expiry.Add(-StaleAfter)) {
		v := e.tok.Value
		c.mu.Unlock()
		return v, nil
	}
	c.mu.Unlock()
	if c.waiting != nil {
		c.waiting()
	}
	select {
	case <-m.done:
	case <-ctx.Done():
		select {
		case <-m.done: // ready too: the token is worth more than the error
		default:
			return "", ctx.Err()
		}
	}
	if m.err != nil {
		return "", m.err
	}
	return m.tok.Value, nil
}

func (c *Cache) run(ctx context.Context, r Request, e *entry, m *mint) {
	start := c.now()
	m.tok, m.err = c.Minter.Mint(ctx, r)
	c.mu.Lock()
	defer c.mu.Unlock()
	e.mint = nil
	if m.err == nil {
		e.tok = m.tok
		e.minted = start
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

// now is the wall clock, without Go's monotonic reading (as Minter.now):
// a token's expiry is a time of day at GitHub, and the Mac's sleep counts.
func (c *Cache) now() time.Time {
	if c.Now != nil {
		return c.Now().Round(0)
	}
	return time.Now().Round(0)
}

// forgetAfter is how old a token must be for Forget to drop it: an answer
// of 401 to a token just minted says something else than that the token
// is dead, and must not make every request mint.
const forgetAfter = time.Minute

// Forget drops the token cached for r when it is value: GitHub answered
// that it is not good (expired while the clock was wrong, or revoked), so
// the next call mints. A token that was replaced since, or minted less
// than forgetAfter ago, stays.
func (c *Cache) Forget(r Request, value string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[r]
	if !ok || value == "" || e.tok.Value != value || c.now().Sub(e.minted) < forgetAfter {
		return
	}
	e.tok = Token{}
}
