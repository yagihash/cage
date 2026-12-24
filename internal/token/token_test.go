package token

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// A token-shaped value built at run time, so that secret scanners leave the
// test alone.
var fakeToken = "ghs_" + strings.Repeat("x", 36)

var dev = Request{Role: "dev", Repository: "yagihash/cage", Policy: "cage-developer"}

// fakeGhmint answers at https://sts.example/token on an in-memory network.
func fakeGhmint(t *testing.T, answer func(w http.ResponseWriter, r *http.Request)) *http.Client {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("POST sts.example/token", answer)
	return httptest.NewTestServer(t, mux).Client()
}

func minter(client *http.Client) *Minter {
	return &Minter{
		Endpoint:   "https://sts.example/token",
		HTTPClient: client,
		IDToken: func(_ context.Context, r Request) (string, error) {
			return "id-token-for-" + r.Role + "-" + r.Repository, nil
		},
		Now: func() time.Time { return time.Unix(1_800_000_000, 0) },
	}
}

func TestMint(t *testing.T) {
	client := fakeGhmint(t, func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil {
			t.Error("ghmint was asked without TLS")
		}
		if err := r.ParseForm(); err != nil {
			t.Fatal(err)
		}
		if got := r.PostForm.Get("grant_type"); got != "urn:ietf:params:oauth:grant-type:jwt-bearer" {
			t.Errorf("grant_type = %q", got)
		}
		if got := r.PostForm.Get("assertion"); got != "id-token-for-dev-yagihash/cage" {
			t.Errorf("assertion = %q", got)
		}
		if got := r.PostForm.Get("scope"); got != "yagihash/cage:cage-developer" {
			t.Errorf("scope = %q", got)
		}
		fmt.Fprintf(w, `{"access_token":%q,"token_type":"Bearer","expires_in":3599}`, fakeToken)
	})
	tok, err := minter(client).Mint(context.Background(), dev)
	if err != nil {
		t.Fatal(err)
	}
	if tok.Value != fakeToken || !tok.Expiry.Equal(time.Unix(1_800_000_000+3599, 0)) {
		t.Errorf("token = %+v", tok)
	}
}

func TestMintFailures(t *testing.T) {
	for name, c := range map[string]struct {
		status int
		body   string
		want   string
	}{
		"refused":         {403, `{"error":"invalid_grant","error_description":"policy denied"}`, "invalid_grant: policy denied"},
		"no error body":   {502, `bad gateway`, "no error in the answer"},
		"not json":        {200, `<html>`, "not the expected JSON"},
		"no token":        {200, `{"token_type":"Bearer","expires_in":3599}`, "no usable access_token"},
		"other type":      {200, `{"access_token":"TOKEN","token_type":"mac","expires_in":3599}`, "not Bearer"},
		"no expiry":       {200, `{"access_token":"TOKEN","token_type":"Bearer"}`, "no expires_in"},
		"negative expiry": {200, `{"access_token":"TOKEN","token_type":"Bearer","expires_in":-1}`, "no expires_in"},
		"too long":        {200, `{"x":"` + strings.Repeat("a", maxAnswerBytes) + `"}`, "too long"},
		"string expiry":   {200, `{"access_token":"TOKEN","token_type":"Bearer","expires_in":"3600"}`, "not the expected JSON"},
		"nul in token":    {200, `{"access_token":"TOKEN\u0000","token_type":"Bearer","expires_in":3599}`, "no usable access_token"},
		"non-ascii token": {200, `{"access_token":"TOKENé","token_type":"Bearer","expires_in":3599}`, "no usable access_token"},
		"short life":      {200, `{"access_token":"TOKEN","token_type":"Bearer","expires_in":30}`, "lives only 30s"},
		"error only":      {403, `{"error":"invalid_grant"}`, "(invalid_grant)"},
		"control chars":   {400, `{"error":"x\u001b[31m","error_description":"` + strings.Repeat("d", 500) + `"}`, "x?[31m"},
	} {
		t.Run(name, func(t *testing.T) {
			body := strings.ReplaceAll(c.body, "TOKEN", fakeToken)
			client := fakeGhmint(t, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(c.status)
				io.WriteString(w, body)
			})
			_, err := minter(client).Mint(context.Background(), dev)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
			if strings.Contains(err.Error(), fakeToken) {
				t.Errorf("the error carries the token: %v", err)
			}
			if len(err.Error()) > 600 {
				t.Errorf("the error is %d bytes long", len(err.Error()))
			}
		})
	}
}

