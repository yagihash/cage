package gate

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// summary is the text of the gate's latest check on sha.
func (f *movingFake) summary(sha string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	runs := f.runs[sha]
	if len(runs) == 0 {
		return ""
	}
	out, _ := runs[len(runs)-1]["output"].(map[string]any)
	title, _ := out["title"].(string)
	text, _ := out["summary"].(string)
	return title + "\n" + text
}

func (f *movingFake) timeline(approvedAt string, events ...map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.approvedAt, f.events = approvedAt, events
}

// An approval is of what the pull request would merge into the base it
// had: after the base is changed, the same head merges another diff, and
// the approval made before counts for nothing until a new one is made.
func TestAnApprovalFromBeforeABaseChangeDoesNotCount(t *testing.T) {
	ctx := context.Background()
	changed := map[string]any{"event": "base_ref_changed", "created_at": "2026-12-01T10:00:00Z"}
	for name, c := range map[string]struct {
		approvedAt string
		events     []map[string]any
		pass       bool
	}{
		"approved before the change":               {"2026-12-01T09:00:00Z", []map[string]any{changed}, false},
		"approved in the second of the change":     {"2026-12-01T10:00:00Z", []map[string]any{changed}, false},
		"approved after the change":                {"2026-12-01T11:00:00Z", []map[string]any{changed}, true},
		"no change":                                {"2026-12-01T09:00:00Z", []map[string]any{{"event": "labeled", "created_at": "2026-12-01T10:00:00Z"}}, true},
		"the base changed twice, approved between": {"2026-12-01T10:30:00Z", []map[string]any{changed, {"event": "base_ref_changed", "created_at": "2026-12-01T11:00:00Z"}}, false},
		"GitHub changed the base":                  {"2026-12-01T09:00:00Z", []map[string]any{{"event": "automatic_base_change_succeeded", "created_at": "2026-12-01T10:00:00Z"}}, false},
		// The timeline's order tells it where the times do not.
		"the review comes before the change in the timeline": {"2026-12-01T10:00:01Z", []map[string]any{
			{"event": "reviewed", "id": 1, "user": map[string]any{"login": reviewer}, "state": "approved", "commit_id": "aaa"}, changed,
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			f, r := newMoving(t)
			f.timeline(c.approvedAt, c.events...)
			if err := r.Round(ctx); err != nil {
				t.Fatal(err)
			}
			got := f.latest("aaa")
			if c.pass != (got == "pass") {
				t.Fatalf("the check: %q", got)
			}
			if !c.pass && !strings.Contains(f.summary("aaa"), "the base was changed to main after an approval") {
				t.Errorf("the check does not say why: %q", f.summary("aaa"))
			}
		})
	}
}

// The reviews and the talk of before the change are kept, on no commit:
// nothing takes them for a word on the head.
func TestReviewsFromBeforeABaseChangeAreOnNoCommit(t *testing.T) {
	f, r := newMoving(t)
	f.timeline("2026-12-01T09:00:00Z",
		map[string]any{"event": "reviewed", "id": 1, "user": map[string]any{"login": reviewer}, "state": "approved", "commit_id": "aaa", "created_at": "2026-12-01T09:00:00Z"},
		map[string]any{"event": "base_ref_changed", "created_at": "2026-12-01T10:00:00Z"},
		map[string]any{"event": "reviewed", "id": 2, "user": map[string]any{"login": reviewer}, "state": "changes_requested", "commit_id": "aaa", "created_at": "2026-12-01T11:00:00Z"},
	)
	pr, err := r.GitHub.PullRequest(context.Background(), repo, 7)
	if err != nil {
		t.Fatal(err)
	}
	if pr.BaseChanges != 1 || pr.OldApprovals != 1 {
		t.Errorf("base changes %d, old approvals %d", pr.BaseChanges, pr.OldApprovals)
	}
	if len(pr.Reviews) != 1 || pr.Reviews[0].CommitID != "" || ApprovedOn(pr.Reviews, reviewer, "aaa") {
		t.Errorf("reviews = %+v", pr.Reviews)
	}
	if len(pr.Talk) != 2 || pr.Talk[0].CommitID != "" || pr.Talk[1].CommitID != "aaa" {
		t.Errorf("talk = %+v", pr.Talk)
	}
}

