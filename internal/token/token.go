// Package token gets GitHub App installation tokens from ghmint for an
// agent's role and target repository, and keeps them until shortly before
// they expire. It is a part: it does not import harness packages
// or other parts; the ID token comes from a function the caller
// gives.
//
// Token values never appear in errors or logs.
package token

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"
)

// Request is what a token is for.
type Request struct {
	// Role is the agent's role, such as dev.
	Role string
	// Repository is owner/name: the token is for this repository, and ghmint
	// reads the policy from it (.github/ghmint/<Policy>.rego).
	Repository string
	// Policy is the name of the ghmint policy, such as cage-developer.
	Policy string
}

func (r Request) String() string { return r.Role + " on " + r.Repository + " (" + r.Policy + ")" }

// Token is a GitHub App installation token.
type Token struct {
	Value  string
	Expiry time.Time
}

// IDTokenFunc issues an ID token for r (cage's, signed in the Secure
// Enclave; see internal/identity).
type IDTokenFunc func(ctx context.Context, r Request) (string, error)

// Minter exchanges ID tokens at ghmint's token endpoint, in the RFC 7523
// (JWT bearer) form, which answers with the token's lifetime.
type Minter struct {
	// Endpoint is ghmint's token endpoint, such as https://sts.yagihash.dev/token.
	Endpoint string
	// IDToken issues the ID token sent with each request.
	IDToken IDTokenFunc
	// HTTPClient sends the requests; nil means DirectClient(). It must not
	// go through cage's own proxy. Redirects are never followed, whatever
	// the client says.
	HTTPClient *http.Client
	// Now is the clock; nil means time.Now.
	Now func() time.Time
}

const (
	mintTimeout    = 30 * time.Second
	maxAnswerBytes = 64 << 10
	maxErrorText   = 200

	// A GitHub App installation token lives an hour.
	maxLifetime        = time.Hour
	maxLifetimeSeconds = int64(maxLifetime / time.Second)
	// A token that lives less than this is not worth handing out.
	minLifetimeSeconds = 60
)

// DirectClient returns an HTTP client that never goes through a proxy from
// the environment (HTTPS_PROXY): cage's own requests must not pass through
// cage's proxy, which may itself be waiting for a token.
func DirectClient() *http.Client {
	var tr *http.Transport
	if d, ok := http.DefaultTransport.(*http.Transport); ok {
		tr = d.Clone()
	} else {
		tr = &http.Transport{ForceAttemptHTTP2: true, TLSHandshakeTimeout: 10 * time.Second}
	}
	tr.Proxy = nil
	return &http.Client{Transport: tr}
}

