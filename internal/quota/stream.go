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
	// A report kept with a time that cannot be (the clock ran ahead) would
	// hide every later one: it goes, and the streams are read again.
	since := s.Scanned
	if since.After(now.Add(clockSlack)) {
		since = time.Time{}
	}
	for name, w := range s.Windows {
		if !plausible(name, w, now) {
			delete(s.Windows, name)
			since = time.Time{}
		}
	}
	// So for the reports of the models' own limits; those of a limit that
	// has started again since are of no more use.
	for k, r := range s.Models {
		if !plausible("", r.Window, now) {
			since = time.Time{}
		} else if now.Before(r.ResetsAt) {
			continue
		}
		delete(s.Models, k)
	}
	for id, r := range s.Scopes {
		if !plausible("", r.Window, now) || r.From.After(now.Add(clockSlack)) {
			since = time.Time{}
		} else if now.Before(r.ResetsAt) {
			continue
		}
		delete(s.Scopes, id)
	}
	// A first scan reads no further back than the longest window.
	if since.IsZero() {
		since = now.Add(-8 * 24 * time.Hour)
	}
	if s.Windows == nil {
		s.Windows = map[string]Window{}
	}
	if s.Models == nil {
		s.Models = map[string]ModelReport{}
	}
	if s.Scopes == nil {
		s.Scopes = map[string]ScopeReport{}
	}
	var errs []error
	for _, f := range files {
		fi, err := os.Stat(f)
		if err != nil || fi.ModTime().Before(since) {
			continue // removed in between, or read before
		}
		// A model that cannot be read leaves the run as one of the project's
		// own model, whose used-up window holds every agent.
		asked, err := runModel(f)
		if err != nil {
			errs = append(errs, err)
		}
		rs, err := readStream(f, asked, fi.ModTime(), now)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for name, w := range rs.windows {
			s.Windows[name] = merge(s.Windows[name], w)
		}
		for _, r := range rs.models {
			addModel(s.Models, r, merge)
		}
		for id, r := range rs.scopes {
			addScope(s.Scopes, id, r)
		}
	}
	s.Scanned = now
	return errors.Join(errs...)
}

// clockSlack is how far past now a report may say it was written: it may be
// written while the streams are read.
const clockSlack = time.Minute

// resetSlack is how much further away than its length a window may reset:
// the reset is the server's time, and now this machine's.
const resetSlack = time.Hour

// windowLength is the longest the window may be. One cage does not know may
// be a month's.
func windowLength(name string) time.Duration {
	switch name {
	case FiveHour:
		return 5 * time.Hour
	case SevenDay:
		return 7 * 24 * time.Hour
	}
	return 31 * 24 * time.Hour
}

// plausible reports whether a report of the window can be true at now: it
// was not written later, and the window resets within its length. One that
// is not would hold the agents, or hide the true reports, for as long as it
// likes. The time of a stream's file (not Timed) is not checked, as it is
// not taken to say which report is newer.
func plausible(name string, w Window, now time.Time) bool {
	if w.Timed && w.Seen.After(now.Add(clockSlack)) {
		return false
	}
	return !w.ResetsAt.After(now.Add(windowLength(name) + resetSlack))
}

// resetTime is the time of a resetsAt, or false for one that is no time: a
// number past what a time holds would wrap round.
func resetTime(sec int64) (time.Time, bool) {
	if sec <= 0 || sec > maxReset {
		return time.Time{}, false
	}
	return time.Unix(sec, 0), true
}

// maxReset is the last second of the year 9999, the last that JSON keeps.
const maxReset = 253402300799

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
		// UsageScopes are the limits that only some models have (scopes).
		UsageScopes json.RawMessage `json:"usageScopes"`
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

// Reports returns the last report of each window in the stream at path, of
// a run on the project's own model.
func Reports(path string) (map[string]Window, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	rs, err := readStream(path, "", fi.ModTime(), time.Now())
	return rs.windows, err
}

// initModel is the model a stream's init event says the run is on, or false
// for another line.
func initModel(line []byte) (string, bool) {
	var l struct {
		Type    string `json:"type"`
		Subtype string `json:"subtype"`
		Model   string `json:"model"`
	}
	if !bytes.Contains(line, []byte(`"init"`)) || json.Unmarshal(line, &l) != nil || l.Type != "system" || l.Subtype != "init" {
		return "", false
	}
	return l.Model, true
}

// readStream returns the last report of each window in the stream at path,
// and of the limits that only some models have. asked is the model named
// with the extra place that the run was started on, "" for the project's.
// A report has the time claude wrote it: its line's written_at, else the
// time of the last line before it that has one. Without either, it has mod,
// the time of the stream's file, and is not Timed. A line that does not
// read (one being written) is skipped, and so is a report that cannot be true
// at now (plausible).
func readStream(path, asked string, mod, now time.Time) (reports, error) {
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return reports{}, nil
		}
		return reports{}, err
	}
	defer f.Close()
	out := reports{windows: map[string]Window{}, models: map[string]ModelReport{}, scopes: map[string]ScopeReport{}, room: map[string]bool{}}
	model := "" // of the run, as its init event says
	// from is the first time a line says: when the run started, or a
	// moment later.
	var from time.Time
	// The time of the last line that said one: the line itself is kept,
	// and decoded only for a report that does not say its own.
	var timed []byte
	var at time.Time
	r := bufio.NewReader(f)
	for {
		// No cap on a line: one of the stream can be long (a tool's output).
		line, err := r.ReadBytes('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return reports{}, fmt.Errorf("%s: %w", path, err)
		}
		if len(line) == 0 && err != nil {
			break
		}
		var e event
		if !bytes.Contains(line, []byte(`"rate_limit_event"`)) || json.Unmarshal(line, &e) != nil || e.Type != "rate_limit_event" {
			if bytes.Contains(line, []byte(`"written_at"`)) || bytes.Contains(line, []byte(`"timestamp"`)) {
				timed = line
				if from.IsZero() {
					from, _ = lineTime(line)
				}
			}
			if asked != "" && model == "" {
				model, _ = initModel(line)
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
			if from.IsZero() {
				from = seen
			}
		} else {
			seen = mod
		}
		claim := out.addScopes(e.Info.UsageScopes, asked, model, from, seen, ok, now)
		for name, w := range e.Info.UnifiedWindows {
			// A used-up window holds without a share.
			resets, isTime := resetTime(w.ResetsAt)
			if !isTime || w.Utilization == nil && w.Status != "rejected" {
				continue
			}
			got := Window{ResetsAt: resets, Status: w.Status, Seen: seen, Timed: ok}
			if w.Utilization != nil {
				got.Utilization = *w.Utilization
			}
			if plausible(name, got, now) {
				out.addWindow(name, got, asked, model, claim)
			}
		}
		// Without the windows, the one the event is about.
		if name := e.Info.RateLimitType; name != "" && e.Info.UnifiedWindows[name].ResetsAt == 0 {
			resets, isTime := resetTime(e.Info.ResetsAt)
			if !isTime {
				continue
			}
			w := Window{ResetsAt: resets, Status: e.Info.Status, Seen: seen, Timed: ok}
			if e.Info.Utilization != nil {
				w.Utilization = *e.Info.Utilization
			} else if e.Info.Status != "rejected" {
				continue // nothing to measure against
			}
			if plausible(name, w, now) {
				out.addWindow(name, w, asked, model, claim)
			}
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
