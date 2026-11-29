package cli

import (
	"context"
	"errors"
	"github.com/yagihash/cage/internal/agent"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yagihash/cage/internal/review"
)

func TestCheckOutRefusesAWorktreeThatNamesDrivers(t *testing.T) {
	elsewhere := t.TempDir()
	for key, value := range map[string]string{
		"filter.x.smudge": "touch /tmp/pwned", "diff.x.textconv": "touch /tmp/pwned", "merge.x.driver": "touch /tmp/pwned",
		"include.path": "/dev/null", "core.worktree": elsewhere, "core.alternateRefsCommand": "touch /tmp/pwned",
		"credential.https://github.com.helper": "touch /tmp/pwned", "http.proxy": "http://127.0.0.1:1", "extensions.worktreeConfig": "true",
	} {
		dir := t.TempDir()
		for _, args := range [][]string{{"init", "-q", dir}, {"-C", dir, "config", key, value}} {
			if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v %s", args, err, out)
			}
		}
		err := checkOut(context.Background(), dir, review.Target{Repo: "o/r", N: 1, Head: sha}, noToken)
		if err == nil || !(strings.Contains(err.Error(), "refused") || strings.Contains(err.Error(), "not a plain clone")) {
			t.Errorf("%s: err = %v", key, err)
		}
	}
}

// sha is a well-formed head that no repository has.
const sha = "0123456789abcdef0123456789abcdef01234567"

func TestCheckOutRefusesWhatLooksLikeAnOption(t *testing.T) {
	dir := t.TempDir()
	for _, tg := range []review.Target{
		{Repo: "o/r", N: 1, Head: "--upload-pack=touch /tmp/pwned"},
		{Repo: "o/r", N: 1, Head: "abc"},
		{Repo: "-o/r", N: 1, Head: sha},
		{Repo: "o/r", N: 0, Head: sha},
	} {
		if err := checkOut(context.Background(), dir, tg, noToken); err == nil || !strings.Contains(err.Error(), "not a pull request") {
			t.Errorf("%v: err = %v", tg, err)
		}
	}
}

func noToken(context.Context, string) (string, error) { return "", errors.New("not wanted") }