// Mint gets a new token for r.
func (m *Minter) Mint(ctx context.Context, r Request) (Token, error) {
	if err := r.check(); err != nil {
		return Token{}, err
	}
	u, err := url.Parse(m.Endpoint)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return Token{}, fmt.Errorf("token: the endpoint %q must be an https URL", m.Endpoint)
	}
	ctx, cancel := context.WithTimeout(ctx, mintTimeout)
	defer cancel()
	idt, err := m.IDToken(ctx, r)
	if err != nil {
		return Token{}, fmt.Errorf("token: issue an ID token for %s: %w", r, err)
	}
	form := url.Values{
		"grant_type": {"urn:ietf:params:oauth:grant-type:jwt-bearer"},
		"assertion":  {idt},
		"scope":      {r.Repository + ":" + r.Policy},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.Endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return Token{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	client := DirectClient()
	if m.HTTPClient != nil {
		c := *m.HTTPClient
		client = &c
	}
	// Never follow a redirect: it would send the assertion (the ID token)
	// to wherever the Location says, plain http included.
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	now := m.now()
	resp, err := client.Do(req)
	if err != nil {
		return Token{}, fmt.Errorf("token: ask ghmint for %s: %w", r, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswerBytes+1))
	if err != nil {
		return Token{}, fmt.Errorf("token: read ghmint's answer for %s: %w", r, err)
	}
	if len(body) > maxAnswerBytes {
		return Token{}, fmt.Errorf("token: ghmint's answer for %s is too long", r)
	}
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error       string `json:"error"`
			Description string `json:"error_description"`
		}
		_ = json.Unmarshal(body, &e)
		var parts []string
		for _, p := range []string{e.Error, e.Description} {
			if p = strings.TrimSpace(p); p != "" {
				parts = append(parts, p)
			}
		}
		msg := "no error in the answer"
		if len(parts) > 0 {
			msg = strings.Join(parts, ": ")
		}
		if resp.StatusCode >= 300 && resp.StatusCode < 400 {
			msg = "a redirect, which cage does not follow"
		}
		return Token{}, &RefusedError{Status: resp.StatusCode, msg: fmt.Sprintf("token: ghmint refused %s: %s (%s)", r, printable(resp.Status), printable(msg))}
	}
	var a struct {
		AccessToken string `json:"access_token"`
		TokenType   string `json:"token_type"`
		ExpiresIn   int64  `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &a); err != nil {
		return Token{}, fmt.Errorf("token: ghmint's answer for %s is not the expected JSON", r)
	}
	switch {
	case !headerSafe(a.AccessToken):
		return Token{}, fmt.Errorf("token: ghmint's answer for %s has no usable access_token", r)
	case !strings.EqualFold(a.TokenType, "bearer"):
		return Token{}, fmt.Errorf("token: ghmint's answer for %s has token_type %q, not Bearer", r, printable(a.TokenType))
	case a.ExpiresIn <= 0:
		return Token{}, fmt.Errorf("token: ghmint's answer for %s has no expires_in", r)
	case a.ExpiresIn < minLifetimeSeconds:
		return Token{}, fmt.Errorf("token: ghmint's token for %s lives only %ds", r, a.ExpiresIn)
	}
	// No GitHub App token lives longer than an hour: a larger expires_in is
	// a mistake, and must not keep a dead token cached (or overflow).
	lifetime := time.Duration(min(a.ExpiresIn, maxLifetimeSeconds)) * time.Second
	// From when the request was sent: the token may have been made just
	// before the answer arrived, never after.
	return Token{Value: a.AccessToken, Expiry: now.Add(lifetime)}, nil
}

// now is the wall clock, without Go's monotonic reading: that one stops
// while the Mac sleeps, and a time compared on it would take a token that
// expired during a sleep as still good for as long as the sleep lasted.
func (m *Minter) now() time.Time {
	if m.Now != nil {
		return m.Now().Round(0)
	}
	return time.Now().Round(0)
}

func (r Request) check() error {
	var errs []error
	if r.Role == "" {
		errs = append(errs, errors.New("the role is empty"))
	}
	if owner, name, ok := strings.Cut(r.Repository, "/"); !ok || owner == "" || name == "" || strings.ContainsAny(r.Repository, ": ") || strings.Contains(name, "/") {
		errs = append(errs, fmt.Errorf("the repository %q must be owner/name", r.Repository))
	}
	if r.Policy == "" || strings.ContainsAny(r.Policy, ":/ ") {
		errs = append(errs, fmt.Errorf("the policy %q must be a plain name", r.Policy))
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("token: %w", err)
	}
	return nil
}

// headerSafe reports whether a token can go into a header as it is:
// printable ASCII without spaces, and not empty.
func headerSafe(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x21 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

// printable keeps what ghmint said readable and short in an error message.
func printable(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return '?'
	}, s)
	if r := []rune(s); len(r) > maxErrorText {
		s = string(r[:maxErrorText]) + "..."
	}
	return s
}

// RefusedError is ghmint's answer that was not a token: Status is its HTTP
// status.
type RefusedError struct {
	Status int
	msg    string
}

func (e *RefusedError) Error() string { return e.msg }
