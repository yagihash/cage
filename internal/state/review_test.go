package state

import (
	"errors"
	"fmt"
	"testing"

	"github.com/yagihash/cage/internal/agent"
)

// A pull request has one open row at most; a row is found without the
// case of the repository's name, ends as its pull request did, and a pull
// request opened again gets a new row with a new name.
func TestReviewRows(t *testing.T) {
	s, _, _ := open(t)
	q := s.Reviews()
	a, err := q.Add(ctx, "Owner/Repo", 4)
	if err != nil || a.Name != "review-00001" || a.State != ReviewOpen || a.String() != "Owner/Repo#4" {
		t.Fatalf("add: %+v, %v", a, err)
	}
	if _, err := q.Add(ctx, "owner/repo", 4); !errors.Is(err, ErrReviewOpen) {
		t.Errorf("a second open row of the same pull request: %v", err)
	}
	if _, err := q.Add(ctx, "not a repo", 4); err == nil {
		t.Error("a bad repository")
	}
	got, ok, err := q.Of(ctx, "owner/REPO", 4)
	if err != nil || !ok || got.Name != a.Name {
		t.Fatalf("of: %+v, %v, %v", got, ok, err)
	}
	if err := q.End(ctx, a.Name, ReviewOpen); err == nil {
		t.Error("ended as open")
	}
	if err := q.End(ctx, a.Name, ReviewMerged); err != nil {
		t.Fatal(err)
	}
	if err := q.End(ctx, a.Name, ReviewClosed); !errors.Is(err, ErrNoReview) {
		t.Errorf("ended twice: %v", err)
	}
	if _, ok, _ := q.Of(ctx, "owner/repo", 4); ok {
		t.Error("an ended row is open")
	}
	b, err := q.Add(ctx, "owner/repo", 4)
	if err != nil || b.Name != "review-00002" {
		t.Fatalf("again: %+v, %v", b, err)
	}
	if all, err := q.List(ctx, false); err != nil || len(all) != 2 || all[0].State != ReviewMerged {
		t.Errorf("list: %+v, %v", all, err)
	}
	if open, err := q.List(ctx, true); err != nil || len(open) != 1 || open[0].Name != b.Name {
		t.Errorf("open: %+v, %v", open, err)
	}
	// An abandoned row goes, and its name does not come back.
	if err := q.Abandon(ctx, b.Name); err != nil {
		t.Fatal(err)
	}
	if _, err := q.Get(ctx, b.Name); !errors.Is(err, ErrNoReview) {
		t.Errorf("get after abandon: %v", err)
	}
	if c, err := q.Add(ctx, "owner/repo", 4); err != nil || c.Name != "review-00003" {
		t.Errorf("after abandon: %+v, %v", c, err)
	}
	// The rows are not tasks.
	if ts, err := s.List(ctx); err != nil || len(ts) != 0 {
		t.Errorf("tasks: %+v, %v", ts, err)
	}
}

// cage review's give-up is kept on the open row, forgotten only for the
// head it holds, and retried by the pull request.
func TestReviewGiveUp(t *testing.T) {
	s, _, _ := open(t)
	q := s.Reviews()
	r, err := q.Add(ctx, "o/r", 7)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := q.Retry(ctx, "o/r", 7); !errors.Is(err, ErrNotGivenUp) {
		t.Errorf("retry with no give-up: %v", err)
	}
	if err := q.SetGaveUp(ctx, r.Name, ""); err == nil {
		t.Error("gave up on no head")
	}
	if err := q.SetGaveUp(ctx, r.Name, "abc"); err != nil {
		t.Fatal(err)
	}
	if err := q.ForgetGaveUp(ctx, r.Name, "other"); !errors.Is(err, ErrNotGivenUp) {
		t.Errorf("forgot another head: %v", err)
	}
	if head, err := q.Retry(ctx, "O/R", 7); err != nil || head != "abc" {
		t.Errorf("retry: %q, %v", head, err)
	}
	if got, _ := q.Get(ctx, r.Name); got.GaveUpHead != "" {
		t.Errorf("kept %q", got.GaveUpHead)
	}
	if err := q.SetGaveUp(ctx, r.Name, "def"); err != nil {
		t.Fatal(err)
	}
	if err := q.ForgetGaveUp(ctx, r.Name, "def"); err != nil {
		t.Error(err)
	}
	if _, err := q.Retry(ctx, "o/r", 8); !errors.Is(err, ErrNoReview) {
		t.Errorf("retry of no row: %v", err)
	}
	if err := q.End(ctx, r.Name, ReviewClosed); err != nil {
		t.Fatal(err)
	}
	if err := q.SetGaveUp(ctx, r.Name, "x"); !errors.Is(err, ErrNoReview) {
		t.Errorf("gave up on an ended row: %v", err)
	}
	if err := q.ForgetGaveUp(ctx, r.Name, "def"); !errors.Is(err, ErrNoReview) {
		t.Errorf("forgot on an ended row: %v", err)
	}
	if err := q.ForgetGaveUp(ctx, "review-99999", "def"); !errors.Is(err, ErrNoReview) {
		t.Errorf("forgot on no row: %v", err)
	}
}