func TestCheckOutReadsTheWorktreesOwnConfig(t *testing.T) {
	dir := t.TempDir()
	for _, args := range [][]string{
		{"init", "-q", dir},
		{"-C", dir, "config", "extensions.worktreeConfig", "true"},
	} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	// config.worktree only: the local config itself looks plain but for the extension.
	if err := os.WriteFile(filepath.Join(dir, ".git", "config.worktree"), []byte("[filter \"x\"]\n\tsmudge = touch /tmp/pwned\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := checkOut(context.Background(), dir, review.Target{Repo: "o/r", N: 1, Head: sha}, noToken)
	if err == nil || !(strings.Contains(err.Error(), "refused") || strings.Contains(err.Error(), "not a plain clone")) {
		t.Errorf("err = %v", err)
	}
}

func TestAPlainCloneIsTaken(t *testing.T) {
	dir := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", dir).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	exec.Command("git", "-C", dir, "remote", "add", "origin", "https://github.com/o/r.git").Run()
	// It gets past the config check and stops at the token.
	err := checkOut(context.Background(), dir, review.Target{Repo: "o/r", N: 1, Head: sha}, noToken)
	if err == nil || !strings.Contains(err.Error(), "not wanted") {
		t.Errorf("err = %v", err)
	}
}

func TestPlainScopes(t *testing.T) {
	if err := plainScopes("command\tcore.fsmonitor\nlocal\tcore.bare\nlocal\tremote.origin.url\n"); err != nil {
		t.Errorf("a plain clone: %v", err)
	}
	for _, list := range []string{"worktree\tfilter.x.smudge\n", "local\tcore.worktree\n", "local\tinclude.path\n"} {
		if err := plainScopes(list); err == nil || !strings.Contains(err.Error(), "refused") {
			t.Errorf("%q: err = %v", list, err)
		}
	}
}

// githubFake answers cage review follow-ups' reads for o/r: pull request 1
// is readable, 2 is not, 3 is readable too.
type githubFake struct{ reads []string }

func (f *githubFake) RoundTrip(r *http.Request) (*http.Response, error) {
	path := r.URL.Path
	f.reads = append(f.reads, path)
	reply := func(code int, body string) (*http.Response, error) {
		return &http.Response{StatusCode: code, Status: http.StatusText(code), Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}, Request: r}, nil
	}
	pull := func(n string) string {
		return `{"number":` + n + `,"base":{"ref":"main","repo":{"full_name":"o/r","default_branch":"main"}},"head":{"sha":"abc"}}`
	}
	switch {
	case path == "/repos/o/r/pulls":
		return reply(200, `[{"number":3},{"number":2},{"number":1}]`)
	case path == "/repos/o/r/pulls/2":
		return reply(500, "boom")
	case path == "/repos/o/r/pulls/1" || path == "/repos/o/r/pulls/3":
		return reply(200, pull(path[len(path)-1:]))
	case strings.HasSuffix(path, "/check-runs"):
		return reply(200, `{"check_runs":[]}`)
	case strings.HasSuffix(path, "/timeline"):
		n := strings.Split(path, "/")[5]
		return reply(200, `[{"event":"reviewed","user":{"login":"r[bot]"},"state":"approved","commit_id":"abc","body":"ok\n<!-- cage:follow-ups -->\n- item of `+n+`\n"}]`)
	default:
		return reply(200, `[]`)
	}
}

func TestFollowUpsGoesOnPastAPullRequestItCannotRead(t *testing.T) {
	dir := t.TempDir()
	cfg := "github: {repositories: [o/r], issuer: https://example.com/i}\nreviewer: r[bot]\nuser: u\nagent: a.yaml\nprompt: p.md\nlog_dir: logs\n"
	if err := os.WriteFile(filepath.Join(dir, "review.yaml"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	env, out, errb := testEnv(dir)
	env.HTTPClient = &http.Client{Transport: &githubFake{}}
	env.GH = func(context.Context, ...string) ([]byte, error) { return []byte("tok\n"), nil }

	code := Main(context.Background(), []string{"cage", "review", "follow-ups"}, env)
	if code != 1 {
		t.Errorf("exit code = %d, want 1 (a pull request could not be read)", code)
	}
	if got := out.String(); got != "o/r#3\titem of 3\no/r#1\titem of 1\n" {
		t.Errorf("stdout = %q", got)
	}
	if !strings.Contains(errb.String(), "cannot read o/r#2") || !strings.Contains(errb.String(), "2 follow-ups") {
		t.Errorf("stderr = %q", errb.String())
	}
}

// limitFake answers the list, then refuses the rate limit for every pull request.
type limitFake struct{ reads []string }

func (f *limitFake) RoundTrip(r *http.Request) (*http.Response, error) {
	f.reads = append(f.reads, r.URL.Path)
	h := http.Header{}
	code, body := 200, `[{"number":3},{"number":2},{"number":1}]`
	if r.URL.Path != "/repos/o/r/pulls" {
		code, body = 403, "rate limit"
		h.Set("X-RateLimit-Remaining", "0")
		h.Set("X-RateLimit-Reset", "1900000000")
	}
	return &http.Response{StatusCode: code, Status: http.StatusText(code), Body: io.NopCloser(strings.NewReader(body)), Header: h, Request: r}, nil
}

func TestFollowUpsStopsAtTheRateLimit(t *testing.T) {
	dir := t.TempDir()
	cfg := "github: {repositories: [o/r], issuer: https://example.com/i}\nreviewer: r[bot]\nuser: u\nagent: a.yaml\nprompt: p.md\nlog_dir: logs\n"
	if err := os.WriteFile(filepath.Join(dir, "review.yaml"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	env, _, errb := testEnv(dir)
	fake := &limitFake{}
	env.HTTPClient = &http.Client{Transport: fake}
	env.GH = func(context.Context, ...string) ([]byte, error) { return []byte("tok\n"), nil }

	code := Main(context.Background(), []string{"cage", "review", "follow-ups"}, env)
	if code != 1 {
		t.Errorf("exit code = %d, want 1", code)
	}
	if len(fake.reads) != 2 {
		t.Errorf("reads = %v, want the list and one pull request", fake.reads)
	}
	if !strings.Contains(errb.String(), "rate limit") {
		t.Errorf("stderr = %q", errb.String())
	}
}

func TestFollowUpsRefusesALimitBelowOne(t *testing.T) {
	for _, limit := range []string{"0", "-5"} {
		env, out, errb := testEnv(t.TempDir())
		env.GH = func(context.Context, ...string) ([]byte, error) { t.Error("gh was run"); return nil, nil }
		code := Main(context.Background(), []string{"cage", "review", "follow-ups", "--limit", limit}, env)
		if code != 2 || out.Len() != 0 || !strings.Contains(errb.String(), "--limit must be 1 or more") {
			t.Errorf("--limit %s: code %d, stdout %q, stderr %q", limit, code, out.String(), errb.String())
		}
	}
}

func TestAgentKillsItsGroupBeforeReviewGivesUp(t *testing.T) {
	if agent.KillAfter >= reviewWaitDelay {
		t.Errorf("agent.KillAfter = %v must be shorter than cage review's WaitDelay %v (ADR-034)", agent.KillAfter, reviewWaitDelay)
	}
}
