package cli

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/yagihash/cage/internal/agent"
	"github.com/yagihash/cage/internal/review"
	"github.com/yagihash/cage/internal/state"
)

// cage agent run --review runs the agent in an open review's worktree,
// which cage review made, and refuses an ended review, one with no
// worktree, and a name that is no review's (ADR-062).
func TestAgentRunInAReview(t *testing.T) {
	dir, _, _ := taskFixture(t, fakeClaude(t))
	c := loadTaskConfig(t, dir)
	ctx := context.Background()
	name, err := reviewTask(ctx, c, review.Target{Repo: "o/r", N: 1, Head: sha}, reviewToken)
	if err != nil {
		t.Fatal(err)
	}
	if e, code := runAgentTask(t, dir, "--review", name); code != 0 {
		t.Fatalf("run: %s", e)
	}
	if e, code := runAgentTask(t, dir, "--review", name, "--task", "new"); code == 0 {
		t.Errorf("--review with --task: %s", e)
	}
	if e, code := runAgentTask(t, dir, "--review", "nope"); code == 0 || !strings.Contains(e, "review-00042") {
		t.Errorf("a bad name: %d %s", code, e)
	}
	if e, code := runAgentTask(t, dir, "--review", "review-00099"); code == 0 || !strings.Contains(e, "no such review") {
		t.Errorf("no such review: %d %s", code, e)
	}
	store, err := openStore(c)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	other, err := store.Reviews().Add(ctx, "o/r", 2)
	if err != nil {
		t.Fatal(err)
	}
	if e, code := runAgentTask(t, dir, "--review", other.Name); code == 0 || !strings.Contains(e, "no worktree") {
		t.Errorf("no worktree: %d %s", code, e)
	}
	if err := store.Reviews().End(ctx, name, state.ReviewMerged); err != nil {
		t.Fatal(err)
	}
	if e, code := runAgentTask(t, dir, "--review", name); code == 0 || !strings.Contains(e, "merged") {
		t.Errorf("an ended review: %d %s", code, e)
	}
}

