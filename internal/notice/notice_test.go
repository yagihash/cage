package notice

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func at(min int) time.Time { return time.Date(2026, 12, 13, 10, min, 0, 0, time.UTC) }

func TestAppendAndRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", File)
	for i, k := range []Kind{DesignQuestion, ReviewStuck, GoalsReached} {
		if err := Append(path, Notice{Time: at(i), Task: "t", Kind: k, Text: "x"}); err != nil {
			t.Fatal(err)
		}
	}
	all, err := Read(path, time.Time{})
	if err != nil || len(all) != 3 || all[0].Kind != DesignQuestion {
		t.Fatalf("Read = %v, %v", all, err)
	}
	if recent, _ := Read(path, at(1)); len(recent) != 2 {
		t.Errorf("since: %v", recent)
	}
	if none, err := Read(filepath.Join(t.TempDir(), "no"), time.Time{}); err != nil || none != nil {
		t.Errorf("missing file: %v %v", none, err)
	}
	// A line cut short is skipped.
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString("{\"time\":\n")
	f.Close()
	if all, _ := Read(path, time.Time{}); len(all) != 3 {
		t.Errorf("bad line: %v", all)
	}
}

func TestLineIsOneLine(t *testing.T) {
	l := Notice{Time: at(0), Task: "add-x", Kind: DesignQuestion, Text: "a\n\nb  c"}.Line()
	if strings.Contains(l, "\n") || !strings.HasSuffix(l, "design_question add-x: a b c") {
		t.Errorf("Line = %q", l)
	}
}

func TestRotates(t *testing.T) {
	path := filepath.Join(t.TempDir(), File)
	Append(path, Notice{Time: at(0), Task: "old", Kind: ReviewStuck, Text: "x"})
	for fi, _ := os.Stat(path); fi.Size() < MaxSize; fi, _ = os.Stat(path) {
		Append(path, Notice{Time: at(0), Task: "fill", Kind: ReviewStuck, Text: strings.Repeat("x", MaxText)})
	}
	Append(path, Notice{Time: at(1), Task: "new", Kind: ReviewStuck, Text: "y"})
	if _, err := os.Stat(path + ".1"); err != nil {
		t.Fatalf("not rotated: %v", err)
	}
	if fi, _ := os.Stat(path); fi.Size() > 1000 {
		t.Errorf("the new file is %d bytes", fi.Size())
	}
	all, _ := Read(path, time.Time{})
	if len(all) < 3 || all[0].Task != "old" || all[len(all)-1].Task != "new" {
		t.Errorf("Read after rotation: %d notices", len(all))
	}
}

func TestFollow(t *testing.T) {
	path := filepath.Join(t.TempDir(), File)
	Append(path, Notice{Time: at(0), Task: "before", Kind: ReviewStuck, Text: "old"})
	f := Follow(path, false)
	if got, _ := f.Next(); len(got) != 0 {
		t.Fatalf("an old notice came again: %v", got)
	}
	Append(path, Notice{Time: at(1), Task: "a", Kind: DesignQuestion, Text: "1"})
	Append(path, Notice{Time: at(2), Task: "b", Kind: DesignQuestion, Text: "2"})
	if got, _ := f.Next(); len(got) != 2 || got[1].Task != "b" {
		t.Fatalf("Next = %v", got)
	}
	// Half a line waits for the rest.
	h, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	h.WriteString(`{"time":"2026-12-13T10:03:00Z","task":"c",`)
	if got, _ := f.Next(); len(got) != 0 {
		t.Fatalf("half a line: %v", got)
	}
	h.WriteString(`"kind":"review_stuck","text":"3"}` + "\n")
	h.Close()
	if got, _ := f.Next(); len(got) != 1 || got[0].Task != "c" {
		t.Fatalf("rest of the line: %v", got)
	}
	// A rotation: what was written to the old file before it, then the new file is read from its start.
	Append(path, Notice{Time: at(3), Task: "late", Kind: ReviewStuck, Text: "3"})
	os.Rename(path, path+".1")
	Append(path, Notice{Time: at(4), Task: "d", Kind: GoalsReached, Text: "4"})
	if got, _ := f.Next(); len(got) != 2 || got[0].Task != "late" || got[1].Task != "d" {
		t.Fatalf("after rotation: %v", got)
	}
	if got, _ := Follow(path, true).Next(); len(got) != 1 {
		t.Errorf("from the start: %v", got)
	}
}

func TestLongTextIsCutAndFollowStartsAtALine(t *testing.T) {
	path := filepath.Join(t.TempDir(), File)
	Append(path, Notice{Time: at(0), Task: "t", Kind: DesignQuestion, Text: strings.Repeat("é", MaxText)})
	got, err := Read(path, time.Time{})
	if err != nil || len(got) != 1 || len(got[0].Text) > MaxText+10 {
		t.Fatalf("Read = %d notices, %v", len(got), err)
	}
	h, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	h.WriteString(`{"time":"2026-12-13T10:03:00Z","task":"half",`)
	f := Follow(path, false)
	h.WriteString(`"kind":"review_stuck","text":"x"}` + "\n")
	h.Close()
	if got, _ := f.Next(); len(got) != 1 || got[0].Task != "half" {
		t.Errorf("a line being written: %v", got)
	}
}

