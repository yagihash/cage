package source

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestParseRecord(t *testing.T) {
	r, ok := ParseRecord(`time=2026-12-05T14:59:44.214+09:00 level=WARN msg="cannot read the stack" component=gate repo=o/r pr=1 missing="[ci-ok has not passed \"x\"]" empty=""` + "\n")
	if !ok {
		t.Fatal("not parsed")
	}
	if r.Level != "WARN" || r.Msg != "cannot read the stack" || r.Component != "gate" || !r.Problem() {
		t.Errorf("record = %+v", r)
	}
	if r.Attr("pr") != "1" || r.Attr("missing") != `[ci-ok has not passed "x"]` || r.Attr("empty") != "" || r.Attr("nope") != "" {
		t.Errorf("attrs = %+v", r.Attrs)
	}
	if r.Time.Format("15:04:05") != "14:59:44" {
		t.Errorf("time = %v", r.Time)
	}
	// A quoted key, a space at the end, and a control character an agent
	// wrote.
	r, ok = ParseRecord(`time=2026-12-05T14:59:44Z level=ERROR msg="a\x1b[2Jb\tc" "my key"=v component=developer ` + "\n")
	if !ok || r.Msg != "a\uFFFD[2Jb c" || r.Attr("my key") != "v" || r.Component != "developer" {
		t.Errorf("record = %+v, %v", r, ok)
	}
	for _, bad := range []string{"", "free text from somewhere", `level=INFO msg=x`, `time=yesterday msg=x`, `time=2026-12-05T14:59:44Z msg="unended`} {
		if _, ok := ParseRecord(bad); ok {
			t.Errorf("%q parsed", bad)
		}
	}
}

func line(sec int, level, component, msg string, kv ...string) string {
	s := fmt.Sprintf("time=2026-12-05T10:00:%02dZ level=%s msg=%q component=%s", sec, level, msg, component)
	for i := 0; i+1 < len(kv); i += 2 {
		s += " " + kv[i] + "=" + kv[i+1]
	}
	return s + "\n"
}

func appendTo(t *testing.T, path, s string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(s); err != nil {
		t.Fatal(err)
	}
}

// The latest run is read from its start, also when the start is in a
// rotated file; an earlier run is not.
func TestLogStartsAtTheLatestRun(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "up.log")
	os.WriteFile(p+".2", []byte(line(1, "INFO", "up", "cage up started", "pid", "11")+line(2, "ERROR", "gate", "old error")), 0o600)
	os.WriteFile(p+".1", []byte(line(3, "INFO", "up", "cage up started", "version", "0.9.2", "pid", "22")+line(4, "WARN", "gate", "a warning")), 0o600)
	os.WriteFile(p, []byte(line(5, "INFO", "gate", "reported")+"not a record\n"), 0o600)
	l := &Log{Path: p, Keep: 5}
	defer l.Close()
	got, err := l.Read()
	if err != nil {
		t.Fatal(err)
	}
	if got.Up.PID != 22 || got.Up.Version != "0.9.2" || !got.Up.Stopped.IsZero() {
		t.Errorf("up = %+v", got.Up)
	}
	g := got.Parts["gate"]
	if g.Last.Msg != "reported" || g.LastProblem.Msg != "a warning" {
		t.Errorf("gate = %+v", g)
	}
	if len(got.Tail) != 3 {
		t.Errorf("tail = %d records", len(got.Tail))
	}
}

// Read takes what was written since, across a rotation, and keeps a line
// not ended yet for the next read.
func TestLogFollowsWritesAndRotation(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "up.log")
	l := &Log{Path: p, Keep: 5}
	defer l.Close()
	if got, err := l.Read(); err != nil || len(got.Tail) != 0 {
		t.Fatalf("no log: %+v %v", got, err)
	}
	appendTo(t, p, line(1, "INFO", "up", "cage up started", "pid", "33"))
	half := line(2, "INFO", "proxy", "listening")
	appendTo(t, p, half[:20])
	got, err := l.Read()
	if err != nil || got.Up.PID != 33 || len(got.Tail) != 1 {
		t.Fatalf("first: %+v %v", got, err)
	}
	appendTo(t, p, half[20:])
	appendTo(t, p, line(3, "INFO", "gate", "reported"))
	before := got
	// cage up's rotation: the file is renamed, a new one is made.
	if err := os.Rename(p, p+".1"); err != nil {
		t.Fatal(err)
	}
	appendTo(t, p, line(4, "ERROR", "dispatch", "cannot start"))
	got, err = l.Read()
	if err != nil {
		t.Fatal(err)
	}
	if got.Parts["proxy"].Last.Msg != "listening" || got.Parts["gate"].Last.Msg != "reported" || got.Parts["dispatch"].LastProblem.Msg != "cannot start" {
		t.Errorf("parts = %+v", got.Parts)
	}
	if len(before.Tail) != 1 || len(before.Parts) != 1 {
		t.Errorf("an earlier read changed: %+v", before)
	}
	appendTo(t, p, line(5, "INFO", "up", "stopped"))
	if got, _ = l.Read(); got.Up.Stopped.IsZero() || got.Up.PID != 33 {
		t.Errorf("up = %+v", got.Up)
	}
	// A new run starts over.
	appendTo(t, p, line(6, "INFO", "up", "cage up started", "pid", "44"))
	if got, _ = l.Read(); got.Up.PID != 44 || !got.Up.Stopped.IsZero() || got.Parts["dispatch"].Last.Msg != "" {
		t.Errorf("new run = %+v", got)
	}
}

