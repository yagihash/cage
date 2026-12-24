package quota

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The lines as claude wrote them (cage's developers' streams, 2026-12),
// without the written_at claude puts on them now (at).
const (
	allowed7d = `{"type":"rate_limit_event","rate_limit_info":{"status":"allowed","resetsAt":1797224400,"rateLimitType":"seven_day","overageStatus":"allowed","isUsingOverage":false,"unifiedWindows":{"seven_day":{"utilization":0.46,"resetsAt":1797224400,"status":"allowed"}}}}`
	warned7d  = `{"type":"rate_limit_event","rate_limit_info":{"status":"allowed_warning","resetsAt":1797224400,"rateLimitType":"seven_day","utilization":0.98,"surpassedThreshold":0.75,"unifiedWindows":{"seven_day":{"utilization":0.98,"resetsAt":1797224400,"status":"allowed_warning","surpassedThreshold":0.75}}}}`
	five5h    = `{"type":"rate_limit_event","rate_limit_info":{"status":"allowed_warning","resetsAt":1797000000,"rateLimitType":"five_hour","utilization":0.96}}`
	rejected  = `{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","resetsAt":1797000000,"rateLimitType":"seven_day_opus"}}`
)

func write(t *testing.T, dir, name string, mod time.Time, lines ...string) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, mod, mod); err != nil {
		t.Fatal(err)
	}
}

// Of each window, the last report in the streams stands; a line being
// written is skipped.
func TestScanKeepsTheLastReportOfEachWindow(t *testing.T) {
	dir := t.TempDir()
	now := reset5h.Add(-time.Hour)
	write(t, dir, "a.jsonl", now.Add(-2*time.Minute), allowed7d, `{"type":"assistant"}`, warned7d, `{"type":"rate_limit_ev`)
	write(t, dir, "b.jsonl", now.Add(-time.Minute), five5h)
	var s State
	if err := s.Scan(dir, now); err != nil {
		t.Fatal(err)
	}
	if w := s.Windows[SevenDay]; w.Utilization != 0.98 || !w.ResetsAt.Equal(reset7d) || w.Status != "allowed_warning" {
		t.Errorf("seven_day = %+v", w)
	}
	if w := s.Windows[FiveHour]; w.Utilization != 0.96 || !w.ResetsAt.Equal(reset5h) {
		t.Errorf("five_hour = %+v", w)
	}
	if !s.Scanned.Equal(now) {
		t.Errorf("scanned = %v", s.Scanned)
	}
}

// A stream written before the last scan is not read again.
func TestScanReadsOnlyWhatIsNew(t *testing.T) {
	dir := t.TempDir()
	now := reset5h.Add(-time.Hour)
	write(t, dir, "old.jsonl", now.Add(-time.Hour), warned7d)
	s := State{Scanned: now.Add(-time.Minute)}
	write(t, dir, "new.jsonl", now, allowed7d)
	if err := s.Scan(dir, now); err != nil {
		t.Fatal(err)
	}
	if w := s.Windows[SevenDay]; w.Utilization != 0.46 {
		t.Errorf("seven_day = %+v; the old stream is read again", w)
	}
}

// A report from a stream older than the one kept does not replace it.
func TestScanKeepsANewerReportOverAnOlderStream(t *testing.T) {
	dir := t.TempDir()
	now := reset5h.Add(-time.Hour)
	s := State{Windows: map[string]Window{SevenDay: {Utilization: 0.99, ResetsAt: reset7d, Seen: now}}}
	write(t, dir, "older.jsonl", now.Add(-time.Minute), allowed7d)
	if err := s.Scan(dir, now); err != nil {
		t.Fatal(err)
	}
	if w := s.Windows[SevenDay]; w.Utilization != 0.99 {
		t.Errorf("seven_day = %+v", w)
	}
}

// An event with no windows is about the window it names: used up, it
// holds until that window resets.
func TestRejectedWithoutWindows(t *testing.T) {
	dir := t.TempDir()
	now := reset5h.Add(-time.Hour)
	write(t, dir, "a.jsonl", now, rejected)
	var s State
	if err := s.Scan(dir, now); err != nil {
		t.Fatal(err)
	}
	s.Decide(DefaultLimits, now)
	h, ok := s.Held(now)
	if !ok || h.Window != "seven_day_opus" || h.Limit != 0 {
		t.Fatalf("held = %+v %v", h, ok)
	}
	if !strings.Contains(h.String(), "seven_day_opus window is used up") {
		t.Errorf("String = %q", h.String())
	}
	if _, ok := s.Held(reset5h); ok {
		t.Error("held at its reset")
	}
}

