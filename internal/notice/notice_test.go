package notice

import (
	"os"
	"path/filepath"
	"strings"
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
