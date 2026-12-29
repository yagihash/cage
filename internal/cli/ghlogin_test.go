package cli

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yagihash/cage/internal/gate"
)

// fakeLogin is a gh login and the GitHub that knows it: GitHub takes only
// the token valid, and gh gives gives.
type fakeLogin struct {
	mu     sync.Mutex
	valid  string
	gives  string
	ghErr  error
	asked  int      // calls of gh auth token
	bodies []string // of the requests GitHub took
	sent   int      // requests GitHub got
}

func (f *fakeLogin) env() Env {
	return Env{
		GH: func(_ context.Context, args ...string) ([]byte, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			if strings.Join(args, " ") != "auth token --hostname github.com" {
				return nil, errors.New("unexpected gh " + strings.Join(args, " "))
			}
			f.asked++
			return []byte(f.gives + "\n"), f.ghErr
		},
		HTTPClient: &http.Client{Transport: f},
	}
}

func (f *fakeLogin) RoundTrip(r *http.Request) (*http.Response, error) {
	var body []byte
	if r.Body != nil {
		body, _ = io.ReadAll(r.Body)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent++
	code, answer := http.StatusOK, `{"ok":true}`
	if f.valid == "" || r.Header.Get("Authorization") != "Bearer "+f.valid {
		code, answer = http.StatusUnauthorized, `{"message":"Bad credentials"}`
	} else {
		f.bodies = append(f.bodies, string(body))
	}
	return &http.Response{StatusCode: code, Status: http.StatusText(code), Header: http.Header{}, Body: io.NopCloser(strings.NewReader(answer)), Request: r}, nil
}

func isUnauthorized(err error) bool {
	var s *gate.StatusError
	return errors.As(err, &s) && s.Code == http.StatusUnauthorized
}

// gh replaces its token about every eight hours, and the old one is dead at
// once: the request that finds out goes again with the new one.
func TestLoginGitHubTakesTheTokenGHRenewed(t *testing.T) {
	f := &fakeLogin{valid: "one", gives: "one"}
	gh := loginGitHub(f.env())
	ctx := context.Background()
	if err := gh.Do(ctx, "o/r", http.MethodGet, "/x", nil, nil); err != nil {
		t.Fatal(err)
	}
	f.valid, f.gives = "two", "two"
	var out struct{ OK bool }
	if err := gh.Do(ctx, "o/r", http.MethodGet, "/x", nil, &out); err != nil || !out.OK {
		t.Fatalf("GET after the renewal: %v, %+v", err, out)
	}
	f.valid, f.gives = "three", "three"
	if err := gh.Do(ctx, "o/r", http.MethodPost, "/x", map[string]string{"a": "b"}, nil); err != nil {
		t.Fatalf("POST after the renewal: %v", err)
	}
	if got := f.bodies[len(f.bodies)-1]; got != `{"a":"b"}` {
		t.Errorf("the body sent again is %q", got)
	}
	if f.asked != 3 || f.sent != 5 {
		t.Errorf("gh asked %d times, %d requests; want 3 and 5", f.asked, f.sent)
	}
}

// loginAt is loginGitHub's login with a clock the test moves.
func loginAt(f *fakeLogin, now *time.Time) (*ghLogin, *gate.GitHub) {
	l := newGHLogin(f.env())
	l.now = func() time.Time { return *now }
	gh := loginGitHub(f.env())
	gh.Token, gh.Refused = l.Token, l.Refused
	return l, gh
}

// While GitHub refuses what gh gives, or gh gives nothing, gh is asked once
// in ghAskAgain, not for every request; then the login works again.
func TestADeadLoginDoesNotStartGHForEveryRequest(t *testing.T) {
	for name, ghErr := range map[string]error{"the same token": nil, "logged out": errors.New("no oauth token")} {
		t.Run(name, func(t *testing.T) {
			f := &fakeLogin{valid: "one", gives: "one"}
			now := time.Now()
			_, gh := loginAt(f, &now)
			get := func() error { return gh.Do(context.Background(), "o/r", http.MethodGet, "/x", nil, nil) }
			if err := get(); err != nil {
				t.Fatal(err)
			}
			f.valid, f.ghErr, f.asked = "", ghErr, 0
			if err := get(); !isUnauthorized(err) || ghErr != nil && !errors.Is(err, ghErr) {
				t.Fatalf("err = %v", err)
			}
			for round := 1; round <= 3; round++ {
				for range 10 {
					if err := get(); err == nil {
						t.Fatal("a dead login read GitHub")
					}
				}
				if f.asked != round {
					t.Fatalf("round %d: gh was asked %d times", round, f.asked)
				}
				now = now.Add(ghAskAgain)
				if err := get(); err == nil {
					t.Fatal("a dead login read GitHub")
				}
			}
			f.valid, f.gives, f.ghErr = "two", "two", nil
			now = now.Add(ghAskAgain)
			if err := get(); err != nil {
				t.Errorf("after the login was renewed: %v", err)
			}
		})
	}
}

// A caller that gave up says nothing about the login: the next one asks gh.
func TestAGivenUpCallIsNotGHsFailure(t *testing.T) {
	f := &fakeLogin{gives: "one"}
	now := time.Now()
	l, _ := loginAt(f, &now)
	ctx, cancel := context.WithCancel(context.Background())
	if _, err := l.Token(ctx, ""); err != nil {
		t.Fatal(err)
	}
	l.Refused("", "one")
	cancel()
	f.ghErr = context.Canceled
	if _, err := l.Token(ctx, ""); err == nil {
		t.Fatal("no error")
	}
	f.ghErr, f.gives = nil, "two"
	if tok, err := l.Token(context.Background(), ""); err != nil || tok != "two" {
		t.Errorf("token %q, %v", tok, err)
	}
}

// Requests under way with the old token are refused after another one has
// taken the new token: they do not drop it.
func TestALateRefusalKeepsTheNewToken(t *testing.T) {
	f := &fakeLogin{gives: "one"}
	now := time.Now()
	l, _ := loginAt(f, &now)
	ctx := context.Background()
	if _, err := l.Token(ctx, ""); err != nil {
		t.Fatal(err)
	}
	f.gives = "two"
	for range 3 {
		l.Refused("", "one")
		if tok, err := l.Token(ctx, ""); err != nil || tok != "two" {
			t.Fatalf("token %q, %v", tok, err)
		}
	}
	if f.asked != 2 {
		t.Errorf("gh was asked %d times, want 2", f.asked)
	}
}

func TestParallelRequestsShareTheRenewal(t *testing.T) {
	f := &fakeLogin{valid: "one", gives: "one"}
	gh := loginGitHub(f.env())
	get := func() error { return gh.Do(context.Background(), "o/r", http.MethodGet, "/x", nil, nil) }
	if err := get(); err != nil {
		t.Fatal(err)
	}
	f.valid, f.gives = "two", "two"
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			if err := get(); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if f.asked != 2 {
		t.Errorf("gh was asked %d times, want 2", f.asked)
	}
}