// at is a rate_limit_event of the 7d window at share u, written at t.
func at(u string, t time.Time) string {
	return `{"type":"rate_limit_event","rate_limit_info":{"status":"allowed","resetsAt":1797224400,"rateLimitType":"seven_day","unifiedWindows":{"seven_day":{"utilization":` + u + `,"resetsAt":1797224400,"status":"allowed"}}},"written_at":"` + t.UTC().Format(time.RFC3339Nano) + `"}`
}

// Two developers run at once: A's stream is written last, but its report
// of the window was written before B's. The report written last stands,
// whatever order the streams are read in.
func TestScanKeepsTheReportWrittenLast(t *testing.T) {
	dir := t.TempDir()
	now := reset5h.Add(-time.Hour)
	write(t, dir, "b.jsonl", now.Add(-5*time.Minute), at("0.98", now.Add(-6*time.Minute)))
	write(t, dir, "a.jsonl", now, at("0.46", now.Add(-20*time.Minute)), `{"type":"assistant","timestamp":"`+now.UTC().Format(time.RFC3339Nano)+`"}`)
	var s State
	if err := s.Scan(dir, now); err != nil {
		t.Fatal(err)
	}
	if w := s.Windows[SevenDay]; w.Utilization != 0.98 {
		t.Errorf("seven_day = %+v, want the report written last", w)
	}
}

// The user resets the window: claude says it is used less, with the same
// reset time. The newer, lower report stands, and nothing holds.
func TestAResetWindowGoesDown(t *testing.T) {
	dir := t.TempDir()
	now := reset5h.Add(-time.Hour)
	s := State{Windows: map[string]Window{SevenDay: {Utilization: 0.98, ResetsAt: reset7d, Status: "allowed_warning", Seen: now.Add(-time.Hour), Timed: true}}}
	s.Decide(DefaultLimits, now)
	if s.Hold == nil {
		t.Fatal("not held before the reset")
	}
	write(t, dir, "a.jsonl", now, at("0", now.Add(-time.Minute)))
	if err := s.Scan(dir, now); err != nil {
		t.Fatal(err)
	}
	s.Decide(DefaultLimits, now)
	if w := s.Windows[SevenDay]; w.Utilization != 0 || s.Hold != nil {
		t.Errorf("after the reset, seven_day = %+v, hold %+v", w, s.Hold)
	}
}

// cage before the times were read kept the time of a stream's file with
// each report: such a File is read as empty, and the streams again, so the
// reset report written before the stream's end stands.
func TestAnOlderFileIsReadAgain(t *testing.T) {
	dir := t.TempDir()
	now := reset5h.Add(-time.Hour)
	os.WriteFile(filepath.Join(dir, File), []byte(`{"scanned":"`+now.Add(-time.Minute).Format(time.RFC3339)+`","windows":{"seven_day":{"utilization":0.98,"resets_at":"`+reset7d.Format(time.RFC3339)+`","status":"allowed_warning","seen":"`+now.Format(time.RFC3339)+`"}}}`), 0o600)
	s, err := Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	write(t, dir, "a.jsonl", now, at("0.98", now.Add(-time.Hour)), at("0", now.Add(-30*time.Minute)), `{"type":"user","timestamp":"`+now.UTC().Format(time.RFC3339Nano)+`"}`)
	if err := s.Scan(dir, now); err != nil {
		t.Fatal(err)
	}
	if w := s.Windows[SevenDay]; w.Utilization != 0 {
		t.Errorf("seven_day = %+v, want the reset report", w)
	}
	if err := Write(dir, s); err != nil {
		t.Fatal(err)
	}
	if s2, _ := Read(dir); s2.Windows[SevenDay].Utilization != 0 || !s2.Scanned.Equal(s.Scanned) {
		t.Errorf("not kept: %+v", s2)
	}
}

