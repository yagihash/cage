package quota

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var (
	now0    = time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	resets0 = now0.Add(48 * time.Hour)
)

func stamped(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

// initAt is the init event of a run that starts at t on model.
func initAt(model string, t time.Time) string {
	return `{"type":"system","subtype":"init","model":"` + model + `","written_at":"` + stamped(t) + `"}`
}

// usageAt is a rate_limit_event written at t: the 7d window at 6%, and what
// more says besides.
func usageAt(t time.Time, windows, scopes string) string {
	if windows != "" {
		windows = "," + windows
	}
	if scopes != "" {
		scopes = `,"usageScopes":` + scopes
	}
	return fmt.Sprintf(`{"type":"rate_limit_event","rate_limit_info":{"status":"allowed","resetsAt":%d,"rateLimitType":"seven_day","isUsingOverage":true,"unifiedWindows":{"seven_day":{"utilization":0.06,"resetsAt":%[1]d,"status":"allowed"}%s}%s},"written_at":"%s"}`,
		resets0.Unix(), windows, scopes, stamped(t))
}

func claimed(id string, atLimit bool, resets time.Time) string {
	return fmt.Sprintf(`{"claimed":{"usage_scope":"%s","utilization":1,"resets_at":%d,"at_limit":%v},"others":{}}`, id, resets.Unix(), atLimit)
}

func others(id string, atLimit bool) string {
	return fmt.Sprintf(`{"others":{"%s":{"utilization":0.02,"resets_at":%d,"at_limit":%v}}}`, id, resets0.Unix(), atLimit)
}

func ownWindow(status string, resets time.Time) string {
	return fmt.Sprintf(`"seven_day_overage_included":{"utilization":1,"resetsAt":%d,"status":"%s"}`, resets.Unix(), status)
}

// extraRun writes the stream of a run on a model named with the extra place.
func extraRun(t *testing.T, dir, name, asked string, lines ...string) {
	t.Helper()
	if err := WriteRunModel(filepath.Join(dir, name), asked); err != nil {
		t.Fatal(err)
	}
	write(t, dir, name, now0, lines...)
}

func scan(t *testing.T, s *State, dir string, now time.Time) {
	t.Helper()
	if err := s.Scan(dir, now); err != nil {
		t.Fatal(err)
	}
	s.Decide(DefaultLimits, now)
}

// holds checks who is held: every agent, or the model fable alone.
func holds(t *testing.T, s State, now time.Time, all, model bool) {
	t.Helper()
	if h, ok := s.Held(now); ok != all {
		t.Errorf("every agent held: %v (%s), want %v", ok, h, all)
	}
	if h, ok := s.HeldModel("fable", now); ok != model {
		t.Errorf("fable held: %v (%+v), want %v", ok, h, model)
	}
}

// What a stream says holds the model alone, every agent, or none, by whose
// run it is and which limit is used up.
func TestWhoAUsedUpLimitHolds(t *testing.T) {
	at := now0.Add(-time.Minute)
	general := func(name, status string) string {
		return fmt.Sprintf(`{"type":"rate_limit_event","rate_limit_info":{"status":"%s","resetsAt":%d,"rateLimitType":"%s"},"written_at":"%s"}`, status, now0.Add(4*time.Hour).Unix(), name, stamped(at))
	}
	for name, c := range map[string]struct {
		line                 string
		extraAll, extraModel bool // from a run on fable, named with the extra place
		otherAll             bool // from any other run
	}{
		"nothing used up":              {line: usageAt(at, ownWindow("allowed", resets0), claimed("s1", false, resets0))},
		"no usageScopes":               {line: usageAt(at, "", "")},
		"claimed at its limit":         {line: usageAt(at, "", claimed("s1", true, resets0)), extraModel: true},
		"claimed without an id":        {line: usageAt(at, "", claimed("", true, resets0)), extraModel: true},
		"its window rejected":          {line: usageAt(at, ownWindow("rejected", resets0), ""), extraModel: true, otherAll: true},
		"both":                         {line: usageAt(at, ownWindow("rejected", resets0), claimed("s1", true, resets0)), extraModel: true, otherAll: true},
		"window alone, scope not":      {line: usageAt(at, ownWindow("rejected", resets0), claimed("s1", false, resets0)), extraModel: true, otherAll: true},
		"the event's window, no list":  {line: general("seven_day_opus", "rejected"), extraModel: true, otherAll: true},
		"5h rejected":                  {line: general(FiveHour, "rejected"), extraAll: true, otherAll: true},
		"7d rejected":                  {line: general(SevenDay, "rejected"), extraAll: true, otherAll: true},
		"another model's at its limit": {line: usageAt(at, "", others("s2", true))},
		// What does not read, or cannot be, holds nothing, and loses
		// nothing else.
		"scopes of another form":         {line: usageAt(at, ownWindow("rejected", resets0), `["x"]`), extraModel: true, otherAll: true},
		"claimed of another form":        {line: usageAt(at, "", `{"claimed":"s1","others":{}}`)},
		"claimed null":                   {line: usageAt(at, "", `{"claimed":null}`)},
		"others of another form":         {line: usageAt(at, "", strings.Replace(claimed("s1", true, resets0), `"others":{}`, `"others":{"s2":7}`, 1)), extraModel: true},
		"claimed without at_limit":       {line: usageAt(at, "", `{"claimed":{"usage_scope":"s1","utilization":1,"resets_at":1798700000}}`)},
		"claimed without a reset":        {line: usageAt(at, "", `{"claimed":{"usage_scope":"s1","at_limit":true}}`)},
		"claimed that resets too late":   {line: usageAt(at, "", claimed("s1", true, now0.Add(90*24*time.Hour)))},
		"claimed that has reset":         {line: usageAt(at, "", claimed("s1", true, now0.Add(-time.Second)))},
		"claimed, written in the future": {line: usageAt(now0.Add(time.Hour), "", claimed("s1", true, resets0))},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			extraRun(t, dir, "a.jsonl", "fable", initAt("claude-fable-5-2", at.Add(-time.Minute)), c.line)
			var s State
			scan(t, &s, dir, now0)
			holds(t, s, now0, c.extraAll, c.extraModel)

			dir = t.TempDir()
			write(t, dir, "a.jsonl", now0, initAt("claude-fable-5-2", at.Add(-time.Minute)), c.line)
			s = State{}
			scan(t, &s, dir, now0)
			holds(t, s, now0, c.otherAll, false)
		})
	}
}