func TestMintRefusesBadInput(t *testing.T) {
	client := fakeGhmint(t, func(w http.ResponseWriter, r *http.Request) { t.Error("ghmint was asked") })
	for name, r := range map[string]Request{
		"no role":         {Repository: "o/r", Policy: "p"},
		"bare repo":       {Role: "dev", Repository: "r", Policy: "p"},
		"repo with ':'":   {Role: "dev", Repository: "o/r:x", Policy: "p"},
		"deep repo":       {Role: "dev", Repository: "o/r/x", Policy: "p"},
		"policy with :":   {Role: "dev", Repository: "o/r", Policy: "p:q"},
		"no policy":       {Role: "dev", Repository: "o/r"},
		"policy with /":   {Role: "dev", Repository: "o/r", Policy: "../p"},
		"repo with space": {Role: "dev", Repository: "o/r x", Policy: "p"},
	} {
		if _, err := minter(client).Mint(context.Background(), r); err == nil {
			t.Errorf("%s: Mint accepted it", name)
		}
	}
	m := minter(client)
	m.Endpoint = "http://sts.example/token"
	if _, err := m.Mint(context.Background(), dev); err == nil {
		t.Error("Mint used an http endpoint")
	}
	m = minter(client)
	m.IDToken = func(context.Context, Request) (string, error) { return "", errors.New("no key") }
	if _, err := m.Mint(context.Background(), dev); err == nil || !strings.Contains(err.Error(), "no key") {
		t.Errorf("err = %v, want the ID token's error", err)
	}
}

// countingMinter mints tokens that expire at expiry, counting the calls.
type countingMinter struct {
	calls  atomic.Int32
	expiry time.Time
	err    error
	gate   chan struct{} // when set, each Mint waits for it
}

func (m *countingMinter) Mint(ctx context.Context, r Request) (Token, error) {
	n := m.calls.Add(1)
	if m.gate != nil {
		<-m.gate
	}
	if m.err != nil {
		return Token{}, m.err
	}
	return Token{Value: fmt.Sprintf("token-%d-%s", n, r.Role), Expiry: m.expiry}, nil
}

func TestCacheKeepsATokenUntilCloseToExpiry(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	m := &countingMinter{expiry: now.Add(time.Hour)}
	c := &Cache{Minter: m, Now: func() time.Time { return now }}
	ctx := context.Background()
	a, _ := c.Token(ctx, dev)
	b, _ := c.Token(ctx, dev)
	if a != b || m.calls.Load() != 1 {
		t.Errorf("tokens %q %q after %d mints, want one mint", a, b, m.calls.Load())
	}
	review := Request{Role: "review", Repository: dev.Repository, Policy: "cage-reviewer"}
	if r, _ := c.Token(ctx, review); r == a || m.calls.Load() != 2 {
		t.Errorf("another role got %q after %d mints", r, m.calls.Load())
	}
	now = now.Add(time.Hour - RefreshBefore) // exactly RefreshBefore left: due
	if d, _ := c.Token(ctx, dev); d != a {
		t.Errorf("while the new one is minted, got %q, want the old token", d)
	}
	if d := newToken(t, c, a); m.calls.Load() != 3 {
		t.Errorf("refreshed to %q after %d mints, want 3", d, m.calls.Load())
	}
}

func TestCacheMintsOnceForConcurrentCalls(t *testing.T) {
	m := &countingMinter{expiry: time.Now().Add(time.Hour), gate: make(chan struct{})}
	c := &Cache{Minter: m}
	var wg sync.WaitGroup
	got := make([]string, 8)
	for i := range got {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got[i], _ = c.Token(context.Background(), dev)
		}()
	}
	for m.calls.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	close(m.gate)
	wg.Wait()
	if m.calls.Load() != 1 {
		t.Errorf("%d mints for concurrent calls, want 1", m.calls.Load())
	}
	for _, g := range got {
		if g != got[0] || g == "" {
			t.Errorf("tokens = %q", got)
		}
	}
}

func TestCacheDoesNotKeepFailures(t *testing.T) {
	m := &countingMinter{expiry: time.Now().Add(time.Hour), err: errors.New("ghmint is down")}
	c := &Cache{Minter: m}
	if _, err := c.Token(context.Background(), dev); err == nil {
		t.Fatal("no error")
	}
	m.err = nil
	if tok, err := c.Token(context.Background(), dev); err != nil || tok == "" || m.calls.Load() != 2 {
		t.Errorf("after a failure: %q, %v, %d mints", tok, err, m.calls.Load())
	}
}

