// Package source reads what the TUI shows, from files only: the state
// store, up.log and the developers' streams (ADR-20261205T051926Z-05a1ad1b).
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
// time is not a record.
func ParseRecord(line string) (Record, bool) {
	var r Record
	s := strings.TrimRight(line, "\r\n")
	for s != "" {
		s = strings.TrimLeft(s, " ")
		eq := strings.IndexByte(s, '=')
		if eq <= 0 || strings.ContainsAny(s[:eq], " \"") {
			return Record{}, false
		}
		key, rest := s[:eq], s[eq+1:]
		var val string
		if strings.HasPrefix(rest, `"`) {
			q, err := strconv.QuotedPrefix(rest)
			if err != nil {
				return Record{}, false
			}
			val, _ = strconv.Unquote(q)
			rest = rest[len(q):]
		} else if sp := strings.IndexByte(rest, ' '); sp >= 0 {
			val, rest = rest[:sp], rest[sp:]
		} else {
			val, rest = rest, ""
		}
		s = rest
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
	startMsg = "cage up started"
	stopMsg  = "stopped"
)

// add takes r into p: a start begins the run again.
func (p *Parts) add(r Record) {
	if r.Component == "up" && r.Msg == startMsg {
		pid, _ := strconv.Atoi(r.Attr("pid"))
		*p = Parts{Up: Up{Started: r.Time, PID: pid, Version: r.Attr("version")}}
	}
	if r.Component == "up" && r.Msg == stopMsg {
		p.Up.Stopped = r.Time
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
	p.Tail = append(p.Tail, r)
	if len(p.Tail) > TailSize {
		p.Tail = append(p.Tail[:0:0], p.Tail[len(p.Tail)-TailSize:]...)
	}
}

// copy is p, with nothing shared with p.
func (p Parts) copy() Parts {
	c := Parts{Up: p.Up, Parts: make(map[string]Part, len(p.Parts)), Tail: append([]Record(nil), p.Tail...)}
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
		l.f.Close()
		l.f, l.off, l.partial = f, 0, nil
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
	start := []byte(`msg="` + startMsg + `"`)
	var older [][]byte
	for i := 1; i <= l.Keep && !bytes.Contains(b, start); i++ {
		ob, err := os.ReadFile(fmt.Sprintf("%s.%d", l.Path, i))
		if err != nil {
			break // not there: the log starts here
		}
		older = append(older, ob)
		if bytes.Contains(ob, start) {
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
// not ended is kept for the next, unless b is a whole file of its own.
func (l *Log) take(b []byte, whole bool) {
	if whole {
		l.partial = nil
		if len(b) > 0 && b[len(b)-1] != '\n' {
			b = append(b, '\n')
		}
	} else if len(l.partial) > 0 {
		b = append(l.partial, b...)
		l.partial = nil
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

// Alive reports whether a process with pid runs. It is how a cage up that
// was killed, and wrote no stopped line, is told from one that runs.
func Alive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}
