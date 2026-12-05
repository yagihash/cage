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

// StreamTail is how much of the end of a stream LatestEvents reads first.
// It reads more, up to maxStreamRead, while it finds fewer events than asked
// for: one tool's output can be a long line.
const StreamTail = 256 << 10

const maxStreamRead = 16 << 20

// LatestEvents reads the latest developer run of the task from sessionsDir
// (<task>-<time>.jsonl, the latest by name) and says its last n events, the
// newest last. A task with no run, or n of 0 or less, has none.
func LatestEvents(sessionsDir, task string, n int) ([]Event, error) {
	path, err := LatestStream(sessionsDir, task)
	if err != nil || path == "" {
		return nil, err
	}
	return ReadEvents(path, n)
}

// LatestStream is the path of the task's latest developer run in
// sessionsDir (<task>-<time>.jsonl, the latest by name), or "" when it has
// none.
func LatestStream(sessionsDir, task string) (string, error) {
	files, err := filepath.Glob(filepath.Join(sessionsDir, task+"-[0-9]*T*Z.jsonl"))
	if err != nil || len(files) == 0 {
		return "", err
	}
	sort.Strings(files) // the time in the name sorts as it reads
	return files[len(files)-1], nil
}

// ReadEvents reads the last n events of the stream at path, the newest
// last.
func ReadEvents(path string, n int) ([]Event, error) {
	if n <= 0 {
		return nil, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	for window := int64(StreamTail); ; window *= 4 {
		evs, all, err := tailEvents(f, st.Size(), window)
		if err != nil {
			return nil, err
		}
		if len(evs) >= n || all || window >= maxStreamRead {
			if len(evs) > n {
				evs = evs[len(evs)-n:]
			}
			return evs, nil
		}
	}
}

// tailEvents are the events of the last window bytes of a stream of size
// bytes, and whether that was all of it. A line cut by the window is not
// an event.
func tailEvents(f *os.File, size, window int64) ([]Event, bool, error) {
	from := max(size-window, 0)
	// One byte before the window: whether its first line is whole.
	start := max(from-1, 0)
	b, err := io.ReadAll(io.NewSectionReader(f, start, size-start))
	if err != nil {
		return nil, false, err
	}
	if from > 0 {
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
	return evs, from == 0, nil
}

// maxEventText is how much of a text or a tool's input an event keeps.
const maxEventText = 400

// events are the events of one line of a stream; a line that is not one
// (cut, or of a kind not shown) has none.
func events(line []byte) []Event {
	var e struct {
		Type string `json:"type"`
		// Parent is set on a subagent's messages: not the developer's own.
		Parent  *string `json:"parent_tool_use_id"`
		Subtype string  `json:"subtype"`
		IsError bool    `json:"is_error"`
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
	switch {
	case e.Type == "assistant" && e.Parent == nil:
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
	case e.Type == "result":
		how := e.Subtype
		if e.IsError {
			how += " (error)"
		}
		return []Event{{Kind: "result", Text: shorten(how)}}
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

// shorten is s cut to maxEventText runes, on one line, with its control
// characters replaced (Clean): the developer wrote it, and it is shown on
// the user's terminal.
func shorten(s string) string {
	s = strings.Join(strings.Fields(Clean(s)), " ")
	if r := []rune(s); len(r) > maxEventText {
		return string(r[:maxEventText]) + "…"
	}
	return s
}