// The hold is the model's by whatever name, not another's.
func TestAModelIsHeldByItsNames(t *testing.T) {
	dir := t.TempDir()
	extraRun(t, dir, "a.jsonl", "claude-fable-5-2", initAt("claude-fable-5-2-20261101", now0.Add(-time.Hour)), usageAt(now0, "", claimed("s1", true, resets0)))
	var s State
	scan(t, &s, dir, now0)
	for model, want := range map[string]bool{
		"fable": true, "Fable": true, "fable[1m]": true, "claude-fable-5-2": true, "claude-fable-5-2-20261101": true,
		"": false, "opus": false, "able": false, "claude-fable-5": false, "claude-opus-5-6": false,
	} {
		if h, ok := s.HeldModel(model, now0); ok != want || ok && !h.Until.Equal(resets0) {
			t.Errorf("%q: %v %+v, want %v", model, ok, h, want)
		}
	}
	// With no init event, the name it was asked by is all there is.
	dir = t.TempDir()
	extraRun(t, dir, "a.jsonl", "fable", usageAt(now0, "", claimed("s1", true, resets0)))
	s = State{}
	scan(t, &s, dir, now0)
	holds(t, s, now0, false, true)
	if _, ok := s.HeldModel("claude-fable-5-2", now0); ok {
		t.Error("the full name is held, which nothing said is fable")
	}
}

// What ends a model's hold: its reset, a later report of its own runs, and
// a run that started since and says, by the id, that the same limit has
// room. A run that started before may repeat what it was told before.
func TestWhatEndsAModelsHold(t *testing.T) {
	used := now0.Add(-time.Hour)
	for name, c := range map[string]struct {
		started time.Time
		line    string
		extra   bool
		held    bool
	}{
		"a later run, the same id":          {used.Add(time.Minute), usageAt(now0, "", others("s1", false)), false, false},
		"a later run, still at its limit":   {used.Add(time.Minute), usageAt(now0, "", others("s1", true)), false, true},
		"a later run, another id":           {used.Add(time.Minute), usageAt(now0, "", others("s2", false)), false, true},
		"a run from before":                 {used.Add(-time.Minute), usageAt(now0, "", others("s1", false)), false, true},
		"the model's own later report":      {used.Add(time.Minute), usageAt(now0, ownWindow("allowed", resets0), claimed("s1", false, resets0)), true, false},
		"its own earlier report, read last": {used.Add(-2 * time.Minute), usageAt(used.Add(-time.Minute), "", claimed("s1", false, resets0)), true, true},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			extraRun(t, dir, "m.jsonl", "fable", initAt("claude-fable-5-2", used.Add(-time.Hour)), usageAt(used, ownWindow("rejected", resets0), claimed("s1", true, resets0)))
			var s State
			scan(t, &s, dir, now0)
			holds(t, s, now0, false, true)
			for _, f := range []string{"a.jsonl", "z.jsonl"} { // read before and after it
				lines := []string{initAt("claude-x", c.started), c.line}
				if c.extra {
					extraRun(t, dir, f, "fable", lines...)
				} else {
					write(t, dir, f, now0, lines...)
				}
				one := State{}
				scan(t, &one, dir, now0)
				holds(t, one, now0, false, c.held)
				// And on top of what was kept.
				kept := s
				if err := Write(dir, kept); err != nil {
					t.Fatal(err)
				}
				kept, err := Read(dir)
				if err != nil {
					t.Fatal(err)
				}
				scan(t, &kept, dir, now0)
				holds(t, kept, now0, false, c.held)
				os.Remove(filepath.Join(dir, f))
			}
			holds(t, s, resets0, false, false)
			scan(t, &s, t.TempDir(), resets0)
			if len(s.Models) != 0 || len(s.Scopes) != 0 {
				t.Errorf("kept after the reset: %+v %+v", s.Models, s.Scopes)
			}
		})
	}
}