// A written_at in a form cage does not read loses only the time: the report
// still counts, with the time of the line before it.
func TestAnOddWrittenAtKeepsTheReport(t *testing.T) {
	dir := t.TempDir()
	now := reset5h.Add(-time.Hour)
	odd := strings.Replace(at("0.99", now), `"written_at":"`, `"written_at":"x`, 1)
	write(t, dir, "a.jsonl", now, `{"type":"user","timestamp":"`+now.Add(-time.Minute).UTC().Format(time.RFC3339Nano)+`"}`, odd)
	var s State
	if err := s.Scan(dir, now); err != nil {
		t.Fatal(err)
	}
	if w := s.Windows[SevenDay]; w.Utilization != 0.99 || !w.Timed || !w.Seen.Equal(now.Add(-time.Minute)) {
		t.Errorf("seven_day = %+v", w)
	}
}

// A time in a line's content is not the line's: only the top-level one
// counts.
func TestATimeInTheContentIsNotTheLines(t *testing.T) {
	dir := t.TempDir()
	now := reset5h.Add(-time.Hour)
	write(t, dir, "a.jsonl", now, `{"type":"user","tool_use_result":{"timestamp":"2025-01-01T00:00:00Z"},"timestamp":"`+now.Add(-time.Minute).UTC().Format(time.RFC3339Nano)+`"}`, allowed7d)
	var s State
	if err := s.Scan(dir, now); err != nil {
		t.Fatal(err)
	}
	if w := s.Windows[SevenDay]; !w.Seen.Equal(now.Add(-time.Minute)) {
		t.Errorf("seven_day seen %v, want the line's own time", w.Seen)
	}
}

// Without a time of their own, reports go by the window: an older claude's
// stream still being written (its file time is now) does not undo a newer,
// used-up window.
func TestAnUntimedReportGoesByTheWindow(t *testing.T) {
	dir := t.TempDir()
	now := reset5h.Add(-time.Hour)
	write(t, dir, "old.jsonl", now, allowed7d)
	write(t, dir, "new.jsonl", now.Add(-2*time.Minute), warned7d)
	var s State
	if err := s.Scan(dir, now); err != nil {
		t.Fatal(err)
	}
	if w := s.Windows[SevenDay]; w.Utilization != 0.98 {
		t.Errorf("seven_day = %+v, want the higher report", w)
	}
}

// A report from an older claude has no time of its own: it takes the time
// of the line before it, and without one, the stream's.
func TestAReportWithoutATimeTakesTheLineBefore(t *testing.T) {
	dir := t.TempDir()
	now := reset5h.Add(-time.Hour)
	before := now.Add(-30 * time.Minute)
	write(t, dir, "a.jsonl", now, `{"type":"user","timestamp":"`+before.UTC().Format(time.RFC3339Nano)+`"}`, allowed7d)
	write(t, dir, "b.jsonl", now.Add(-10*time.Minute), warned7d)
	var s State
	if err := s.Scan(dir, now); err != nil {
		t.Fatal(err)
	}
	if w := s.Windows[SevenDay]; w.Utilization != 0.98 || !w.Seen.Equal(now.Add(-10*time.Minute)) {
		t.Errorf("seven_day = %+v: a's report (the line before: 30m ago) is older than b's (the stream: 10m ago)", w)
	}
}

// A stream that cannot be read is skipped: the others are still read, and
// the scan moves on.
func TestScanSkipsAStreamItCannotRead(t *testing.T) {
	dir := t.TempDir()
	now := reset5h.Add(-time.Hour)
	if err := os.Mkdir(filepath.Join(dir, "bad.jsonl"), 0o700); err != nil {
		t.Fatal(err)
	}
	write(t, dir, "good.jsonl", now, warned7d)
	var s State
	if err := s.Scan(dir, now); err == nil {
		t.Error("no error for the stream that cannot be read")
	}
	if w := s.Windows[SevenDay]; w.Utilization != 0.98 || !s.Scanned.Equal(now) {
		t.Errorf("seven_day = %+v, scanned %v", w, s.Scanned)
	}
}

