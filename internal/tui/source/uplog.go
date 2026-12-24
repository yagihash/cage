// Package source reads what the TUI shows, from files only: the state
// store, up.log and the developers' streams.
// It writes nothing, so that cage watch can run beside a cage up.
package source

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
)

// Record is one line of up.log: slog's text form (logfmt).
type Record struct {
	Time      time.Time
	Level     string
	Msg       string
	Component string
	// Attrs are the other keys, in the order of the line.
	Attrs []Attr
}

// Attr is a key and its value.
type Attr struct{ Key, Value string }

// Problem reports whether r is a warning or an error.
func (r Record) Problem() bool { return r.Level == "WARN" || r.Level == "ERROR" }

// Attr is the value of key in r, or "".
func (r Record) Attr(key string) string {
	for _, a := range r.Attrs {
		if a.Key == key {
			return a.Value
		}
	}
	return ""
}

// ParseRecord parses one line of up.log. A line that is not logfmt with a
// time is not a record. Control characters in the values (an agent's
// stderr is logged as it came) are replaced: they would reach the terminal.
func ParseRecord(line string) (Record, bool) {
	var r Record
	s := strings.TrimRight(line, "\r\n")
	for {
		s = strings.TrimLeft(s, " ")
		if s == "" {
			break
		}
		key, rest, ok := token(s, '=')
		if !ok || key == "" || !strings.HasPrefix(rest, "=") {
			return Record{}, false
		}
		val, rest, ok := token(rest[1:], ' ')
		if !ok {
			return Record{}, false
		}
		s, val = rest, Clean(val)
		switch key {
		case "time":
			t, err := time.Parse(time.RFC3339Nano, val)
			if err != nil {
				return Record{}, false
			}
			r.Time = t
		case "level":
			r.Level = val
		case "msg":
			r.Msg = val
		case "component":
			r.Component = val
		default:
			r.Attrs = append(r.Attrs, Attr{key, val})
		}
	}
	return r, !r.Time.IsZero()
}

// token reads a quoted string or what comes before stop (or the end) from
// the start of s, and returns it and the rest.
func token(s string, stop byte) (string, string, bool) {
	if strings.HasPrefix(s, `"`) {
		q, err := strconv.QuotedPrefix(s)
		if err != nil {
			return "", "", false
		}
		v, err := strconv.Unquote(q)
		return v, s[len(q):], err == nil
	}
	if i := strings.IndexByte(s, stop); i >= 0 {
		if stop == '=' && strings.ContainsAny(s[:i], " \"") {
			return "", "", false
		}
		return s[:i], s[i:], true
	}
	if stop == '=' {
		return "", "", false
	}
	return s, "", true
}

// Clean is s with its control characters (escapes, carriage returns, the
// C1 range) and those that turn the direction of the text around replaced by
// U+FFFD, so that text an agent wrote cannot drive the terminal it is shown
// on, nor reorder the rest of its row. Tabs and what ends a line become
// spaces. The other format characters stay: emoji are joined with U+200D.
func Clean(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\t' || r == '\n' || r == '\u2028' || r == '\u2029':
			return ' '
		case unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r):
			return '\uFFFD'
		}
		return r
	}, s)
}

// Up is what up.log says of the latest cage up: when it started, its pid
// and version, and when it stopped (zero while it did not say).
type Up struct {
	Started time.Time
	PID     int
	Version string
	Stopped time.Time
}

// Part is what up.log says of one component of the latest cage up: its
// last record and its last warning or error.
type Part struct {
	Last, LastProblem Record
}

// Parts is what up.log says of the latest cage up.
type Parts struct {
	Up Up
	// Parts are by component (proxy, gate, review, dispatch, developer, ...).
	Parts map[string]Part
	// Tail is the latest records, the newest last.
	Tail []Record
}

// TailSize is how many of the latest records Parts keeps.
const TailSize = 200

// startMsg and stopMsg are cage up's own lines (component up) that begin
// and end a run.
const (
	startMsg   = "cage up started"
	runningMsg = "cage up running" // at the top of each file after a rotation
	stopMsg    = "stopped"
	endMsg     = "cage up ended" // with an error
)

// add takes r into p: a start begins the run again.
func (p *Parts) add(r Record) {
	if r.Component == "up" && r.Msg == startMsg {
		pid, _ := strconv.Atoi(r.Attr("pid"))
		*p = Parts{Up: Up{Started: r.Time, PID: pid, Version: r.Attr("version")}}
	}
	// A reader that starts after the start line was rotated away learns the
	// run from the line at the top of a newer file.
	if r.Component == "up" && r.Msg == runningMsg && p.Up.PID == 0 {
		pid, _ := strconv.Atoi(r.Attr("pid"))
		started, _ := time.Parse(time.RFC3339Nano, r.Attr("started"))
		p.Up = Up{Started: started, PID: pid, Version: r.Attr("version")}
	}
	// The end of another cage up in the same log is not this one's. An older
	// cage's line has no pid: it is taken as this one's.
	if r.Component == "up" && (r.Msg == stopMsg || r.Msg == endMsg) {
		if pid := r.Attr("pid"); pid == "" || p.Up.PID == 0 || pid == strconv.Itoa(p.Up.PID) {
			p.Up.Stopped = r.Time
		}
	}
	if p.Parts == nil {
		p.Parts = map[string]Part{}
	}
	if r.Component != "" {
		part := p.Parts[r.Component]
		part.Last = r
		if r.Problem() {
			part.LastProblem = r
		}
		p.Parts[r.Component] = part
	}
	// Trimmed when twice as long, so that a long first read does not copy
	// the tail at each record.
	p.Tail = append(p.Tail, r)
	if len(p.Tail) >= 2*TailSize {
		p.Tail = append(p.Tail[:0:0], p.Tail[len(p.Tail)-TailSize:]...)
	}
}