func TestCacheWaitingCanBeCancelled(t *testing.T) {
	m := &countingMinter{expiry: time.Now().Add(time.Hour), gate: make(chan struct{})}
	c := &Cache{Minter: m}
	go c.Token(context.Background(), dev) // holds the entry while it mints
	for m.calls.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := c.Token(ctx, dev); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want the deadline", err)
	}
	close(m.gate)
}

func TestMintCapsTheLifetime(t *testing.T) {
	client := fakeGhmint(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"access_token":%q,"token_type":"Bearer","expires_in":10000000000}`, fakeToken)
	})
	tok, err := minter(client).Mint(context.Background(), dev)
	if err != nil {
		t.Fatal(err)
	}
	if want := time.Unix(1_800_000_000, 0).Add(time.Hour); !tok.Expiry.Equal(want) {
		t.Errorf("expiry = %v, want %v", tok.Expiry, want)
	}
}

func TestMintFollowsNoRedirect(t *testing.T) {
	var elsewhere atomic.Bool
	mux := http.NewServeMux()
	mux.HandleFunc("POST sts.example/token", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://other.example/token", http.StatusPermanentRedirect)
	})
	mux.HandleFunc("other.example/", func(w http.ResponseWriter, r *http.Request) { elsewhere.Store(true) })
	client := httptest.NewTestServer(t, mux).Client()
	_, err := minter(client).Mint(context.Background(), dev)
	if err == nil || !strings.Contains(err.Error(), "redirect") {
		t.Errorf("err = %v, want a refused redirect", err)
	}
	if elsewhere.Load() {
		t.Error("the ID token was sent to the redirect's target")
	}
}

func TestDirectClientIgnoresTheEnvironmentsProxy(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:9")
	tr := DirectClient().Transport.(*http.Transport)
	if tr.Proxy != nil {
		req, _ := http.NewRequest("GET", "https://sts.example/token", nil)
		if u, _ := tr.Proxy(req); u != nil {
			t.Errorf("DirectClient goes through %v", u)
		}
	}
}

func TestCacheSharesAFailedMint(t *testing.T) {
	m := &countingMinter{err: errors.New("ghmint is down"), gate: make(chan struct{})}
	var waiting sync.WaitGroup
	waiting.Add(8)
	c := &Cache{Minter: m, waiting: waiting.Done}
	var wg sync.WaitGroup
	errs := make([]error, 8)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = c.Token(context.Background(), dev)
		}()
	}
	waiting.Wait() // all eight wait for the one mint
	close(m.gate)
	wg.Wait()
	if m.calls.Load() != 1 {
		t.Errorf("%d mints for one failure, want 1", m.calls.Load())
	}
	for _, err := range errs {
		if err == nil {
			t.Error("a caller got no error")
		}
	}
}

// clock is a test clock that a background mint may read while the test
// moves it.
type clock struct{ unix atomic.Int64 }

func (c *clock) now() time.Time      { return time.Unix(c.unix.Load(), 0) }
func (c *clock) add(d time.Duration) { c.unix.Add(int64(d / time.Second)) }
func newClock(t time.Time) *clock    { c := &clock{}; c.unix.Store(t.Unix()); return c }
func (c *Cache) minting(r Request) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.entries[r].mint != nil
}

func TestCacheHandsOutTheOldTokenWhileRefreshing(t *testing.T) {
	clk := newClock(time.Unix(1_800_000_000, 0))
	m := &countingMinter{expiry: clk.now().Add(time.Hour)}
	c := &Cache{Minter: m, Now: clk.now}
	old, _ := c.Token(context.Background(), dev)
	// Past the refresh point, ghmint hangs and then fails.
	m.gate, m.err = make(chan struct{}), errors.New("ghmint is down")
	clk.add(time.Hour - RefreshBefore + time.Second)
	if got, err := c.Token(context.Background(), dev); got != old || err != nil {
		t.Errorf("while refreshing: %q, %v; want the old token", got, err)
	}
	close(m.gate)
	for c.minting(dev) {
		time.Sleep(time.Millisecond)
	}
	if got, err := c.Token(context.Background(), dev); got != old || err != nil {
		t.Errorf("after a failed refresh: %q, %v; want the old token", got, err)
	}
	// Too close to its expiry: the error, not the token.
	clk.add(RefreshBefore - StaleAfter)
	if got, err := c.Token(context.Background(), dev); err == nil {
		t.Errorf("a token %s before expiry was handed out: %q", StaleAfter, got)
	}
}

func TestCacheMintSurvivesTheFirstCallerGivingUp(t *testing.T) {
	m := &countingMinter{expiry: time.Now().Add(time.Hour), gate: make(chan struct{})}
	c := &Cache{Minter: m}
	ctx, cancel := context.WithCancel(context.Background())
	first := make(chan error, 1)
	go func() { _, err := c.Token(ctx, dev); first <- err }()
	for m.calls.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	second := make(chan string, 1)
	go func() { v, _ := c.Token(context.Background(), dev); second <- v }()
	cancel()
	if err := <-first; !errors.Is(err, context.Canceled) {
		t.Errorf("first caller: %v", err)
	}
	close(m.gate)
	if v := <-second; v == "" || m.calls.Load() != 1 {
		t.Errorf("second caller got %q after %d mints", v, m.calls.Load())
	}
}

func TestCacheRefreshesShortTokensHalfwayThrough(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	m := &countingMinter{expiry: now.Add(5 * time.Minute)}
	c := &Cache{Minter: m, Now: func() time.Time { return now }}
	a, _ := c.Token(context.Background(), dev)
	now = now.Add(2 * time.Minute)
	if b, _ := c.Token(context.Background(), dev); b != a || m.calls.Load() != 1 {
		t.Errorf("before half its life: %q, %d mints", b, m.calls.Load())
	}
	now = now.Add(time.Minute) // 3 of 5 minutes gone
	newToken(t, c, a)
	if m.calls.Load() != 2 {
		t.Errorf("after half its life: %d mints, want 2", m.calls.Load())
	}
}

// newToken asks c for dev's token until it is not old, and returns it.
func newToken(t *testing.T, c *Cache, old string) string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if v, err := c.Token(context.Background(), dev); err == nil && v != old {
			return v
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("the token was not refreshed")
	return ""
}

// Go's monotonic clock stops while the Mac sleeps, and two times that both
// carry its reading are compared on it: an expiry kept that way would
// stay ahead of the clock for as long as the Mac slept, and a dead token
// would be handed out. So neither a token's expiry nor the cache's clock
// carries the reading, whatever clock they are given.
func TestTimesAreOnTheWallClock(t *testing.T) {
	monotonic := func(tm time.Time) bool { return strings.Contains(tm.String(), " m=") }
	if !monotonic(time.Now()) {
		t.Skip("this clock has no monotonic reading")
	}
	client := fakeGhmint(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"access_token":%q,"token_type":"Bearer","expires_in":3599}`, fakeToken)
	})
	for name, clock := range map[string]func() time.Time{"the default clock": nil, "a clock that is given": time.Now} {
		m := minter(client)
		m.Now = clock
		tok, err := m.Mint(context.Background(), dev)
		if err != nil {
			t.Fatal(err)
		}
		if monotonic(tok.Expiry) {
			t.Errorf("%s: the expiry %s carries a monotonic reading", name, tok.Expiry)
		}
		if now := (&Cache{Now: clock}).now(); monotonic(now) {
			t.Errorf("%s: the cache's clock %s carries a monotonic reading", name, now)
		}
	}
}