// The limit told twice, as a window and by its id, is one: the run's later
// word that it has room, by the id alone, ends both.
func TestARunsLaterReportEndsItsWindowToo(t *testing.T) {
	dir := t.TempDir()
	used := now0.Add(-time.Hour)
	lines := []string{initAt("claude-fable-5-2", used.Add(-time.Hour)), usageAt(used, ownWindow("rejected", resets0), claimed("s1", true, resets0))}
	extraRun(t, dir, "m.jsonl", "fable", lines...)
	var s State
	scan(t, &s, dir, now0)
	holds(t, s, now0, false, true)
	extraRun(t, dir, "m.jsonl", "fable", append(lines, usageAt(now0, "", claimed("s1", false, resets0)))...)
	scan(t, &s, dir, now0)
	holds(t, s, now0, false, false)
}

// A report with a time that cannot be, kept while the clock ran ahead, goes,
// and the streams are read again.
func TestAModelsReportFromTheFutureGoes(t *testing.T) {
	dir := t.TempDir()
	extraRun(t, dir, "m.jsonl", "fable", initAt("claude-fable-5-2", now0.Add(-time.Hour)), usageAt(now0.Add(-time.Hour), "", claimed("s1", true, resets0)))
	s := State{Scanned: now0.Add(time.Second), Models: map[string]ModelReport{
		"fable scope:s1": {Asked: "fable", Scope: "s1", Window: Window{Status: "allowed", ResetsAt: resets0, Seen: now0.Add(time.Hour), Timed: true}},
	}}
	scan(t, &s, dir, now0)
	holds(t, s, now0, false, true)
}

// A usage.json of a cage that did not know the models' limits is read, and
// the streams it had read are read again; what this cage writes keeps the
// form that one reads.
func TestUsageFileOfAnOlderCage(t *testing.T) {
	dir := t.TempDir()
	old := `{"form":1,"scanned":"` + stamped(now0.Add(time.Minute)) + `","windows":{"seven_day":{"utilization":0.99,"resets_at":"` + stamped(resets0) + `","status":"allowed_warning","seen":"` + stamped(now0) + `","timed":true},"seven_day_overage_included":{"utilization":1,"resets_at":"` + stamped(resets0) + `","status":"rejected","seen":"` + stamped(now0) + `","timed":true}}}`
	if err := os.WriteFile(filepath.Join(dir, File), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	extraRun(t, dir, "m.jsonl", "fable", initAt("claude-fable-5-2", now0.Add(-time.Hour)), usageAt(now0.Add(-time.Hour), "", claimed("s1", true, resets0)))
	s, err := Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	scan(t, &s, dir, now0)
	holds(t, s, now0, true, true)
	if len(s.Windows) != 1 {
		t.Errorf("the model's window is kept as every agent's: %+v", s.Windows)
	}
	if err := Write(dir, s); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, File))
	if err != nil || !strings.HasPrefix(string(b), `{"form":1,`) {
		t.Errorf("wrote %s %v", b, err)
	}
	again, err := Read(dir)
	if err != nil || !again.Scanned.Equal(now0) {
		t.Errorf("scanned %v %v", again.Scanned, err)
	}
	holds(t, again, now0, true, true)
}

// A limit that resets while the run it cut off comes to its end cut it off
// all the same; one that had reset before the run began did not.
func TestCutOffAcrossTheReset(t *testing.T) {
	dir := t.TempDir()
	reset := now0.Add(-5 * time.Second)
	extraRun(t, dir, "a.jsonl", "fable", initAt("claude-fable-5-2", now0.Add(-time.Hour)), usageAt(now0.Add(-10*time.Second), "", claimed("s1", true, reset)))
	for began, want := range map[time.Time]bool{now0.Add(-time.Hour): true, reset: false} {
		if h, room, ok, err := CutOff(filepath.Join(dir, "a.jsonl"), began, now0); err != nil || ok != want || room || want && !h.Until.Equal(reset) {
			t.Errorf("began %v: %+v room %v, %v, %v, want %v", began, h, room, ok, err, want)
		}
	}
}

// A window's later report without usageScopes keeps the limit's id, by which
// a run on another model ends the hold.
func TestAWindowKeepsItsLimitsID(t *testing.T) {
	dir := t.TempDir()
	at := now0.Add(-time.Hour)
	extraRun(t, dir, "a.jsonl", "fable", initAt("claude-fable-5-2", at.Add(-time.Minute)),
		usageAt(at, ownWindow("rejected", resets0), claimed("s1", true, resets0)),
		usageAt(at.Add(time.Second), ownWindow("rejected", resets0), ""))
	var s State
	scan(t, &s, dir, now0)
	holds(t, s, now0, false, true)
	write(t, dir, "b.jsonl", now0, initAt("claude-opus-5-6", now0.Add(-time.Minute)), usageAt(now0.Add(-time.Second), "", others("s1", false)))
	scan(t, &s, dir, now0)
	holds(t, s, now0, false, false)
}
