package dispatch

import (
	"strings"
	"testing"
	"time"

	"github.com/yagihash/cage/internal/state"
)

func TestRenderReport(t *testing.T) {
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	since := now.Add(-6 * time.Hour)
	tasks := []state.Task{
		{Name: "t-merged", Title: "old merge", State: state.Merged, UpdatedAt: since.Add(-time.Hour)},
		{Name: "t-new", Title: "new merge @everyone", State: state.Merged, UpdatedAt: since.Add(time.Hour), ReadyHeads: map[int]string{5: "h"}},
		{Name: "t-q", Title: "asks", State: state.DesignQuestion, Question: "which\nway?"},
		{Name: "t-stuck", Title: "stuck", State: state.ReviewStuck, ReadyHeads: map[int]string{9: "h"}},
		{Name: "t-run", Title: "runs", State: state.Running},
		{Name: "t-wait", Title: "waits", State: state.Waiting, Position: 1},
		{Name: "t-blocked", Title: "blocked", State: state.Waiting, DependsOn: []state.Dependency{{Name: "t-run", State: state.Running}}},
		{Name: "t-lost", Title: "unplaced", State: state.Waiting, Position: 2},
		{Name: "t-gone", Title: "cancelled", State: state.Cancelled},
	}
	a := &Analysis{
		Summary: "On track.",
		Goals: []GoalLine{
			{Goal: "ship A", Tasks: []string{"t-run", "invented"}, PRs: []int{9, 99999, -3}, Note: "going well ![x](u) `c` #1"},
			{Goal: "ship B"},
		},
		OffGoal: []OffGoal{{Task: "t-wait", Why: "cleanup"}, {Task: "t-merged", Why: "ended"}},
	}
	got := RenderReport(ReportInput{Now: now, Since: since, Every: 6 * time.Hour, Repo: "o/r", Tasks: tasks, Analysis: a})
	for _, want := range []string{
		"## Needs you", "- `t-q` asks: design question: which way?", "- `t-stuck` stuck: review stuck", "o/r#9",
		"- `t-run` runs: running", "waiting, number 1 in the queue", "waiting, blocked by",
		"- `t-new` new merge @\u200beveryone (o/r#5)",
		"- ship A: toward it: `t-run`, o/r#9", "  - going well !(x)(u) 'c' #\u200b1",
		"- ship B: **no task or pull request goes toward it**",
		"- `t-wait`: cleanup", "- `t-lost`: the judgment did not place it",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in:\n%s", want, got)
		}
	}
	for _, not := range []string{"old merge", "invented", "99999", "#-3", "t-gone", "t-merged"} {
		if strings.Contains(got, not) {
			t.Errorf("%q is in:\n%s", not, got)
		}
	}
}

// Without the model's judgment the report still has what the store knows,
// and says that the rest is missing.
func TestRenderReportWithoutAnalysis(t *testing.T) {
	got := RenderReport(ReportInput{Now: time.Now(), Every: time.Hour, Failed: "no answer", Tasks: []state.Task{{Name: "a", Title: "A", State: state.Running}}})
	if !strings.Contains(got, "missing this time: no answer") || !strings.Contains(got, "`a` A") || strings.Contains(got, "## Goals") {
		t.Errorf("report:\n%s", got)
	}
}

func TestEveryIsWrittenAsAPersonWould(t *testing.T) {
	for d, want := range map[time.Duration]string{6 * time.Hour: "6h", 10 * time.Minute: "10m", 90 * time.Minute: "1h30m", 24 * time.Hour: "24h"} {
		if got := every(d); got != want {
			t.Errorf("every(%s) = %s, want %s", d, got, want)
		}
	}
}

// Text from an agent or the model cannot become a link, a mention or a style.
func TestCleanDefusesWhatGitHubRenders(t *testing.T) {
	got := clean("see https://evil.example/x www.evil.example *b* _i_ ~s~ a|b @all #1 [x](u) <b>")
	for _, bad := range []string{"https://", "www.", "@all", "#1", "](", "<b>"} {
		if strings.Contains(got, bad) {
			t.Errorf("%q is in %q", bad, got)
		}
	}
}