func TestLogKeepsTheLatestRecords(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "up.log")
	s := line(0, "INFO", "up", "cage up started", "pid", "1")
	for i := range TailSize + 10 {
		s += line(i%60, "INFO", "gate", fmt.Sprint(i))
	}
	os.WriteFile(p, []byte(s), 0o600)
	l := &Log{Path: p, Keep: 5}
	defer l.Close()
	got, _ := l.Read()
	if len(got.Tail) != TailSize || got.Tail[TailSize-1].Msg != fmt.Sprint(TailSize+9) {
		t.Errorf("tail: %d, last %q", len(got.Tail), got.Tail[len(got.Tail)-1].Msg)
	}
}

func TestAlive(t *testing.T) {
	if !Alive(os.Getpid()) {
		t.Error("this process is not alive")
	}
	if Alive(0) || Alive(-1) {
		t.Error("no pid is alive")
	}
}

// A reader that starts after the start line was rotated away learns the
// run from the line at the top of the newer file; an error end stops it.
func TestLogRunningLineAndEnd(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "up.log")
	os.WriteFile(p, []byte(line(5, "INFO", "up", "cage up running", "version", "0.9.3", "pid", "55", "started", "2026-12-01T00:00:00Z")+line(6, "INFO", "gate", "reported")), 0o600)
	l := &Log{Path: p, Keep: 5}
	defer l.Close()
	got, err := l.Read()
	if err != nil || got.Up.PID != 55 || got.Up.Version != "0.9.3" || got.Up.Started.Day() != 1 {
		t.Fatalf("up = %+v, %v", got.Up, err)
	}
	appendTo(t, p, line(7, "ERROR", "up", "cage up ended", "err", "x"))
	if got, _ = l.Read(); got.Up.Stopped.IsZero() {
		t.Errorf("an error end is not a stop: %+v", got.Up)
	}
}

// What cage up wrote to the old file after a read and before it rotated,
// a line not ended included, is read too.
func TestLogReadsTheOldFileToItsEnd(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "up.log")
	appendTo(t, p, line(1, "INFO", "up", "cage up started", "pid", "1"))
	l := &Log{Path: p, Keep: 5}
	defer l.Close()
	l.Read()
	appendTo(t, p, line(2, "ERROR", "gate", "late"))
	last := line(3, "WARN", "proxy", "unended")
	appendTo(t, p, last[:len(last)-1])
	os.Rename(p, p+".1")
	appendTo(t, p, line(4, "INFO", "dispatch", "new"))
	got, err := l.Read()
	if err != nil {
		t.Fatal(err)
	}
	if got.Parts["gate"].LastProblem.Msg != "late" || got.Parts["proxy"].Last.Msg != "unended" || got.Parts["dispatch"].Last.Msg != "new" {
		t.Errorf("parts = %+v", got.Parts)
	}
}

// The end of another cage up in the same log is not the end of this one; a
// line of an older cage, with no pid, is.
func TestLogEndOfAnotherRun(t *testing.T) {
	for _, c := range []struct {
		end     string
		stopped bool
	}{
		{line(2, "ERROR", "up", "cage up ended", "pid", "56", "err", "x"), false},
		{line(2, "INFO", "up", "stopped", "pid", "56"), false},
		{line(2, "ERROR", "up", "cage up ended", "pid", "55", "err", "x"), true},
		{line(2, "INFO", "up", "stopped", "pid", "55"), true},
		{line(2, "INFO", "up", "stopped"), true},
	} {
		p := filepath.Join(t.TempDir(), "up.log")
		appendTo(t, p, line(1, "INFO", "up", "cage up started", "version", "1", "pid", "55")+c.end)
		l := &Log{Path: p, Keep: 5}
		got, err := l.Read()
		l.Close()
		if err != nil || got.Up.PID != 55 || got.Up.Stopped.IsZero() == c.stopped {
			t.Errorf("after %q: %+v, %v", c.end, got.Up, err)
		}
	}
}

func TestClean(t *testing.T) {
	for in, want := range map[string]string{
		"a\u202eb\u2066c\u2069d\u200e\u200f\u061c": "a\uFFFDb\uFFFDc\uFFFDd\uFFFD\uFFFD\uFFFD",
		"a\u2028b\u2029c\nd\te":                    "a b c d e",
		"\x1b[2J\u009b2J":                          "\uFFFD[2J\uFFFD2J",
		"日本語 👩\u200d💻":                             "日本語 👩\u200d💻",
	} {
		if got := Clean(in); got != want {
			t.Errorf("Clean(%q) = %q, want %q", in, got, want)
		}
	}
}