// cage review retry forgets the head cage review gave up on for a pull
// request (ADR-062).
func TestReviewRetry(t *testing.T) {
	dir := agentFixture(t, "/nonexistent/claude")
	store, err := openStore(loadTaskConfig(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	r, err := store.Reviews().Add(ctx, "o/r", 3)
	if err != nil {
		t.Fatal(err)
	}
	retry := func(args ...string) (string, string, int) {
		env, out, errb := testEnv(dir)
		code := Main(ctx, append([]string{"cage", "review", "retry", "--config", "agent.yaml"}, args...), env)
		return out.String(), errb.String(), code
	}
	if _, e, code := retry("o/r#3"); code == 0 || !strings.Contains(e, "has not given up") {
		t.Errorf("no give-up: %d %q", code, e)
	}
	if err := store.Reviews().SetGaveUp(ctx, r.Name, sha); err != nil {
		t.Fatal(err)
	}
	if out, e, code := retry("O/R#3"); code != 0 || !strings.Contains(out, "started on "+sha[:12]) {
		t.Errorf("retry: %d %q %q", code, out, e)
	}
	if got, _ := store.Reviews().Get(ctx, r.Name); got.GaveUpHead != "" {
		t.Errorf("kept %q", got.GaveUpHead)
	}
	for _, bad := range []string{"o/r", "o/r#x", "-o/r#3", "o/r#0"} {
		if _, _, code := retry(bad); code == 0 {
			t.Errorf("%q was taken", bad)
		}
	}
	if _, e, code := retry("o/r#4"); code == 0 || !strings.Contains(e, "no open review") {
		t.Errorf("no review: %d %q", code, e)
	}
}

// cage review list shows the open reviews, with the head cage review gave
// up on; --all the ended ones too; --json the rows (ADR-062).
func TestReviewList(t *testing.T) {
	dir := agentFixture(t, "/nonexistent/claude")
	s, err := openStore(loadTaskConfig(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	a, _ := s.Reviews().Add(ctx, "o/r", 1)
	b, _ := s.Reviews().Add(ctx, "o/r", 2)
	if err := s.Reviews().SetGaveUp(ctx, b.Name, sha); err != nil {
		t.Fatal(err)
	}
	if err := s.Reviews().End(ctx, a.Name, state.ReviewMerged); err != nil {
		t.Fatal(err)
	}
	s.Close()
	list := func(args ...string) string {
		env, out, errb := testEnv(dir)
		if code := Main(ctx, append([]string{"cage", "review", "list", "--config", "agent.yaml"}, args...), env); code != 0 {
			t.Fatalf("%v: %d %q", args, code, errb.String())
		}
		return out.String()
	}
	if got, want := list(), "o/r#2\t"+b.Name+"\topen\tgave up on "+sha[:12]+" (cage review retry o/r#2)\n"; got != want {
		t.Errorf("list %q, want %q", got, want)
	}
	if got := list("--all"); !strings.HasPrefix(got, "o/r#1\t"+a.Name+"\tmerged\n") {
		t.Errorf("list --all %q", got)
	}
	var rows []state.PullReview
	if err := json.Unmarshal([]byte(list("--json")), &rows); err != nil || len(rows) != 1 || rows[0].GaveUpHead != sha {
		t.Errorf("json %+v, %v", rows, err)
	}
}

// cage task list shows the tasks only: the reviews are not tasks, and
// there are no kinds to choose (ADR-062).
func TestTaskListHasNoReviews(t *testing.T) {
	dir := agentFixture(t, "/nonexistent/claude")
	s, err := openStore(loadTaskConfig(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	dev, _ := s.Add(ctx, "work", "")
	if _, err := s.Reviews().Add(ctx, "o/r", 5); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if out, _, _ := cageTask(t, dir, "", "list"); out != "1\t"+dev.Name+"\twaiting\twork\n" {
		t.Errorf("list %q", out)
	}
	if out, _, _ := cageTask(t, dir, "", "list", "--json"); strings.Contains(out, "kind") || !strings.Contains(out, dev.Name) {
		t.Errorf("json %q", out)
	}
	for _, flag := range []string{"--kind", "--all"} {
		if _, _, code := cageTask(t, dir, "", "list", flag, "review"); code == 0 {
			t.Errorf("list %s was taken", flag)
		}
	}
	if out, _, _ := cageTask(t, dir, "", "show", dev.Name); strings.Contains(out, "kind:") {
		t.Errorf("show %q", out)
	}
}

// ADR-059: cage task retry starts the reviewer again
// on the head cage review gave up on, for a task in review_stuck: the
// reviews that gave up on its ready head forget it. A task that is not
// stuck is refused, with a pointer to cage review retry (ADR-062).
func TestTaskRetry(t *testing.T) {
	dir := agentFixture(t, "/nonexistent/claude")
	s, err := openStore(loadTaskConfig(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	d, _ := s.Add(ctx, "work", "")
	r, _ := s.Reviews().Add(ctx, "o/r", 7)
	for _, err := range []error{
		s.Start(ctx, d.Name),
		s.SetReadyHeads(ctx, d.Name, []state.Pull{{Number: 7, Branch: agent.TaskBranch(d.Name), Head: "0123456789abcdef"}}, 1),
		s.StuckOnReview(ctx, d.Name),
		s.Reviews().SetGaveUp(ctx, r.Name, "0123456789abcdef"),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	s.Close()
	if out, e, code := cageTask(t, dir, "", "retry", d.Name); code != 0 || out != d.Name+"\tthe reviewer is started on 0123456789ab again\n" {
		t.Errorf("retry: %d %q %q", code, out, e)
	}
	if _, e, code := cageTask(t, dir, "", "retry", d.Name); code == 0 || !strings.Contains(e, "cage review retry") {
		t.Errorf("a second retry: %d %q", code, e)
	}
	for _, sub := range []string{"retry", "show"} {
		if _, e, code := cageTask(t, dir, "", sub, r.Name); code == 0 || !strings.Contains(e, "review of o/r#7") || !strings.Contains(e, "cage review retry o/r#7") {
			t.Errorf("%s of a review: %d %q", sub, code, e)
		}
	}
	if _, e, code := cageTask(t, dir, "", "show", agent.TaskName(99)); code == 0 || !strings.Contains(e, "no such task") {
		t.Errorf("show of nothing: %d %q", code, e)
	}
}