func TestCursorsTellSameInstantApart(t *testing.T) {
	path := filepath.Join(t.TempDir(), File)
	for _, task := range []string{"a", "b", "c"} {
		Append(path, Notice{Time: at(1), Task: task, Kind: ReviewStuck, Text: "x"})
	}
	Append(path, Notice{Time: at(2), Task: "d", Kind: ReviewStuck, Text: "x"})
	ns, _ := Read(path, time.Time{})
	all := Stamp(ns)
	if all[1].Cursor.N != 2 || all[3].Cursor.N != 1 {
		t.Fatalf("stamps = %v", all)
	}
	// After the second of three at one instant: the third, then the next instant's.
	got := After(all, all[1].Cursor)
	if len(got) != 2 || got[0].Task != "c" || got[1].Task != "d" {
		t.Errorf("After = %v", got)
	}
	if got := After(all, all[3].Cursor); len(got) != 0 {
		t.Errorf("after the last: %v", got)
	}
	if got := After(all, Cursor{}); len(got) != 4 {
		t.Errorf("after the zero cursor: %v", got)
	}
	// The cursor survives its text form, with nanoseconds.
	c := Cursor{Time: at(1).Add(123456789), N: 3}
	back, err := ParseCursor(c.String())
	if err != nil || !back.Time.Equal(c.Time) || back.N != 3 {
		t.Errorf("ParseCursor(%q) = %v, %v", c.String(), back, err)
	}
	for _, bad := range []string{"", "x", "2026-12-13T10:00:00Z", "2026-12-13T10:00:00Z_0", "nope_1"} {
		if _, err := ParseCursor(bad); err == nil {
			t.Errorf("ParseCursor(%q) did not fail", bad)
		}
	}
	if c, err := Last(path); err != nil || c != all[3].Cursor {
		t.Errorf("Last = %v, %v", c, err)
	}
	if c, err := Last(filepath.Join(t.TempDir(), "no")); err != nil || c != (Cursor{}) {
		t.Errorf("Last of a missing file = %v, %v", c, err)
	}
}

func TestCursorAcrossRotation(t *testing.T) {
	path := filepath.Join(t.TempDir(), File)
	Append(path, Notice{Time: at(1), Task: "a", Kind: ReviewStuck, Text: "x"})
	Append(path, Notice{Time: at(1), Task: "b", Kind: ReviewStuck, Text: "x"})
	ns, _ := Read(path, time.Time{})
	seen := Stamp(ns)[1].Cursor
	os.Rename(path, path+".1")
	Append(path, Notice{Time: at(2), Task: "c", Kind: ReviewStuck, Text: "x"})
	ns, _ = Read(path, time.Time{})
	if got := After(Stamp(ns), seen); len(got) != 1 || got[0].Task != "c" {
		t.Errorf("after a rotation: %v", got)
	}
	// The old file dropped: the cursor still orders by time.
	os.Remove(path + ".1")
	ns, _ = Read(path, time.Time{})
	if got := After(Stamp(ns), seen); len(got) != 1 || got[0].Task != "c" {
		t.Errorf("after the old file went: %v", got)
	}
}

// Write's times rise in file order, even when the clock goes back and when
// goroutines write at once: a reader that holds a cursor misses none.
func TestWriteTimesRise(t *testing.T) {
	path := filepath.Join(t.TempDir(), File)
	clock := []time.Time{at(5), at(3), at(7)}
	i := 0
	now := func() time.Time { i++; return clock[i-1] }
	for range clock {
		if err := Write(path, now, Notice{Task: "t", Kind: ReviewStuck, Text: "x"}); err != nil {
			t.Fatal(err)
		}
	}
	got, _ := Read(path, time.Time{})
	if len(got) != 3 || !got[1].Time.Equal(at(5)) || !got[2].Time.Equal(at(7)) {
		t.Fatalf("clock back: %v", got)
	}

	path = filepath.Join(t.TempDir(), File)
	var wg sync.WaitGroup
	for range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := Write(path, time.Now, Notice{Task: "t", Kind: ReviewStuck, Text: "x"}); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	got, _ = Read(path, time.Time{})
	if len(got) != 50 {
		t.Fatalf("got %d notices", len(got))
	}
	for k := 1; k < len(got); k++ {
		if got[k].Time.Before(got[k-1].Time) {
			t.Fatalf("notice %d at %v is before %v", k, got[k].Time, got[k-1].Time)
		}
	}
}

