package dispatch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/yagihash/cage/internal/github"
	"github.com/yagihash/cage/internal/state"
)

// KindReport is the timer of the progress report: it repeats, and each time
// it is due the report is made and written.
const KindReport = "report"

// firstReportDelay is how long after it starts that the dispatcher makes
// its first report, when it has no timer of the report yet.
const firstReportDelay = time.Minute

// markFile keeps, in the state directory, when the last report was
// written: the report tells what merged since. A file, not a column of the
// store, so that it is no change of the store's form.
const markFile = "report-mark"

// Publisher writes the report where the user reads it.
type Publisher interface {
	Publish(ctx context.Context, title, body string) (github.Issue, error)
}

// ReportRunner is the dispatcher's progress report: what judges, what
// writes, and the settings.
type ReportRunner struct {
	Reporter  Reporter
	Publisher Publisher
	// Goals is the goals.md the report judges against; with none, the
	// report has no judgment.
	Goals string
	// Title is the title of the issue, which names it.
	Title string
	// Repo is the repository the tasks are for, which pull request numbers
	// are in.
	Repo string
	// Every is how often a report is made.
	Every time.Duration
	// Dir is the state directory, where the mark is kept.
	Dir     string
	running chan struct{} // holds one token while a report is made
	wg      sync.WaitGroup
}

// NewReport gives the dispatcher a report.
func NewReport(r *ReportRunner) *ReportRunner {
	r.running = make(chan struct{}, 1)
	return r
}

// WaitReports waits for the report the dispatcher started, if any.
func (d *Dispatcher) WaitReports() {
	if d.Report != nil {
		d.Report.wg.Wait()
	}
}

// ArmReport sets the report's timer from the settings: it is made when
// there is none or its interval changed, and dropped when the report is
// off. A timer that is set keeps its time, so that a restart does not
// move the next report.
func (d *Dispatcher) ArmReport(ctx context.Context) error {
	if d.DryRun {
		return nil
	}
	r := d.Report
	if r == nil || r.Every <= 0 {
		return d.Store.DropTimers(ctx, "", KindReport)
	}
	tm, ok, err := d.Store.TimerOf(ctx, KindReport, "")
	if err != nil {
		return err
	}
	if ok && tm.Every == r.Every && !tm.Due.IsZero() {
		return nil
	}
	due := d.now().Add(firstReportDelay)
	if ok && !tm.Due.IsZero() {
		// A shorter interval is not kept waiting for the old time.
		due = tm.Due
		if soon := d.now().Add(r.Every); soon.Before(due) {
			due = soon
		}
	}
	_, err = d.Store.SetTimer(ctx, state.Timer{Kind: KindReport, Due: due, Every: r.Every})
	return err
}

// fireReport starts the report in the background: the model's judgment
// takes minutes, and the round does not wait for it. The timer moves on at
// once, so a report that fails is made again at the next time, not in a
// loop.
func (d *Dispatcher) fireReport(ctx context.Context, tm state.Timer) error {
	if d.DryRun {
		// A dry run changes nothing, the timer least of all.
		d.Log.Info("would make the progress report")
		return nil
	}
	r := d.Report
	if r == nil {
		return d.Store.DropTimers(ctx, "", KindReport)
	}
	if err := d.Store.FinishTimer(ctx, tm.ID, d.now()); err != nil {
		return err
	}
	select {
	case r.running <- struct{}{}:
	default:
		return nil // one is made
	}
	r.wg.Add(1)
	held := d.usageHeld
	go func() {
		defer r.wg.Done()
		defer func() { <-r.running }()
		if err := d.report(ctx, held); err != nil && ctx.Err() == nil {
			d.Log.Warn("the progress report was not written; it is made again at the next time", "err", err)
		}
	}()
	return nil
}

// report makes the report and writes it. A judgment that is missing does
// not stop it: the rest is still what the user wants to read.
func (d *Dispatcher) report(ctx context.Context, held bool) error {
	r := d.Report
	tasks, err := d.Store.List(ctx)
	if err != nil {
		return err
	}
	in := ReportInput{Title: r.Title, Repo: r.Repo, Now: d.now(), Every: r.Every, Tasks: tasks, Since: readMark(r.Dir)}
	goals, err := os.ReadFile(r.Goals)
	switch {
	case r.Goals == "" || errors.Is(err, os.ErrNotExist):
		in.Failed = "there is no goals.md"
	case err != nil:
		return err
	case held:
		// The hold spares the account's usage: no model run is started.
		in.Failed = "the Claude account's usage is held, so no judgment was asked for"
	default:
		d.Log.Info("making the progress report")
		a, err := r.Reporter.Report(ctx, string(goals), tasks)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			// The issue may be public: what went wrong (paths, git's
			// words) is for the log, not for it.
			in.Failed = "the model's run gave no answer; cage's log has why"
			if errors.Is(err, ErrPlannerRuns) {
				in.Failed = "the planner was running"
			}
			d.Log.Warn("the report has no judgment of the goals", "err", err)
		} else {
			in.Analysis = &a
		}
	}
	body := RenderReport(in)
	if rs := []rune(body); len(rs) > github.MaxIssueBody {
		// Past what GitHub keeps of an issue: the lists are capped, so this
		// is the last resort, and cuts the end.
		body = string(rs[:github.MaxIssueBody-100]) + "\n\n… (cut: too long for an issue)"
	}
	issue, err := r.Publisher.Publish(ctx, r.Title, body)
	var pin *github.PinError
	if errors.As(err, &pin) {
		d.Log.Warn("the report issue is not pinned: pin it by hand once, or give the token the right to", "issue", issue.URL, "err", pin)
	} else if err != nil {
		return err
	}
	d.Log.Info("the progress report is written", "issue", issue.URL)
	return writeMark(r.Dir, in.Now)
}

func readMark(dir string) time.Time {
	if dir == "" {
		return time.Time{}
	}
	b, err := os.ReadFile(filepath.Join(dir, markFile))
	if err != nil {
		return time.Time{}
	}
	t, _ := time.Parse(time.RFC3339, string(b))
	return t
}

func writeMark(dir string, t time.Time) error {
	if dir == "" {
		return nil
	}
	if err := os.WriteFile(filepath.Join(dir, markFile), []byte(t.UTC().Format(time.RFC3339)), 0o600); err != nil {
		return fmt.Errorf("keep when the report was written: %w", err)
	}
	return nil
}
