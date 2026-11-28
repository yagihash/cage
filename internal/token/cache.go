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

// Cache keeps one token per request and mints a new one when it is close
// to expiry. Concurrent calls for the same request wait for one mint; calls
// for different requests do not wait for each other. A failed mint is not
// kept: the next call tries again.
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
	lock chan struct{} // held while minting; a channel so that waiting can be cancelled
	tok  Token
}

var _ Source = (*Cache)(nil)

// Token returns a token for r that is good for at least RefreshBefore.
func (c *Cache) Token(ctx context.Context, r Request) (string, error) {
	e := c.entry(r)
	select {
	case e.lock <- struct{}{}:
	case <-ctx.Done():
		return "", ctx.Err()
	}
	defer func() { <-e.lock }()
	if c.fresh(e.tok) {
		return e.tok.Value, nil
	}
	tok, err := c.Minter.Mint(ctx, r)
	if err != nil {
		return "", err
	}
	e.tok = tok
	return tok.Value, nil
}

func (c *Cache) entry(r Request) *entry {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = map[Request]*entry{}
	}
	e, ok := c.entries[r]
	if !ok {
		e = &entry{lock: make(chan struct{}, 1)}
		c.entries[r] = e
	}
	return e
}

func (c *Cache) fresh(t Token) bool {
	now := time.Now
	if c.Now != nil {
		now = c.Now
	}
	return t.Value != "" && now().Add(RefreshBefore).Before(t.Expiry)
}
