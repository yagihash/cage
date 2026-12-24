package cli

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/yagihash/cage/internal/agent"
	"github.com/yagihash/cage/internal/gate"
	"github.com/yagihash/cage/internal/layout"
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

func writeFollowUpsConfig(t *testing.T, dir string) {
	t.Helper()
	cfg := "github: {repositories: [o/r], issuer: https://example.com/i}\nreviewer: r\nuser: u\nagent: a.yaml\nprompt: p.md\nlog_dir: logs\n"
	if err := os.WriteFile(filepath.Join(dir, "review.yaml"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestFollowUpsReadsTheFileNotGitHub(t *testing.T) {
	dir := t.TempDir()
	writeFollowUpsConfig(t, dir)
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	file := filepath.Join(dir, "state", "follow-ups.jsonl")
	for _, r := range []review.Record{
		{Repo: "o/r", N: 1, Head: "a", State: "open", Item: "old", Time: at},
		{Repo: "o/r", N: 1, Head: "b", State: "open", Item: "new", Time: at.Add(time.Hour)},
		// The reviewer's text is printed with no control character.
		{Repo: "o/r", N: 2, Head: "c", State: "merged", Item: "la\x1b[2Kte\ro/r#9\tforged", Time: at},
	} {
		if err := review.Append(file, []review.Record{r}); err != nil {
			t.Fatal(err)
		}
	}
	for state, want := range map[string]string{"all": "o/r#1\tnew\no/r#2\tla?[2Kte?o/r#9 forged\n", "open": "o/r#1\tnew\n", "closed": "o/r#2\tla?[2Kte?o/r#9 forged\n"} {
		env, out, errb := testEnv(dir)
		env.HTTPClient = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			t.Error("GitHub was read")
			return nil, errors.New("no network")
		})}
		env.GH = func(context.Context, ...string) ([]byte, error) { t.Error("gh was run"); return nil, nil }
		if code := Main(context.Background(), []string{"cage", "review", "follow-ups", "--state", state}, env); code != 0 {
			t.Errorf("--state %s: exit code %d, stderr %q", state, code, errb.String())
		}
		if out.String() != want {
			t.Errorf("--state %s: stdout = %q, want %q", state, out.String(), want)
		}
	}
}

func TestAgentKillsItsGroupBeforeReviewGivesUp(t *testing.T) {
	if agent.KillAfter >= reviewWaitDelay {
		t.Errorf("agent.KillAfter = %v must be shorter than cage review's WaitDelay %v", agent.KillAfter, reviewWaitDelay)
	}
}

func TestFollowUpsWithoutAFileListsNothing(t *testing.T) {
	dir := t.TempDir()
	writeFollowUpsConfig(t, dir)
	env, out, errb := testEnv(dir)
	if code := Main(context.Background(), []string{"cage", "review", "follow-ups"}, env); code != 0 || out.Len() != 0 || !strings.Contains(errb.String(), "0 follow-ups") {
		t.Errorf("code %d, stdout %q, stderr %q", code, out.String(), errb.String())
	}
}

func TestFollowUpsRefusesAStateItDoesNotKnow(t *testing.T) {
	env, out, errb := testEnv(t.TempDir())
	if code := Main(context.Background(), []string{"cage", "review", "follow-ups", "--state", "bogus"}, env); code != 2 || out.Len() != 0 || !strings.Contains(errb.String(), "--state must be") {
		t.Errorf("code %d, stdout %q, stderr %q", code, out.String(), errb.String())
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestRecordFollowUpsKeepsTheReportsItems(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "log.json")
	report := "done\n<!-- cage:follow-ups -->\n- one\n- two\n"
	b, _ := json.Marshal(map[string]any{"type": "result", "result": report})
	if err := os.WriteFile(logPath, b, 0o600); err != nil {
		t.Fatal(err)
	}
	gh := &gate.GitHub{Base: "https://api.github.com", Token: func(context.Context, string) (string, error) { return "t", nil },
		HTTPClient: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			body := `{"number":4,"state":"closed","merged":true,"base":{"repo":{"full_name":"o/r"}}}`
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}, Request: r}, nil
		})}}
	file := filepath.Join(dir, "state", "f.jsonl")
	if err := recordFollowUps(context.Background(), gh, file, logPath, review.Target{Repo: "o/r", N: 4, Head: sha}); err != nil {
		t.Fatal(err)
	}
	recs, _, err := review.ReadRecords(file)
	if err != nil || len(recs) != 2 || recs[0].Item != "one" || recs[0].State != "merged" || recs[0].Head != sha || recs[0].N != 4 || recs[0].Repo != "o/r" {
		t.Errorf("records = %+v, err %v", recs, err)
	}
	// A report without the section is an error and writes nothing.
	b, _ = json.Marshal(map[string]any{"result": "no section"})
	os.WriteFile(logPath, b, 0o600)
	if err := recordFollowUps(context.Background(), gh, file, logPath, review.Target{Repo: "o/r", N: 4, Head: sha}); err == nil {
		t.Error("a report without the section was accepted")
	}
}

