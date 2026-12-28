package cli

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/yagihash/cage/internal/gate"
)

const (
	// ghTokenKept is how long gh's token is used before gh is asked again.
	ghTokenKept = 5 * time.Minute
	// ghAskAgain is how long gh is not asked again after GitHub refused its
	// token and it gave the same one, or none: while the login is dead, not
	// every request starts gh. The waits of endedRetry are longer in all, so
	// that a developer's end outlasts it.
	ghAskAgain = 30 * time.Second
)

// ghLogin gives the token of the user's own gh login. It asks gh when a request needs the
// token, and keeps the answer for a while. gh replaces the token about
// every eight hours, and the old one is dead at once: Refused is how the
// login learns of it before ghTokenKept is over.
type ghLogin struct {
	env Env
	now func() time.Time

	mu  sync.Mutex
	tok string
	at  time.Time // when gh gave tok
	// refused is the last token dropped because GitHub refused it, and
	// refusedAt when that was.
	refused   string
	refusedAt time.Time
	// err is gh's failure to give a token after the refusal, at errAt.
	err   error
	errAt time.Time
}

func newGHLogin(env Env) *ghLogin { return &ghLogin{env: env, now: time.Now} }

// ghLoginToken is the token of a ghLogin of its own, for a caller that
// cannot tell it of a refused token: one that lives long must make it anew
// for each use.
func ghLoginToken(env Env) func(context.Context, string) (string, error) {
	return newGHLogin(env).Token
}

// loginGitHub is GitHub with the user's own gh login.
func loginGitHub(env Env) *gate.GitHub {
	l := newGHLogin(env)
	return &gate.GitHub{Base: "https://api.github.com", Token: l.Token, Refused: l.Refused, HTTPClient: env.httpClient()}
}

// Token returns gh's token (gate.GitHub.Token). It is the same for every
// repository.
func (l *ghLogin) Token(ctx context.Context, _ string) (string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.tok != "" && l.now().Sub(l.at) < ghTokenKept {
		return l.tok, nil
	}
	if l.err != nil && l.now().Sub(l.errAt) < ghAskAgain {
		return "", l.err
	}
	out, err := l.env.gh(ctx, "auth", "token", "--hostname", "github.com")
	if err != nil {
		err = fmt.Errorf("gh auth token: %w", err)
		// Kept only when a refusal left no token, and not when it was the
		// caller that gave up: that says nothing about the login.
		if l.refused != "" && l.tok == "" && ctx.Err() == nil {
			l.err, l.errAt = err, l.now()
		}
		return "", err
	}
	l.tok, l.at, l.err = strings.TrimSpace(string(out)), l.now(), nil
	return l.tok, nil
}

// Refused drops the token when it is value, which GitHub answered with 401
// (gate.GitHub.Refused), so that the next Token asks gh. A token that
// replaced value since stays, and so does one that gh gave again after it
// was refused less than ghAskAgain ago.
func (l *ghLogin) Refused(_, value string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if value == "" || value != l.tok || value == l.refused && now.Sub(l.refusedAt) < ghAskAgain {
		return
	}
	l.tok, l.refused, l.refusedAt = "", value, now
}
