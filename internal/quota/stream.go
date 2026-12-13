package quota

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

// Scan reads the streams (*.jsonl) in dir written at or after s.Scanned,
// and merges each window's reports into what s has (merge). A stream that
// cannot be read is skipped, and its error returned with the others, once
// the rest have been read: one bad stream does not keep the newer ones out.
func (s *State) Scan(dir string, now time.Time) error {
	files, err := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	if err != nil {
		return err
	}
	// A first scan reads no further back than the longest window.
	since := s.Scanned
	if since.IsZero() {
		since = now.Add(-8 * 24 * time.Hour)
	}
	if s.Windows == nil {
		s.Windows = map[string]Window{}
	}
	var errs []error
	for _, f := range files {
		fi, err := os.Stat(f)
		if err != nil || fi.ModTime().Before(since) {
			continue // removed in between, or read before
		}
		ws, err := readStream(f, fi.ModTime())
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for name, w := range ws {
			s.Windows[name] = merge(s.Windows[name], w)
		}
	}
	s.Scanned = now
	return errors.Join(errs...)
}

// merge is the report of a window to keep of old and w, whatever order
// they were read in: the streams of developers that run at once
// interleave. Of two reports with the times claude wrote, the newer stands: the usage of a window can go down before
// it resets (the user can reset it). Of two written at the same time, the
// one whose window resets later stands.
//
// A report without such a time has only the time of its stream's file,
// which a stream still being written moves on past its reports. With one,
// the window that resets later is the newer, and in one window the higher
// report stands; a used-up window stays used up.
func merge(old, w Window) Window {
	if old.ResetsAt.IsZero() {
		return w
	}
	if old.Timed && w.Timed {
		if w.Seen.After(old.Seen) || w.Seen.Equal(old.Seen) && w.ResetsAt.After(old.ResetsAt) {
			return w
		}
		return old
	}
	switch {
	case w.ResetsAt.After(old.ResetsAt):
		return w
	case w.ResetsAt.Before(old.ResetsAt):
		return old
	}
	if old.Status == "rejected" && w.Status != "rejected" {
		return old
	}
	if w.Status == "rejected" && old.Status != "rejected" || w.Utilization > old.Utilization {
		return w
	}
	if w.Seen.After(old.Seen) {
		old.Seen = w.Seen
	}
	return old
}

// event is the part of a rate_limit_event line cage reads.
type event struct {
	Type string `json:"type"`
	// WrittenAt is when claude wrote the line; older claude did not say.
	// It is read as text, so that a form cage does not know only loses the
	// time, not the report.
	WrittenAt string `json:"written_at"`
	Info      struct {
		Status         string   `json:"status"`
		ResetsAt       int64    `json:"resetsAt"`
		RateLimitType  string   `json:"rateLimitType"`
		Utilization    *float64 `json:"utilization"`
		UnifiedWindows map[string]struct {
			Utilization *float64 `json:"utilization"`
			ResetsAt    int64    `json:"resetsAt"`
			Status      string   `json:"status"`
		} `json:"unifiedWindows"`
	} `json:"rate_limit_info"`
}

// lineTime is the time a line of the stream says it was written: the
// written_at or timestamp claude puts on most lines, at the top of the
// line (not one in a message or a tool's output).
func lineTime(line []byte) (time.Time, bool) {
	var l struct {
		WrittenAt string `json:"written_at"`
		Timestamp string `json:"timestamp"`
	}
	if json.Unmarshal(line, &l) != nil {
		return time.Time{}, false
	}
	for _, v := range []string{l.WrittenAt, l.Timestamp} {
		if t, err := time.Parse(time.RFC3339Nano, v); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// ProbeFile is the stream of the last usage probe (dispatch.KindUsageProbe),
// in the directory of the developers' streams, which Scan reads with them.
// It does not match a task's stream (<task>-<time>.jsonl), so no task shows
// it as its run.
const ProbeFile = "usage-probe.jsonl"

// Reports returns the last report of each window in the stream at path.
func Reports(path string) (map[string]Window, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	return readStream(path, fi.ModTime())
}

// readStream returns the last report of each window in the stream at path.
// A report has the time claude wrote it: its line's written_at, else the
// time of the last line before it that has one. Without either, it has mod,
// the time of the stream's file, and is not Timed. A line that does not
// read (one being written) is skipped.
func readStream(path string, mod time.Time) (map[string]Window, error) {
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()
	out := map[string]Window{}
	// The time of the last line that said one: the line itself is kept,
	// and decoded only for a report that does not say its own.
	var timed []byte
	var at time.Time
	r := bufio.NewReader(f)
	for {
		// No cap on a line: one of the stream can be long (a tool's output).
		line, err := r.ReadBytes('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		if len(line) == 0 && err != nil {
			break
		}
		var e event
		if !bytes.Contains(line, []byte(`"rate_limit_event"`)) || json.Unmarshal(line, &e) != nil || e.Type != "rate_limit_event" {
			if bytes.Contains(line, []byte(`"written_at"`)) || bytes.Contains(line, []byte(`"timestamp"`)) {
				timed = line
			}
			continue
		}
		seen, ok := time.Time{}, false
		if t, err := time.Parse(time.RFC3339Nano, e.WrittenAt); err == nil {
			seen, ok = t, true
		} else {
			if timed != nil {
				if t, ok := lineTime(timed); ok {
					at = t
				}
				timed = nil
			}
			seen, ok = at, !at.IsZero()
		}
		if ok {
			at, timed = seen, nil
		} else {
			seen = mod
		}
		for name, w := range e.Info.UnifiedWindows {
			// A used-up window holds without a share.
			if w.ResetsAt == 0 || w.Utilization == nil && w.Status != "rejected" {
				continue
			}
			got := Window{ResetsAt: time.Unix(w.ResetsAt, 0), Status: w.Status, Seen: seen, Timed: ok}
			if w.Utilization != nil {
				got.Utilization = *w.Utilization
			}
			out[name] = later(out[name], got)
		}
		// Without the windows, the one the event is about.
		if name := e.Info.RateLimitType; name != "" && e.Info.UnifiedWindows[name].ResetsAt == 0 && e.Info.ResetsAt != 0 {
			w := Window{ResetsAt: time.Unix(e.Info.ResetsAt, 0), Status: e.Info.Status, Seen: seen, Timed: ok}
			if e.Info.Utilization != nil {
				w.Utilization = *e.Info.Utilization
			} else if e.Info.Status != "rejected" {
				continue // nothing to measure against
			}
			out[name] = later(out[name], w)
		}
	}
	return out, nil
}

// later is the report of a window to keep of old and w, where w comes after
// old in one stream: w, unless the times claude wrote say old is newer.
func later(old, w Window) Window {
	if old.Timed && w.Timed && w.Seen.Before(old.Seen) {
		return old
	}
	return w
}