// copy is p, with nothing shared with p.
func (p Parts) copy() Parts {
	tail := p.Tail
	if len(tail) > TailSize {
		tail = tail[len(tail)-TailSize:]
	}
	c := Parts{Up: p.Up, Parts: make(map[string]Part, len(p.Parts)), Tail: append([]Record(nil), tail...)}
	for k, v := range p.Parts {
		c.Parts[k] = v
	}
	return c
}

// Log follows up.log as cage up writes and rotates it (up.log.1 is the one
// before, up to up.log.<Keep>). It reads each byte once: Read takes what was
// written since the last Read.
type Log struct {
	Path string
	Keep int

	f       *os.File
	off     int64
	partial []byte
	parts   Parts
}

// Read reads what was written to the log since the last Read and says what
// the log says now (a copy: later reads do not change it). The first Read starts at the latest start of cage up,
// in the rotated files if up.log no longer has it. A log that is not there
// says nothing yet.
func (l *Log) Read() (Parts, error) {
	err := l.read()
	return l.parts.copy(), err
}

func (l *Log) read() error {
	if l.f == nil {
		if err := l.first(); err != nil {
			return err
		}
	}
	if l.f == nil {
		return nil
	}
	if err := l.drain(); err != nil {
		return err
	}
	// Rotated: the open file is now up.log.1, read to its end above. The
	// new up.log is read from its start.
	now, err := os.Stat(l.Path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	was, err := l.f.Stat()
	if err != nil {
		return err
	}
	switch {
	case !os.SameFile(now, was):
		f, err := os.Open(l.Path)
		if err != nil {
			return err
		}
		// What cage up wrote to the old file after the read above, before
		// it rotated; a rotation never splits a write, so a line not ended
		// there is whole.
		if err := l.drain(); err != nil {
			f.Close()
			return err
		}
		l.take(nil, true)
		l.f.Close()
		l.f, l.off = f, 0
		return l.drain()
	case now.Size() < l.off: // cut short in place
		l.off, l.partial = 0, nil
		return l.drain()
	}
	return nil
}

// Close closes the file the log is read from.
func (l *Log) Close() error {
	if l.f == nil {
		return nil
	}
	return l.f.Close()
}

// first reads the rotated files that hold the latest start, oldest first,
// and opens up.log to follow it.
func (l *Log) first() error {
	f, err := os.Open(l.Path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	b, err := io.ReadAll(f)
	if err != nil {
		f.Close()
		return err
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return err
	}
	var older [][]byte
	for i := 1; i <= l.Keep && !hasStart(b); i++ {
		ob, same, err := readOther(fmt.Sprintf("%s.%d", l.Path, i), fi)
		if err != nil {
			break // not there: the log starts here
		}
		if same { // rotated while read: up.log was this one, read above
			continue
		}
		older = append(older, ob)
		if hasStart(ob) {
			break
		}
	}
	for i := len(older) - 1; i >= 0; i-- {
		l.take(older[i], true)
	}
	l.f, l.off = f, int64(len(b))
	l.take(b, false)
	return nil
}

// hasStart reports whether b has a line that begins a run, or says which
// run is on (at the top of a file after a rotation).
func hasStart(b []byte) bool {
	return bytes.Contains(b, []byte(`msg="`+startMsg+`" component=up`)) || bytes.Contains(b, []byte(`msg="`+runningMsg+`" component=up`))
}

// readOther reads the file at path, and says whether it is the file of fi.
func readOther(path string, fi os.FileInfo) ([]byte, bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	ofi, err := f.Stat()
	if err != nil {
		return nil, false, err
	}
	if os.SameFile(ofi, fi) {
		return nil, true, nil
	}
	b, err := io.ReadAll(f)
	return b, false, err
}

// drain reads the open file from where the last read ended.
func (l *Log) drain() error {
	b, err := io.ReadAll(io.NewSectionReader(l.f, l.off, 1<<62))
	if err != nil {
		return err
	}
	l.off += int64(len(b))
	l.take(b, false)
	return nil
}

// take adds the whole lines of b, after what was left of the last; a line
// not ended is kept for the next, unless b ends a file (whole).
func (l *Log) take(b []byte, whole bool) {
	if len(l.partial) > 0 {
		b = append(l.partial, b...)
		l.partial = nil
	}
	if whole && len(b) > 0 && b[len(b)-1] != '\n' {
		b = append(b, '\n')
	}
	for {
		nl := bytes.IndexByte(b, '\n')
		if nl < 0 {
			if len(b) > 0 {
				l.partial = append([]byte(nil), b...)
			}
			return
		}
		if r, ok := ParseRecord(string(b[:nl])); ok {
			l.parts.add(r)
		}
		b = b[nl+1:]
	}
}

// Alive reports whether a process of this user with pid runs. It is how a
// cage up that was killed, and wrote no stopped line, is told from one that
// runs. Another user's process (EPERM) is not this user's cage up. A pid
// taken again by another process of this user is not told apart.
func Alive(pid int) bool {
	return pid > 0 && syscall.Kill(pid, 0) == nil
}
