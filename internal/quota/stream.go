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
		ws, err := readStream(f)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for name, w := range ws {
			w.Seen = fi.ModTime()
			s.Windows[name] = merge(s.Windows[name], w)
		}
	}
	s.Scanned = now
	return errors.Join(errs...)
}

// merge is the report of a window to keep of old and w, whatever order
// they were read in: the streams of developers that run at once interleave,
// and no line has a time. A window that resets later is a newer window.
// In one window, the usage only grows until it resets, so the higher
// report is the newer; a used-up window stays used up.
func merge(old, w Window) Window {
	switch {
	case old.ResetsAt.IsZero(), w.ResetsAt.After(old.ResetsAt):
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
	Info struct {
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

// readStream returns the last report of each window in the stream at path.
// A line that does not read (one being written) is skipped.
func readStream(path string) (map[string]Window, error) {
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()
	out := map[string]Window{}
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
		if !bytes.Contains(line, []byte(`"rate_limit_event"`)) {
			continue
		}
		var e event
		if json.Unmarshal(line, &e) != nil || e.Type != "rate_limit_event" {
			continue
		}
		for name, w := range e.Info.UnifiedWindows {
			// A used-up window holds without a share.
			if w.ResetsAt == 0 || w.Utilization == nil && w.Status != "rejected" {
				continue
			}
			got := Window{ResetsAt: time.Unix(w.ResetsAt, 0), Status: w.Status}
			if w.Utilization != nil {
				got.Utilization = *w.Utilization
			}
			out[name] = merge(out[name], got)
		}
		// Without the windows, the one the event is about.
		if name := e.Info.RateLimitType; name != "" && e.Info.UnifiedWindows[name].ResetsAt == 0 && e.Info.ResetsAt != 0 {
			w := Window{ResetsAt: time.Unix(e.Info.ResetsAt, 0), Status: e.Info.Status}
			if e.Info.Utilization != nil {
				w.Utilization = *e.Info.Utilization
			} else if e.Info.Status != "rejected" {
				continue // nothing to measure against
			}
			out[name] = merge(out[name], w)
		}
	}
	return out, nil
}