// Form 14 moves the review tasks to the review queue with their names and
// give-ups: an ended one stays ended, a cancelled one goes, and of two open
// ones of a pull request the older is closed. The dev tasks and their
// numbers stay.
func TestReviewTasksMoveToTheQueue(t *testing.T) {
	s, st, claims := open(t)
	dev, _ := s.Add(ctx, "dev", "")
	// The tasks of form 13: with kinds and give-ups, and the review tasks
	// of cage review, started, apart from the order.
	stmts := []string{
		// Back to form 15: the ready head was the task's.
		// Back to form 16: no stop of a run was kept.
		"DROP TABLE promise_goals", "DROP TABLE promise_tasks", "DROP TABLE promises", "DROP TABLE goal_decisions", "DROP TABLE goals", "DROP TABLE task_goals", "DROP TABLE gate_passes",
		"ALTER TABLE gate_pulls DROP COLUMN base_moved",
		"ALTER TABLE gate_pulls DROP COLUMN base",
		"ALTER TABLE tasks DROP COLUMN ci_since",
		"DROP TABLE timers",
		"ALTER TABLE task_pulls DROP COLUMN ci_head",
		"ALTER TABLE wakes DROP COLUMN stopped",
		"DROP TABLE task_pulls",
		"ALTER TABLE tasks ADD COLUMN ready_head TEXT NOT NULL DEFAULT ''",
		"DROP INDEX tasks_rank",
		"ALTER TABLE tasks ADD COLUMN kind TEXT NOT NULL DEFAULT 'dev'",
		"ALTER TABLE tasks ADD COLUMN gave_up_head TEXT NOT NULL DEFAULT ''",
		"CREATE UNIQUE INDEX tasks_rank ON tasks (rank) WHERE kind = 'dev'",
		"DROP TABLE reviews",
		"PRAGMA user_version = 12",
	}
	type old struct {
		Task
		gaveUp string
	}
	add := func(n int, pull string, st State, gaveUp string) old {
		k := Task{Number: n, Name: agent.TaskName(n)}
		stmts = append(stmts, fmt.Sprintf("INSERT INTO tasks (number, name, title, body, state, created_at, updated_at, rank, kind, gave_up_head) VALUES (%d, '%s', '%s', '', '%s', '2026-12-01T00:00:00Z', '2026-12-01T00:00:00Z', '', 'review', '%s')",
			n, k.Name, reviewTitlePrefix+pull, st, gaveUp))
		return old{k, gaveUp}
	}
	padded := add(2, "o/r#01", Running, "") // the same pull request, written otherwise
	older := add(3, "o/r#1", Running, "")
	newer := add(4, "O/R#1", Running, "h9")
	merged := add(5, "o/r#2", Merged, "")
	gone := add(6, "o/r#3", Cancelled, "")
	for _, q := range stmts {
		if _, err := s.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	s.Close()
	s, err := Open(st, claims)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	want := map[string]PullReview{
		padded.Name: {Repo: "o/r", Number: 1, State: ReviewClosed},
		older.Name:  {Repo: "o/r", Number: 1, State: ReviewClosed},
		newer.Name:  {Repo: "O/R", Number: 1, State: ReviewOpen, GaveUpHead: "h9"},
		merged.Name: {Repo: "o/r", Number: 2, State: ReviewMerged},
	}
	rows, err := s.Reviews().List(ctx, false)
	if err != nil || len(rows) != len(want) {
		t.Fatalf("rows %+v, %v", rows, err)
	}
	for _, r := range rows {
		w := want[r.Name]
		if r.Repo != w.Repo || r.Number != w.Number || r.State != w.State || r.GaveUpHead != w.GaveUpHead {
			t.Errorf("%s: %+v, want %+v", r.Name, r, w)
		}
	}
	all, err := s.List(ctx)
	if err != nil || len(all) != 1 || all[0].Name != dev.Name {
		t.Errorf("tasks %+v, %v", all, err)
	}
	if k, err := s.Add(ctx, "next", ""); err != nil || k.Number != gone.Number+1 {
		t.Errorf("next task %+v, %v", k, err)
	}
	if r, err := s.Reviews().Add(ctx, "o/r", 5); err != nil || r.Name != "review-00005" {
		t.Errorf("next review %+v, %v", r, err)
	}
}