// The gate saw another base before, and the timeline holds no change of
// it: which reviews came first cannot be told, and nothing passes.
func TestABaseChangeTheTimelineDoesNotHoldIsNotDecided(t *testing.T) {
	f, r := newMoving(t)
	r.Records = &fakeRecords{moved: true}
	if err := r.Round(context.Background()); err == nil {
		t.Error("the round says nothing of it")
	}
	if got := f.latest("aaa"); got == "pass" || got == "" {
		t.Errorf("the check: %q", got)
	}
}

// The passes are in the gate's records: a gate that starts again takes
// them back from the commits a pull request has left since, and from a
// pull request that was closed.
func TestAGateThatStartsAgainTakesBackThePassesOfTheOneBefore(t *testing.T) {
	ctx := context.Background()
	f, r := newMoving(t)
	rec := &fakeRecords{}
	r.Records = rec
	if err := r.Round(ctx); err != nil {
		t.Fatal(err)
	}
	if got := f.latest("aaa"); got != "pass" || !rec.passes["o/r#7@aaa"] {
		t.Fatalf("the first head: %q, recorded %v", got, rec.passes)
	}
	again := func() *Runner {
		return &Runner{Gate: r.Gate, GitHub: r.GitHub, Repositories: r.Repositories, Log: r.Log, Out: r.Out, Records: rec}
	}
	f.set("bbb", "open")
	if err := again().Round(ctx); err != nil {
		t.Fatal(err)
	}
	if got := f.latest("aaa"); !strings.Contains(got, "no longer the head") {
		t.Errorf("the commit the pull request left: %q", got)
	}
	if rec.passes["o/r#7@aaa"] || !rec.passes["o/r#7@bbb"] {
		t.Errorf("recorded %v", rec.passes)
	}
	f.set("bbb", "closed")
	if err := again().Round(ctx); err != nil {
		t.Fatal(err)
	}
	if got := f.latest("bbb"); !strings.Contains(got, "closed") {
		t.Errorf("the closed pull request: %q", got)
	}
	if len(rec.passes) != 0 {
		t.Errorf("recorded %v", rec.passes)
	}
}

// A pass that cannot be recorded is one the gate could never take back:
// it is not reported.
func TestAPassThatCannotBeRecordedIsNotReported(t *testing.T) {
	f, r := newMoving(t)
	r.Records = &fakeRecords{passFail: errors.New("disk full")}
	if err := r.Round(context.Background()); err == nil {
		t.Error("the round says nothing of it")
	}
	if got := f.latest("aaa"); got == "pass" || got == "" {
		t.Errorf("the check: %q", got)
	}
}

// Where a pull request stands is read twice, by a round and before a verdict
// is posted: the two agree on one that did not move, or no verdict would be.
func TestPositionAgreesWithPullRequest(t *testing.T) {
	f, r := newMoving(t)
	f.timeline("2026-12-01T09:00:00Z",
		map[string]any{"event": "head_ref_force_pushed", "created_at": "2026-12-01T10:00:00Z"},
		map[string]any{"event": "base_ref_changed", "created_at": "2026-12-01T10:01:00Z"},
		map[string]any{"event": "automatic_base_change_succeeded", "created_at": "2026-12-01T10:02:00Z"},
		map[string]any{"event": "head_ref_force_pushed", "created_at": "2026-12-01T10:03:00Z"},
		map[string]any{"event": "head_ref_force_pushed", "created_at": "2026-12-01T10:04:00Z"},
	)
	pr, err := r.GitHub.PullRequest(context.Background(), repo, 7)
	if err != nil {
		t.Fatal(err)
	}
	got, err := r.GitHub.Position(context.Background(), repo, 7)
	want := Position{State: StateOpen, Head: "aaa", Base: "main", BaseChanges: 2, HeadRewrites: 3}
	if err != nil || got != want {
		t.Errorf("Position = %+v, %v; want %+v", got, err, want)
	}
	if of := (Position{pr.State, pr.HeadSHA, pr.Base, pr.BaseChanges, pr.HeadRewrites}); of != want {
		t.Errorf("PullRequest says %+v; want %+v", of, want)
	}
}
