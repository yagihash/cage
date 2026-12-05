package source

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/yagihash/cage/internal/state"
)

// Tasks reads the tasks from the state store of stateDir, opening it for
// this read only and under its current name only (state.OpenCurrentReadOnly):
// a reader that held it open would keep cage up from moving an old store.
// A store that is not there yet is an error that is os.ErrNotExist.
func Tasks(ctx context.Context, stateDir string) ([]state.Task, error) {
	s, err := state.OpenCurrentReadOnly(stateDir)
	if err != nil {
		return nil, err
	}
	defer s.Close()
	return s.List(ctx)
}

// NeedsUser reports whether t waits for the user: a design question, or a
// review that did not converge.
func NeedsUser(t state.Task) bool {
	return t.State == state.DesignQuestion || t.State == state.ReviewStuck
}

// Event is one thing a developer did, from its stream (stream-json).
type Event struct {
	// Kind is text (what it wrote), tool (a tool it called) or result (how
	// the run ended).
	Kind string
	// Text is what it wrote; for a tool, the tool's name and what it was
	// given, shortened; for a result, how the run ended.
	Text string
}

// StreamTail is how much of the end of a stream LatestEvents reads.
const StreamTail = 256 << 10

// LatestEvents reads the latest developer run of the task from sessionsDir
// (<task>-<time>.jsonl, the latest by name) and says its last n events, the
// newest last. A task with no run has none.
func LatestEvents(sessionsDir, task string, n int) ([]Event, error) {
	files, err := filepath.Glob(filepath.Join(sessionsDir, task+"-[0-9]*T*Z.jsonl"))
	if err != nil || len(files) == 0 {
		return nil, err
	}
	sort.Strings(files) // the time in the name sorts as it reads
	f, err := os.Open(files[len(files)-1])
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	from := max(st.Size()-StreamTail, 0)
	b, err := io.ReadAll(io.NewSectionReader(f, from, st.Size()-from))
	if err != nil {
		return nil, err
	}
	if from > 0 { // the first line is cut: not an event
		if nl := bytes.IndexByte(b, '\n'); nl >= 0 {
			b = b[nl+1:]
		} else {
			b = nil
		}
	}
	var evs []Event
	for _, line := range bytes.Split(b, []byte("\n")) {
		evs = append(evs, events(line)...)
	}
	if len(evs) > n {
		evs = evs[len(evs)-n:]
	}
	return evs, nil
}

// maxEventText is how much of a text or a tool's input an event keeps.
const maxEventText = 400

// events are the events of one line of a stream; a line that is not one
// (cut, or of a kind not shown) has none.
func events(line []byte) []Event {
	var e struct {
		Type    string `json:"type"`
		Subtype string `json:"subtype"`
		IsError bool   `json:"is_error"`
		Message struct {
			Content []struct {
				Type  string          `json:"type"`
				Text  string          `json:"text"`
				Name  string          `json:"name"`
				Input json.RawMessage `json:"input"`
			} `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &e) != nil {
		return nil
	}
	switch e.Type {
	case "assistant":
		var evs []Event
		for _, c := range e.Message.Content {
			switch c.Type {
			case "text":
				if t := strings.TrimSpace(c.Text); t != "" {
					evs = append(evs, Event{Kind: "text", Text: shorten(t)})
				}
			case "tool_use":
				evs = append(evs, Event{Kind: "tool", Text: shorten(c.Name + " " + compact(c.Input))})
			}
		}
		return evs
	case "result":
		how := e.Subtype
		if e.IsError {
			how += " (error)"
		}
		return []Event{{Kind: "result", Text: how}}
	}
	return nil
}

// compact is a tool's input on one line.
func compact(in json.RawMessage) string {
	var b bytes.Buffer
	if json.Compact(&b, in) != nil {
		return string(in)
	}
	return b.String()
}

// shorten is s cut to maxEventText runes, on one line.
func shorten(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > maxEventText {
		return string(r[:maxEventText]) + "…"
	}
	return s
}