// In a project directory, cage review follow-ups reads the project's file
// without --config, as cage task finds the project's store.
func TestFollowUpsInAProjectDirectory(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	dir := writeProject(t)
	l, err := layout.For("rivus")
	if err != nil {
		t.Fatal(err)
	}
	if err := review.Append(l.FollowUps(), []review.Record{{Repo: "o/r", N: 1, State: "open", Item: "here", Time: time.Now()}}); err != nil {
		t.Fatal(err)
	}
	env, out, errb := testEnv(dir)
	if code := Main(context.Background(), []string{"cage", "review", "follow-ups"}, env); code != 0 || out.String() != "o/r#1\there\n" {
		t.Errorf("exit code %d, out %q, stderr %q", code, out.String(), errb.String())
	}
	env, _, errb = testEnv(dir)
	if code := Main(context.Background(), []string{"cage", "review", "follow-ups", "--config", "review.yaml"}, env); code == 0 || !strings.Contains(errb.String(), "review.yaml") {
		t.Errorf("--config review.yaml where there is none: %d %q", code, errb.String())
	}
	// With a review.yaml here too, which is meant cannot be told.
	writeFollowUpsConfig(t, dir)
	env, _, errb = testEnv(dir)
	if code := Main(context.Background(), []string{"cage", "review", "follow-ups"}, env); code == 0 || !strings.Contains(errb.String(), "both here") {
		t.Errorf("cage.yaml and review.yaml: %d %q", code, errb.String())
	}
}

// cage review records the end of each pull request whose follow-ups still
// say open, once GitHub says it is merged or closed (or does not find it),
// only once, and records a reopened one as open again; one whose latest
// review listed nothing is not read.
func TestEndFollowUps(t *testing.T) {
	file := filepath.Join(t.TempDir(), "f.jsonl")
	t0 := time.Now().Add(-time.Hour).UTC()
	if err := review.Append(file, []review.Record{
		{Repo: "O/R", N: 4, State: "open", Item: "merged later", Time: t0},
		{Repo: "o/r", N: 5, State: "open", Item: "still open", Time: t0},
		{Repo: "o/r", N: 6, State: "open", Item: "cannot read", Time: t0},
		{Repo: "o/r", N: 7, State: "open", Item: "gone", Time: t0},
		{Repo: "o/r", N: 8, State: "open", Time: t0}, // nothing listed
		{Repo: "o/r", N: 9, State: "open", Item: "reopened", Time: t0},
		{Repo: "o/r", N: 9, State: "closed", Ended: true, Time: t0.Add(time.Minute)},
	}); err != nil {
		t.Fatal(err)
	}
	var reads []string
	gh := &gate.GitHub{Base: "https://api.github.com", Token: func(context.Context, string) (string, error) { return "t", nil },
		HTTPClient: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			reads = append(reads, r.URL.Path)
			code, body := 200, `{"number":4,"state":"closed","merged":true,"base":{"repo":{"full_name":"o/r"}}}`
			switch {
			case strings.HasSuffix(r.URL.Path, "/6"):
				code, body = 500, "{}"
			case strings.HasSuffix(r.URL.Path, "/7"):
				code, body = 404, `{"message":"Not Found"}`
			}
			return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}, Request: r}, nil
		})}}
	open := func(n int) bool { return n == 5 || n == 9 }
	if err := endFollowUps(context.Background(), gh, file, "o/r", open); err == nil {
		t.Error("the unreadable pull request was not reported")
	}
	for _, p := range reads {
		if strings.HasSuffix(p, "/8") || strings.HasSuffix(p, "/5") || strings.HasSuffix(p, "/9") {
			t.Errorf("read %s", p)
		}
	}
	recs, _, _ := review.ReadRecords(file)
	var closed []int
	for _, r := range review.LatestRecords(recs, gate.StateMerged, gate.StateClosed) {
		closed = append(closed, r.N)
	}
	if !slices.Equal(closed, []int{4, 7}) {
		t.Errorf("closed follow-ups of %v", closed)
	}
	if o := review.LatestRecords(recs, gate.StateOpen); len(o) != 3 { // 5, 6 (unread), 9 (reopened)
		t.Errorf("open follow-ups: %+v", o)
	}
	reads = nil
	endFollowUps(context.Background(), gh, file, "o/r", open)
	if len(reads) != 1 { // #6 only, again
		t.Errorf("second round read %v", reads)
	}
}

// A replace ref makes git read another object in place of the one it
// names. In a clone an agent wrote, the commit whose id cage checked would
// then not be the tree git checks out: cage's git does not read them.
func TestGuardedGitDoesNotReadReplaceRefs(t *testing.T) {
	dir := t.TempDir()
	git(t, dir, "init", "-q")
	if err := os.WriteFile(filepath.Join(dir, "f"), []byte("reviewed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git(t, dir, "add", "f")
	git(t, dir, "commit", "-q", "-m", "one")
	want := git(t, dir, "rev-parse", "HEAD")
	wantTree := git(t, dir, "rev-parse", "HEAD^{tree}")
	if err := os.WriteFile(filepath.Join(dir, "f"), []byte("something else\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git(t, dir, "commit", "-q", "-a", "-m", "two")
	other := git(t, dir, "rev-parse", "HEAD")
	git(t, dir, "replace", want, other)
	if got := git(t, dir, "rev-parse", want+"^{tree}"); got == wantTree {
		t.Fatal("the replace ref is not in effect: the test shows nothing")
	}
	g, err := newSafeGit(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := g.run(nil, "rev-parse", want+"^{tree}"); err != nil || got != wantTree {
		t.Errorf("tree of %s = %s, %v; want %s", want, got, err, wantTree)
	}
	if _, err := g.run(nil, "checkout", "--quiet", "--detach", want); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "f")); string(b) != "reviewed\n" {
		t.Errorf("checked out %q, want the commit's own file", b)
	}
}
