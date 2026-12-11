package quota

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The lines as claude writes them (cage's developers' streams, 2026-12).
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

func TestScanKeepsTheHigherReportOfOneWindowWhateverTheOrder(t *testing.T) {
	dir := t.TempDir()
	now := reset5h.Add(-time.Hour)
	write(t, dir, "b.jsonl", now.Add(-5*time.Minute), warned7d)      // 0.98, ended
	write(t, dir, "a.jsonl", now, allowed7d, `{"type":"assistant"}`) // 0.46, still writing
	var s State
	if err := s.Scan(dir, now); err != nil {
		t.Fatal(err)
	}
	if w := s.Windows[SevenDay]; w.Utilization != 0.98 {
		t.Errorf("seven_day = %+v, want the higher report", w)
	}
	// A new window (a later reset) replaces the old one, however low.
	later := strings.ReplaceAll(allowed7d, "1797224400", "1797829200")
	write(t, dir, "c.jsonl", now.Add(time.Minute), later)
	if err := s.Scan(dir, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if w := s.Windows[SevenDay]; w.Utilization != 0.46 || w.ResetsAt.Unix() != 1797829200 {
		t.Errorf("after the reset, seven_day = %+v", w)
	}
}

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