// A token GitHub refused is minted again at the next call, unless it was
// replaced since or is too new for the refusal to be about its age.
func TestCacheForgetsARefusedToken(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	m := &countingMinter{expiry: now.Add(time.Hour)}
	c := &Cache{Minter: m, Now: func() time.Time { return now }}
	ctx := context.Background()
	c.Forget(dev, "anything") // nothing cached: nothing happens
	a, _ := c.Token(ctx, dev)
	c.Forget(dev, a) // just minted: a 401 now is about something else
	if b, _ := c.Token(ctx, dev); b != a || m.calls.Load() != 1 {
		t.Fatalf("a token just minted was forgotten: %q after %d mints", b, m.calls.Load())
	}
	now = now.Add(forgetAfter)
	c.Forget(dev, "another-token") // not the one cached
	c.Forget(Request{Role: "review", Repository: dev.Repository, Policy: "cage-reviewer"}, a)
	if b, _ := c.Token(ctx, dev); b != a || m.calls.Load() != 1 {
		t.Fatalf("the token was forgotten for another token or role: %q after %d mints", b, m.calls.Load())
	}
	c.Forget(dev, a)
	if b, err := c.Token(ctx, dev); err != nil || b == a || m.calls.Load() != 2 {
		t.Errorf("after the refusal: %q, %v after %d mints, want a new token from a second mint", b, err, m.calls.Load())
	}
}
