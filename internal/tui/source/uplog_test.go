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
