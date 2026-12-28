// Package quota reads how much of the Claude account's rolling usage windows
// (5 hours, 7 days) is used, from the rate_limit_event lines claude writes in
// the developers' streams, and decides when cage holds its agents.
//
// The usage is the account's, but cage only sees it in its own developers'
// streams: each project decides from its own, and a project whose developers
// have not run for a while goes on with what it saw last.
package quota

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// File is where the dispatcher keeps what it read and whether it holds the
// agents, in the state directory, for cage review and cage task list to read.
const File = "usage.json"

// The windows cage knows by name. A plan may have only some of them; a
// window claude reports by another name is kept and shown, and holds the
// agents only when claude says it is used up (rejected); reported by a run
// on a model named with the extra place, it holds that model alone
// (ModelReport).
const (
	FiveHour = "five_hour"
	SevenDay = "seven_day"
)

// DefaultLimits are the shares of a window at which cage holds its agents,
// when cages.yaml does not say.
var DefaultLimits = Limits{FiveHour: 95, SevenDay: 98}

// Limits are, by window, the percent of the window at or past which cage
// holds its agents, 1 to 100.
type Limits map[string]int

// Problems are the limits out of 1 to 100, and those for a window cage
// does not know, one error each.
func (l Limits) Problems() []error {
	var errs []error
	for _, w := range sortedKeys(l) {
		if w != FiveHour && w != SevenDay {
			errs = append(errs, fmt.Errorf("usage: %q is not a window cage knows (%s, %s)", w, FiveHour, SevenDay))
		}
		if v := l[w]; v < 1 || v > 100 {
			errs = append(errs, fmt.Errorf("usage: %s is %d; it must be a percent from 1 to 100", w, v))
		}
	}
	return errs
}

// Check is Problems, joined.
func (l Limits) Check() error { return errors.Join(l.Problems()...) }

// Or is l with each window it leaves out taken from d.
func (l Limits) Or(d Limits) Limits {
	out := Limits{}
	maps.Copy(out, d)
	maps.Copy(out, l)
	return out
}

// Window is one window as claude last reported it.
type Window struct {
	// Utilization is the share of the window used, 0 to 1.
	Utilization float64 `json:"utilization"`
	// ResetsAt is when the window starts again.
	ResetsAt time.Time `json:"resets_at"`
	// Status is claude's word for it: allowed, allowed_warning or rejected.
	Status string `json:"status"`
	// Seen is when the report was written (readStream).
	Seen time.Time `json:"seen"`
	// Timed says that Seen is a time claude wrote, not the time of the
	// stream's file: only such times say which of two reports is newer.
	Timed bool `json:"timed,omitempty"`
}

// Hold is why cage holds its agents, and until when.
type Hold struct {
	Window      string  `json:"window"`
	Utilization float64 `json:"utilization"`
	// Limit is the percent it holds at; 0 when claude said the window is
	// used up (rejected).
	Limit int       `json:"limit"`
	Until time.Time `json:"until"`
}

// String says it in a line.
func (h Hold) String() string {
	why := fmt.Sprintf("is at %.0f%% (cage holds at %d%%)", h.Utilization*100, h.Limit)
	if h.Limit == 0 {
		why = "is used up"
	}
	return fmt.Sprintf("the %s window %s until %s", Name(h.Window), why, h.Until.Local().Format(time.DateTime))
}

// Name is how a window is said to the user.
func Name(w string) string {
	switch w {
	case FiveHour:
		return "5h"
	case SevenDay:
		return "7d"
	}
	return w
}

// form is the form of File this cage writes. One of an older form is read
// as empty, and the streams are read again: its reports have the time of
// their stream's file, which says nothing of which is newer.
const form = 1

// State is what the dispatcher keeps in File.
type State struct {
	// Form is the form of File (form).
	Form int `json:"form,omitempty"`
	// Scanned is the time up to which the streams were read: a stream
	// written since is read again.
	Scanned time.Time         `json:"scanned"`
	Windows map[string]Window `json:"windows"`
	// Models are the reports of the limits that only some models have, by
	// the runs on a model named with the extra place, and Scopes those of
	// the same limits by any run. An older cage writes neither, and holds
	// every agent for what this one keeps in Models; it reads the rest of
	// File as before. Models is always written, so that Read can tell.
	Models map[string]ModelReport `json:"models"`
	Scopes map[string]ScopeReport `json:"scopes,omitempty"`
	// Hold is set while cage holds its agents.
	Hold *Hold `json:"hold,omitempty"`
}

// Held is the hold that stands at now, if any: one whose window has started
// again does not.
func (s State) Held(now time.Time) (Hold, bool) {
	if s.Hold == nil || !now.Before(s.Hold.Until) {
		return Hold{}, false
	}
	return *s.Hold, true
}

// Decide sets s.Hold from the windows and the limits at now. Of the windows
// that hold, the one that holds the longest is kept.
func (s *State) Decide(l Limits, now time.Time) {
	s.Hold = nil
	for _, name := range sortedKeys(s.Windows) {
		w := s.Windows[name]
		if !now.Before(w.ResetsAt) {
			continue // started again since: what it said is old
		}
		limit, known := l[name]
		var h Hold
		switch {
		case w.Status == "rejected":
			h = Hold{Window: name, Utilization: w.Utilization, Until: w.ResetsAt}
		case known && w.Utilization >= float64(limit)/100:
			h = Hold{Window: name, Utilization: w.Utilization, Limit: limit, Until: w.ResetsAt}
		default:
			continue
		}
		if s.Hold == nil || h.Until.After(s.Hold.Until) {
			s.Hold = &h
		}
	}
}

// Read reads File in the state directory dir. No file is a State with
// nothing in it.
func Read(dir string) (State, error) {
	var s State
	b, err := os.ReadFile(filepath.Join(dir, File))
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return State{}, errors.New(File + ": " + err.Error())
	}
	if s.Form < form {
		return State{}, nil
	}
	if s.Models == nil {
		// Written by a cage that did not look for them: the streams it
		// read are read again. A window it kept by another name may be
		// that of a model named with the extra place: it comes back from
		// the streams, as whose it is.
		s.Scanned = time.Time{}
		maps.DeleteFunc(s.Windows, func(name string, _ Window) bool { return name != FiveHour && name != SevenDay })
	}
	return s, nil
}

// Write writes s to File in dir, whole or not at all.
func Write(dir string, s State) error {
	s.Form = form
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+File+".*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(dir, File))
}

// Line says, in a line for cage task list and the log, how the windows
// stand: the hold if one stands, else "".
func (s State) Line(now time.Time) string {
	h, ok := s.Held(now)
	if !ok {
		return ""
	}
	return "usage: cage holds every agent: " + h.String() + "; it starts them again then"
}

func sortedKeys[V any](m map[string]V) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}
