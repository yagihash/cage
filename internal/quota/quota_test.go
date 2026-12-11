package quota

import (
	"strings"
	"testing"
	"time"
)

var reset7d, reset5h = time.Unix(1797224400, 0), time.Unix(1797000000, 0)

func TestDecide(t *testing.T) {
	now := reset5h.Add(-time.Hour)
	for _, c := range []struct {
		name    string
		windows map[string]Window
		want    *Hold
	}{
		{"below", map[string]Window{SevenDay: {Utilization: 0.97, ResetsAt: reset7d}, FiveHour: {Utilization: 0.94, ResetsAt: reset5h}}, nil},
		{"7d at its limit", map[string]Window{SevenDay: {Utilization: 0.98, ResetsAt: reset7d}}, &Hold{Window: SevenDay, Utilization: 0.98, Limit: 98, Until: reset7d}},
		{"5h at its limit", map[string]Window{FiveHour: {Utilization: 0.95, ResetsAt: reset5h}}, &Hold{Window: FiveHour, Utilization: 0.95, Limit: 95, Until: reset5h}},
		{"both: the longer", map[string]Window{FiveHour: {Utilization: 1, ResetsAt: reset5h}, SevenDay: {Utilization: 0.99, ResetsAt: reset7d}}, &Hold{Window: SevenDay, Utilization: 0.99, Limit: 98, Until: reset7d}},
		{"reset since", map[string]Window{FiveHour: {Utilization: 1, ResetsAt: now}}, nil},
		{"unknown window used up", map[string]Window{"seven_day_opus": {Status: "rejected", ResetsAt: reset5h}}, &Hold{Window: "seven_day_opus", Until: reset5h}},
		{"unknown window high", map[string]Window{"seven_day_opus": {Utilization: 0.99, ResetsAt: reset5h}}, nil},
	} {
		s := State{Windows: c.windows}
		s.Decide(DefaultLimits, now)
		switch {
		case c.want == nil && s.Hold != nil:
			t.Errorf("%s: hold %+v, want none", c.name, *s.Hold)
		case c.want != nil && (s.Hold == nil || *s.Hold != *c.want):
			t.Errorf("%s: hold %+v, want %+v", c.name, s.Hold, *c.want)
		}
	}
}

func TestWriteRead(t *testing.T) {
	dir := t.TempDir()
	if s, err := Read(dir); err != nil || s.Hold != nil {
		t.Fatalf("no file: %+v %v", s, err)
	}
	now := reset5h.Add(-time.Hour)
	s := State{Scanned: now, Windows: map[string]Window{SevenDay: {Utilization: 0.99, ResetsAt: reset7d}}}
	s.Decide(DefaultLimits, now)
	if err := Write(dir, s); err != nil {
		t.Fatal(err)
	}
	got, err := Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	if line := got.Line(now); !strings.HasPrefix(line, "usage: cage holds every agent: the 7d window is at 99% (cage holds at 98%) until ") {
		t.Errorf("line = %q", line)
	}
	if got.Line(reset7d) != "" {
		t.Error("a line after the reset")
	}
}

func TestLimits(t *testing.T) {
	if err := (Limits{FiveHour: 95, SevenDay: 100}).Check(); err != nil {
		t.Error(err)
	}
	if err := (Limits{FiveHour: 0}).Check(); err == nil {
		t.Error("0 is taken")
	}
	if err := (Limits{"seven_day_opus": 90}).Check(); err == nil {
		t.Error("an unknown window is taken")
	}
	if got := (Limits{SevenDay: 90}).Or(DefaultLimits); got[SevenDay] != 90 || got[FiveHour] != 95 {
		t.Errorf("Or = %v", got)
	}
}

// Two developers run at once: A's stream is written last, but its report of
// the window is older (lower). The higher report of the same window stands,
// whatever order the streams are read in.
// A stream that cannot be read is skipped: the others are still read, and
// the scan moves on.
// A used-up window in unifiedWindows holds without a share.
// A share exactly at the limit holds, whatever the float rounding.
func TestAShareAtTheLimitHolds(t *testing.T) {
	now := reset5h.Add(-time.Hour)
	for _, p := range []int{29, 57, 58, 95, 98} {
		s := State{Windows: map[string]Window{SevenDay: {Utilization: float64(p) / 100, ResetsAt: reset7d}}}
		s.Decide(Limits{SevenDay: p}, now)
		if s.Hold == nil {
			t.Errorf("%d%% at a limit of %d%% does not hold", p, p)
		}
	}
}
