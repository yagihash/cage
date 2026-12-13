package dispatch

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yagihash/cage/internal/github"
	"github.com/yagihash/cage/internal/state"
)

type fakeReporter struct {
	err   error
	goals string
	tasks int
}

func (f *fakeReporter) Report(_ context.Context, goals string, tasks []state.Task) (Analysis, error) {
	f.goals, f.tasks = goals, len(tasks)
	return Analysis{Summary: "fine", Goals: []GoalLine{{Goal: "g"}}}, f.err
}

type fakePublisher struct {
	mu     sync.Mutex
	bodies []string
	err    error
	done   chan struct{}
}

func (f *fakePublisher) Publish(_ context.Context, title, body string) (github.Issue, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.bodies = append(f.bodies, body)
	defer func() { f.done <- struct{}{} }()
	return github.Issue{Number: 4, URL: "https://github.com/o/r/issues/4"}, f.err
}

func reportRig(t *testing.T) (*rig, *fakeReporter, *fakePublisher, *time.Time) {
	t.Helper()
	r := newRig(t, 2)
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	r.d.Now = func() time.Time { return now }
	goals := t.TempDir() + "/goals.md"
	if err := os.WriteFile(goals, []byte("ship it"), 0o600); err != nil {
		t.Fatal(err)
	}
	rep, pub := &fakeReporter{}, &fakePublisher{done: make(chan struct{}, 4)}
	r.d.Report = NewReport(&ReportRunner{Reporter: rep, Publisher: pub, Goals: goals, Title: "report", Repo: "o/r", Every: time.Hour, Dir: t.TempDir()})
	if err := r.d.ArmReport(ctx); err != nil {
		t.Fatal(err)
	}
	return r, rep, pub, &now
}

// The report is made when its timer is due, again at each interval, and its
// body is what the model judged and what the store holds.
func TestTheReportIsMadeWhenItsTimerIsDue(t *testing.T) {
	r, rep, pub, clock := reportRig(t)
	r.add(t, state.Waiting)
	r.round(t)
	if len(pub.bodies) != 0 {
		t.Fatal("made before its time")
	}
	*clock = clock.Add(firstReportDelay)
	r.round(t)
	r.d.WaitReports()
	if len(pub.bodies) != 1 || rep.goals != "ship it" || rep.tasks != 1 || !strings.Contains(pub.bodies[0], "fine") {
		t.Fatalf("bodies %q, reporter %+v", pub.bodies, rep)
	}
	tm, _, _ := r.store.TimerOf(ctx, KindReport, "")
	if !tm.Due.Equal(clock.Add(time.Hour)) {
		t.Errorf("next at %s, now %s", tm.Due, clock)
	}
	// Arming again keeps the time.
	if err := r.d.ArmReport(ctx); err != nil {
		t.Fatal(err)
	}
	if again, _, _ := r.store.TimerOf(ctx, KindReport, ""); !again.Due.Equal(tm.Due) {
		t.Errorf("moved to %s", again.Due)
	}
	if got := readMark(r.d.Report.Dir); !got.Equal(*clock) {
		t.Errorf("mark %s", got)
	}
}

// A judgment that fails still gives a report, and says so; a pin that fails
// is not a failure to write.
func TestAReportWithoutJudgmentIsStillWritten(t *testing.T) {
	r, rep, pub, clock := reportRig(t)
	rep.err = errors.New("no answer")
	pub.err = &github.PinError{Err: errors.New("denied")}
	*clock = clock.Add(time.Minute)
	r.round(t)
	r.d.WaitReports()
	if len(pub.bodies) != 1 || !strings.Contains(pub.bodies[0], "missing this time: the model's run gave no answer") {
		t.Fatalf("bodies %q", pub.bodies)
	}
	if readMark(r.d.Report.Dir).IsZero() {
		t.Error("a written report left no mark")
	}
}

// A report that cannot be written leaves the mark, so the next one tells
// what merged since the last that was written.
func TestAFailedWriteKeepsTheMark(t *testing.T) {
	r, _, pub, clock := reportRig(t)
	pub.err = errors.New("GitHub is down")
	*clock = clock.Add(time.Minute)
	r.round(t)
	r.d.WaitReports()
	if !readMark(r.d.Report.Dir).IsZero() {
		t.Error("the mark moved")
	}
}

func TestArmReportDropsTheTimerWhenReportIsOff(t *testing.T) {
	r, _, _, _ := reportRig(t)
	r.d.Report = nil
	if err := r.d.ArmReport(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := r.store.TimerOf(ctx, KindReport, ""); ok {
		t.Error("the timer stayed")
	}
}

// A dry run leaves the timer; a hold on the account's usage asks the model for
// nothing, and the report says so; what went wrong stays out of the issue.
func TestReportUnderADryRunAndAHold(t *testing.T) {
	r, rep, pub, clock := reportRig(t)
	runner := r.d.Report
	*clock = clock.Add(firstReportDelay)
	r.d.Report = nil
	r.d.DryRun = true
	r.round(t)
	r.d.DryRun = false
	if _, ok, _ := r.store.TimerOf(ctx, KindReport, ""); !ok {
		t.Fatal("a dry run dropped the timer")
	}
	r.d.Report = runner
	if err := r.d.report(ctx, true); err != nil {
		t.Fatal(err)
	}
	<-pub.done
	if rep.tasks != 0 || !strings.Contains(pub.bodies[0], "usage is held") {
		t.Errorf("reporter %+v, body %q", rep, pub.bodies[0])
	}
	rep.err = errors.New("/Users/me/secret failed")
	if err := r.d.report(ctx, false); err != nil {
		t.Fatal(err)
	}
	<-pub.done
	if b := pub.bodies[1]; strings.Contains(b, "/Users/me") || !strings.Contains(b, "gave no answer") {
		t.Errorf("body %q", b)
	}
}
