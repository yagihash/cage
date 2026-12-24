package cli

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yagihash/cage/internal/agent"
	"github.com/yagihash/cage/internal/gate"
	"github.com/yagihash/cage/internal/gitcheck"
	"github.com/yagihash/cage/internal/review"
	"github.com/yagihash/cage/internal/state"
)

func reviewToken(_ context.Context, repo string) (string, error) { return "tok", nil }

// Decision 2: each pull request has a worktree and generated files of its
// own, made as a task's is; the next head of the pull request finds them.
func TestEachPullRequestHasItsOwnWorktree(t *testing.T) {
	dir, _, newMain := taskFixture(t, "claude")
	c := loadTaskConfig(t, dir)
	ctx := context.Background()
	one, err := reviewTask(ctx, c, review.Target{Repo: "o/r", N: 1, Head: sha}, reviewToken)
	if err != nil {
		t.Fatal(err)
	}
	two, err := reviewTask(ctx, c, review.Target{Repo: "o/r", N: 2, Head: sha}, reviewToken)
	if err != nil {
		t.Fatal(err)
	}
	if one == two || c.TaskWorktree(one) == c.TaskWorktree(two) {
		t.Fatalf("pull requests 1 and 2 share %s", one)
	}
	for _, name := range []string{one, two} {
		wt := c.TaskWorktree(name)
		if err := gitcheck.Check(wt); err != nil {
			t.Errorf("%s: not a plain clone: %v", wt, err)
		}
		if got := git(t, wt, "rev-parse", "HEAD"); got != newMain {
			t.Errorf("%s is at %s, want origin/main", wt, got)
		}
	}
	// The generated files are the task's own, so two reviewers do not
	// overwrite each other's.
	t1, _ := c.ForTask(one)
	t2, _ := c.ForTask(two)
	if t1.Worktree == t2.Worktree {
		t.Errorf("both use %s", t1.Worktree)
	}
	// A pull request whose review ended (closed, then opened again) gets a
	// new one: an ended review is not used again.
	store, err := openStore(c)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Reviews().End(ctx, two, state.ReviewClosed); err != nil {
		t.Fatal(err)
	}
	if reopened, err := reviewTask(ctx, c, review.Target{Repo: "o/r", N: 2, Head: sha}, reviewToken); err != nil || reopened == two {
		t.Errorf("a reopened pull request got %s, %v; want a new review", reopened, err)
	}
	// The reviews are no tasks.
	if ts, _ := store.List(ctx); len(ts) != 0 {
		t.Errorf("tasks %+v", ts)
	}
	// The next head keeps the review, and gets a worktree made anew:
	// nothing the first review left in it is there, in .git either.
	wt := c.TaskWorktree(one)
	for _, left := range []string{"left", ".git/index.lock", ".git/refs/replace/" + strings.Repeat("a", 40)} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(wt, left)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(wt, left), []byte(newMain+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	again, err := reviewTask(ctx, c, review.Target{Repo: "o/r", N: 1, Head: strings.Repeat("a", 40)}, reviewToken)
	if err != nil || again != one {
		t.Fatalf("the next head got %s, %v; want %s", again, err, one)
	}
	for _, left := range []string{"left", ".git/index.lock", ".git/refs/replace"} {
		if _, err := os.Lstat(filepath.Join(wt, left)); err == nil {
			t.Errorf("%s of the earlier review is still there", left)
		}
	}
	if err := gitcheck.Check(wt); err != nil {
		t.Errorf("the worktree made again is not a plain clone: %v", err)
	}
	if got := git(t, wt, "rev-parse", "HEAD"); got != newMain {
		t.Errorf("the worktree made again is at %s, want origin/main", got)
	}
	// Not under a reviewer that still runs in it.
	lock, err := c.LockTask(one)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reviewTask(ctx, c, review.Target{Repo: "o/r", N: 1, Head: sha}, reviewToken); !errors.Is(err, agent.ErrTaskBusy) {
		t.Errorf("with a reviewer running in the worktree: %v, want ErrTaskBusy", err)
	}
	lock.Close()
	if _, err := os.Lstat(wt); err != nil {
		t.Errorf("the worktree of a running reviewer was removed: %v", err)
	}
	if _, err := reviewTask(ctx, c, review.Target{Repo: "-o/r", N: 1, Head: sha}, reviewToken); err == nil {
		t.Error("a repository that looks like an option was taken")
	}
}

func pullState(states map[string]string) roundTripFunc {
	return func(r *http.Request) (*http.Response, error) {
		body, ok := states[r.URL.Path]
		code := 200
		if !ok {
			code, body = 404, "no"
		}
		return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}, Request: r}, nil
	}
}