// WriteOnce writes a key once, across a rotation and across writers.
func TestWriteOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), File)
	n := Notice{Task: "t", Kind: UserReview, Text: "x", Key: "o/r#1@abc"}
	if wrote, err := WriteOnce(path, time.Now, n); err != nil || !wrote {
		t.Fatalf("first: %v %v", wrote, err)
	}
	if wrote, err := WriteOnce(path, time.Now, n); err != nil || wrote {
		t.Fatalf("again: %v %v", wrote, err)
	}
	other := n
	other.Key = "o/r#1@def"
	if wrote, _ := WriteOnce(path, time.Now, other); !wrote {
		t.Error("another head was not written")
	}
	os.Rename(path, path+".1")
	if wrote, _ := WriteOnce(path, time.Now, n); wrote {
		t.Error("written again after a rotation")
	}
	if _, err := WriteOnce(path, time.Now, Notice{Task: "t", Kind: UserReview}); err == nil {
		t.Error("no key was taken")
	}
	got, _ := Read(path, time.Time{})
	if len(got) != 2 || got[0].Key != n.Key {
		t.Errorf("Read = %v", got)
	}
}

// helperEnv makes the test binary, run again, a writer of its own.
const helperEnv = "CAGE_NOTICE_HELPER"

// TestHelperWriter is a writer in another process: it writes the notices
// its environment asks for, then exits.
func TestHelperWriter(t *testing.T) {
	path := os.Getenv(helperEnv)
	if path == "" {
		t.Skip("run by the tests below")
	}
	clock := time.Now
	if s := os.Getenv(helperEnv + "_AT"); s != "" {
		at, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}
		clock = func() time.Time { return at }
	}
	for range 20 {
		if err := Write(path, clock, Notice{Task: "child", Kind: UserReview, Text: "x"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := WriteOnce(path, clock, Notice{Task: "child", Kind: UserReview, Text: "once", Key: "k"}); err != nil {
		t.Fatal(err)
	}
}

func writer(t *testing.T, path, at string) *exec.Cmd {
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperWriter$")
	cmd.Env = append(os.Environ(), helperEnv+"="+path, helperEnv+"_AT="+at)
	return cmd
}

// Times rise in file order across processes: one whose clock is behind
// takes the last notice's time, and writers at once take turns; a key is
// written once whichever process gets there first.
func TestWriteTimesRiseAcrossProcesses(t *testing.T) {
	path := filepath.Join(t.TempDir(), File)
	if err := Write(path, func() time.Time { return at(5) }, Notice{Task: "t", Kind: ReviewStuck, Text: "x"}); err != nil {
		t.Fatal(err)
	}
	if out, err := writer(t, path, at(3).Format(time.RFC3339)).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	got, _ := Read(path, time.Time{})
	if len(got) != 22 || !got[21].Time.Equal(at(5)) {
		t.Fatalf("a clock behind: %d notices, last at %v", len(got), got[len(got)-1].Time)
	}

	path = filepath.Join(t.TempDir(), File)
	var cmds []*exec.Cmd
	for range 4 {
		c := writer(t, path, "")
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		cmds = append(cmds, c)
	}
	for range 20 {
		if err := Write(path, time.Now, Notice{Task: "parent", Kind: ReviewStuck, Text: "x"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range cmds {
		if err := c.Wait(); err != nil {
			t.Fatal(err)
		}
	}
	got, _ = Read(path, time.Time{})
	if len(got) != 5*20+1 {
		t.Fatalf("got %d notices", len(got))
	}
	for k := 1; k < len(got); k++ {
		if got[k].Time.Before(got[k-1].Time) {
			t.Fatalf("notice %d at %v is before %v", k, got[k].Time, got[k-1].Time)
		}
	}
}

// The text of a notice is an agent's or a pull request's: no control
// character of it reaches the terminal, in the task's name either.
func TestLineHasNoControlCharacter(t *testing.T) {
	l := Notice{Time: at(0), Task: "t\x1b[2J", Kind: DesignQuestion, Text: "a\x1b]0;title\x07b\rc\x00d\u202ee"}.Line()
	for _, r := range l {
		if r < 0x20 || r == 0x7f || r == 0x1b || r == '\u202e' {
			t.Fatalf("Line = %q has %U", l, r)
		}
	}
	if !strings.HasSuffix(l, "design_question t?[2J: a?]0;title?b c?d?e") {
		t.Errorf("Line = %q", l)
	}
}

// A write that was cut short leaves a line with no end. The next notice is
// still read: it starts a line of its own.
func TestANoticeAfterACutLineIsRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), File)
	if err := Append(path, Notice{Time: at(0), Task: "t", Kind: DesignQuestion, Text: "first"}); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"time":"2026-12-13T10:01:00Z","task":"t","ki`); err != nil {
		t.Fatal(err)
	}
	f.Close()
	for i, text := range []string{"second", "third"} {
		if err := Append(path, Notice{Time: at(2 + i), Task: "t", Kind: ReviewStuck, Text: text}); err != nil {
			t.Fatal(err)
		}
	}
	all, err := Read(path, time.Time{})
	if err != nil || len(all) != 3 || all[1].Text != "second" || all[2].Text != "third" {
		t.Errorf("Read = %v, %v; want first, second and third", all, err)
	}
}