// A used-up window in unifiedWindows holds without a share.
func TestRejectedInTheWindowsWithoutAShare(t *testing.T) {
	dir := t.TempDir()
	now := reset5h.Add(-time.Hour)
	write(t, dir, "a.jsonl", now, `{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","rateLimitType":"seven_day","resetsAt":1797224400,"unifiedWindows":{"seven_day":{"resetsAt":1797224400,"status":"rejected"}}}}`)
	var s State
	if err := s.Scan(dir, now); err != nil {
		t.Fatal(err)
	}
	s.Decide(DefaultLimits, now)
	if h, ok := s.Held(now); !ok || h.Window != SevenDay || h.Limit != 0 {
		t.Errorf("held = %+v %v", h, ok)
	}
}

// report is a rate_limit_event of the window, written at t.
func report(window, status, u string, resets int64, t time.Time) string {
	return fmt.Sprintf(`{"type":"rate_limit_event","rate_limit_info":{"unifiedWindows":{%q:{"utilization":%s,"resetsAt":%d,"status":%q}}},"written_at":%q}`,
		window, u, resets, status, t.UTC().Format(time.RFC3339Nano))
}

// A report from the future (the clock ran ahead), or of a window that would
// reset later than it can, is left out: it neither holds the agents nor
// hides the true report, and what is kept can be written.
func TestAReportThatCannotBeTrueIsLeftOut(t *testing.T) {
	now := reset5h.Add(-time.Hour)
	ahead := time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC)
	truth := report(SevenDay, "allowed_warning", "0.99", reset7d.Unix(), now.Add(-time.Minute))
	for name, c := range map[string]struct {
		lines []string
		held  string // the window that holds; "" for none
	}{
		"rejected, from the future":       {[]string{report(SevenDay, "rejected", "1", ahead.Unix(), ahead)}, ""},
		"allowed, from the future":        {[]string{truth, report(SevenDay, "allowed", "0.1", reset7d.Unix(), ahead)}, SevenDay},
		"resets too late":                 {[]string{report(FiveHour, "rejected", "1", now.Add(7*time.Hour).Unix(), now)}, ""},
		"an unknown one resets too late":  {[]string{report("other", "rejected", "1", now.Add(40*24*time.Hour).Unix(), now)}, ""},
		"resets past any year":            {[]string{report(SevenDay, "rejected", "1", 1<<60, now)}, ""},
		"resets past what a time holds":   {[]string{report(SevenDay, "rejected", "1", math.MaxInt64, now)}, ""},
		"resets before there was a time":  {[]string{report(SevenDay, "rejected", "1", math.MinInt64, now)}, ""},
		"the same, of the event's window": {[]string{`{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","rateLimitType":"seven_day","resetsAt":9223372036854775807}}`}, ""},
		"a whole window":                  {[]string{report(FiveHour, "rejected", "1", now.Add(5*time.Hour).Unix(), now)}, FiveHour},
		"a month's window":                {[]string{report("other", "rejected", "1", now.Add(30*24*time.Hour).Unix(), now)}, "other"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			write(t, dir, "a.jsonl", now, c.lines...)
			var s State
			if err := s.Scan(dir, now); err != nil {
				t.Fatal(err)
			}
			s.Decide(DefaultLimits, now)
			if h, _ := s.Held(now); h.Window != c.held {
				t.Errorf("held by %q, want %q (%+v)", h.Window, c.held, s.Windows)
			}
			if err := Write(dir, s); err != nil {
				t.Errorf("cannot be kept: %v", err)
			}
		})
	}
}

// One kept before (by an older cage, or while the clock ran ahead) goes, and
// the streams are read again for the true one.
func TestAKeptReportThatCannotBeTrueGoes(t *testing.T) {
	dir := t.TempDir()
	now := reset5h.Add(-time.Hour)
	ahead := time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC)
	write(t, dir, "a.jsonl", now.Add(-time.Hour), report(SevenDay, "allowed_warning", "0.99", reset7d.Unix(), now.Add(-time.Hour)))
	for name, s := range map[string]State{
		"written later": {Scanned: now.Add(-time.Minute), Windows: map[string]Window{SevenDay: {Utilization: 0.1, ResetsAt: reset7d, Seen: ahead, Timed: true}}},
		"scanned later": {Scanned: ahead},
	} {
		if err := s.Scan(dir, now); err != nil {
			t.Fatal(err)
		}
		if w := s.Windows[SevenDay]; w.Utilization != 0.99 || !s.Scanned.Equal(now) {
			t.Errorf("%s: seven_day = %+v, scanned %v", name, w, s.Scanned)
		}
	}
}
