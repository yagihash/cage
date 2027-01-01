package cli

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
)

// devStream is what the lines of a developer's stream (stream-json, one
// event a line) say so far of its turns and of what it has in the
// background. A run has more than one turn when a background task's end
// wakes claude in it.
type devStream struct {
	// last is the last result event, the end of a turn.
	last  result
	found bool
	// live is the kinds of the background tasks that run now, as the last
	// background_tasks_changed lists them.
	live []string
}

// agentTask is the kind of a subagent in the background.
const agentTask = "local_agent"

// add takes the next line.
func (s *devStream) add(line []byte) {
	var e struct {
		Type    string `json:"type"`
		Subtype string `json:"subtype"`
		// Parent is set on the messages of a subagent.
		Parent string `json:"parent_tool_use_id"`
		Tasks  []struct {
			Type string `json:"task_type"`
		} `json:"tasks"`
	}
	// The error is not looked at: a field of another type leaves the rest
	// read, and a line that is not JSON leaves no type.
	_ = json.Unmarshal(line, &e)
	switch e.Type {
	case "result":
		var r result
		if json.Unmarshal(line, &r) != nil {
			return
		}
		r.stoppedBefore = s.found && (s.last.stoppedBefore || s.last.Structured == nil && !s.last.IsError)
		r.leftBehind = len(s.live) > 0
		s.last, s.found = r, true
	case "system":
		// Of the system events after a result, only init begins a turn: the
		// others tell of the background tasks.
		switch e.Subtype {
		case "init":
			s.last.wentOn = s.found
		case "background_tasks_changed":
			s.live = s.live[:0]
			for _, t := range e.Tasks {
				s.live = append(s.live, t.Type)
			}
			// A list that comes just after the result counts as well, so
			// that what onlyWaits stops is never taken for a plain wait.
			if s.found && !s.last.wentOn && len(s.live) > 0 {
				s.last.leftBehind = true
			}
		}
	case "assistant", "user":
		if e.Parent == "" {
			s.last.wentOn = s.found
		}
	}
}

// onlyWaits reports whether the run has ended its turn and lives only for
// its background commands. The pause hook does not come to such a run: it
// uses no tool until one of them ends. One with nothing in the background
// is about to end of itself, and is not one. Nor is one with a subagent: the
// hook stops a subagent at the end of its tool, and that wakes the
// developer, which the hook then stops as well.
func (s *devStream) onlyWaits() bool {
	if !s.found || s.last.wentOn || len(s.live) == 0 {
		return false
	}
	for _, kind := range s.live {
		if kind == agentTask {
			return false
		}
	}
	return true
}

// devStreamTail reads a stream that is still being written, each time from
// where it left off.
type devStreamTail struct {
	devStream
	offset int64
}

// read takes the whole lines written to path since the last read.
func (t *devStreamTail) read(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := f.Seek(t.offset, io.SeekStart); err != nil {
		return err
	}
	br := bufio.NewReader(f)
	for {
		line, err := br.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			return nil // a line half written is read again, whole
		}
		if err != nil {
			return err
		}
		t.offset += int64(len(line))
		t.add(bytes.TrimSpace(line))
	}
}