// Decision 2: the worktree goes when the pull request is merged or closed,
// without running git in it, and not before, nor while a reviewer runs.
func TestEndedPullRequestsWorktreesAreRemoved(t *testing.T) {
	dir, _, _ := taskFixture(t, "claude")
	c := loadTaskConfig(t, dir)
	ctx := context.Background()
	names := map[int]string{}
	for n := 1; n <= 7; n++ {
		name, err := reviewTask(ctx, c, review.Target{Repo: "o/r", N: n, Head: sha}, reviewToken)
		if err != nil {
			t.Fatal(err)
		}
		names[n] = name
	}
	// Something in a worktree that would run if git ran there.
	os.WriteFile(c.TaskWorktree(names[1])+"/.git/config", []byte("[core]\n\tfsmonitor = touch "+dir+"/PWNED\n"), 0o600)
	const merged = `{"number":%d,"state":"closed","merged":true,"base":{"repo":{"full_name":"o/r"}}}`
	const open = `{"number":%d,"state":"open","base":{"repo":{"full_name":"o/r"}}}`
	gh := &gate.GitHub{Base: "https://api.github.com", Token: reviewToken, HTTPClient: &http.Client{Transport: pullState(map[string]string{
		"/repos/o/r/pulls/1": strings.Replace(merged, "%d", "1", 1),
		"/repos/o/r/pulls/2": strings.Replace(`{"number":2,"state":"closed","merged":false,"base":{"repo":{"full_name":"o/r"}}}`, "%d", "2", 1),
		"/repos/o/r/pulls/3": strings.Replace(open, "%d", "3", 1), // open, yet not in the list that was read
		"/repos/o/r/pulls/4": strings.Replace(merged, "%d", "4", 1),
		// 5 is kept by the caller; 6 cannot be read
	})}}
	// 7 ended with its files left (closed when the review tasks moved to
	// the queue): they go, and GitHub is not asked.
	{
		store, err := openStore(c)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Reviews().End(ctx, names[7], state.ReviewClosed); err != nil {
			t.Fatal(err)
		}
		store.Close()
	}
	c.EnsureClaim(names[4])
	lock, err := c.LockTask(names[4]) // a reviewer runs in 4
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	keep := func(n int) bool { return n == 5 }
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err := cleanReviews(ctx, c, gh, "o/r", keep, log); err == nil {
		t.Error("an unreadable pull request was not reported")
	}
	for n, want := range map[int]bool{1: false, 2: false, 3: true, 4: true, 5: true, 6: true, 7: false} {
		_, err := os.Lstat(c.TaskWorktree(names[n]))
		if present := err == nil; present != want {
			t.Errorf("pull request %d: worktree present %v, want %v", n, present, want)
		}
	}
	if _, err := os.Lstat(dir + "/PWNED"); err == nil {
		t.Error("git ran in a worktree that was removed")
	}
	// The store is told how each ended, and the others go on.
	store, err := openStore(c)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	for n, want := range map[int]state.ReviewState{1: state.ReviewMerged, 2: state.ReviewClosed, 3: state.ReviewOpen, 4: state.ReviewOpen} {
		if got, err := store.Reviews().Get(ctx, names[n]); err != nil || got.State != want {
			t.Errorf("pull request %d: review %+v, err %v; want %s", n, got, err, want)
		}
	}
	// A repository other than the one asked about is left alone.
	if err := cleanReviews(ctx, c, gh, "o/other", func(int) bool { return false }, log); err != nil {
		t.Errorf("err = %v", err)
	}
	if _, err := os.Lstat(c.TaskWorktree(names[3])); err != nil {
		t.Errorf("another repository's pull request: %v", err)
	}
}

// Decision 2: the reviewer is started in the pull request's review, so that its generated files are the pull
// request's own.
func TestTheReviewerStartsInThePullRequestsTask(t *testing.T) {
	dir := t.TempDir()
	writeFollowUpsConfig(t, dir)
	cfg, err := review.LoadConfig(dir + "/review.yaml")
	if err != nil {
		t.Fatal(err)
	}
	argsFile := dir + "/args"
	self := dir + "/cage"
	os.WriteFile(self, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > "+argsFile+"\necho '{}'\n"), 0o755)
	env, _, _ := testEnv(dir)
	if _, err := launchReviewer(context.Background(), self, cfg, "00007-keen-otter", "p", "do it", review.Target{Repo: "o/r", N: 3, Head: sha}, env); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(argsFile)
	got := strings.Split(strings.TrimSpace(string(b)), "\n")
	want := []string{"agent", "run", "--config", cfg.Agent, "--role", "review", "--review", "00007-keen-otter", "--"}
	if len(got) < len(want) || strings.Join(got[:len(want)], " ") != strings.Join(want, " ") {
		t.Errorf("args %q, want them to start %q", got, want)
	}
}

// A review whose worktree cannot be made is removed; a retry makes a new
// one, under a new name.
func TestReviewWhoseWorktreeFailsIsRemoved(t *testing.T) {
	dir, _, _ := taskFixture(t, "claude")
	c := loadTaskConfig(t, dir)
	ctx := context.Background()
	old := fetchBase
	fetchBase = func(*safeGit, string, string) error { return io.ErrUnexpectedEOF }
	_, err := reviewTask(ctx, c, review.Target{Repo: "o/r", N: 1, Head: sha}, reviewToken)
	fetchBase = old
	if err == nil {
		t.Fatal("a failed fetch went on")
	}
	store, err := openStore(c)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if rows, _ := store.Reviews().List(ctx, false); len(rows) != 0 {
		t.Fatalf("reviews %+v", rows)
	}
	name, err := reviewTask(ctx, c, review.Target{Repo: "o/r", N: 1, Head: sha}, reviewToken)
	if err != nil || name != "review-00002" {
		t.Fatalf("retry: %s, %v", name, err)
	}
	if got, _ := store.Reviews().Get(ctx, name); got.State != state.ReviewOpen {
		t.Errorf("review %+v", got)
	}
	if ts, _ := store.List(ctx); len(ts) != 0 {
		t.Errorf("tasks %+v", ts)
	}
}
