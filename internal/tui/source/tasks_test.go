package source

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yagihash/cage/internal/state"
)

func TestTasks(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "state")
	if _, err := Tasks(ctx, dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("no store: %v", err)
	}
	s, err := state.Open(dir, filepath.Join(dir, "tasks"))
	if err != nil {
		t.Fatal(err)
	}
	tk, err := s.Add(ctx, "first", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Start(ctx, tk.Name); err != nil {
		t.Fatal(err)
	}
	if err := s.AskDesign(ctx, tk.Name, "A or B?"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Add(ctx, "second", ""); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	ts, err := Tasks(ctx, dir)
	if err != nil || len(ts) != 2 {
		t.Fatalf("tasks: %+v %v", ts, err)
	}
	needs := 0
	for _, tk := range ts {
		if NeedsUser(tk) {
			needs++
		}
	}
	if needs != 1 {
		t.Errorf("%d tasks need the user, want 1: %+v", needs, ts)
	}
}

const stream = `{"type":"system","subtype":"init","session_id":"s"}
{"type":"assistant","message":{"content":[{"type":"text","text":"Reading the code.\n\nNext, the tests."},{"type":"tool_use","name":"Bash","input":{"command":"go test ./...",  "description":"run"}}]}}
{"type":"user","message":{"content":[{"type":"tool_result","content":"ok"}]}}
{"type":"assistant","message":{"content":[{"type":"text","text":"  "}]}}
{"type":"result","subtype":"success","is_error":false,"session_id":"s"}
`

func TestLatestEvents(t *testing.T) {
	dir := t.TempDir()
	task := "00001-fond-firefly"
	if evs, err := LatestEvents(dir, task, 10); err != nil || evs != nil {
		t.Errorf("no run: %v %v", evs, err)
	}
	write(t, filepath.Join(dir, task+"-20261205T000000.000000000Z.jsonl"), `{"type":"result","subtype":"old"}`+"\n")
	write(t, filepath.Join(dir, task+"-20261205T010000.000000000Z.jsonl"), stream)
	write(t, filepath.Join(dir, "00002-other-task-20261206T000000.000000000Z.jsonl"), `{"type":"result","subtype":"theirs"}`+"\n")
	evs, err := LatestEvents(dir, task, 10)
	if err != nil {
		t.Fatal(err)
	}
	want := []Event{
		{"text", "Reading the code. Next, the tests."},
		{"tool", `Bash {"command":"go test ./...","description":"run"}`},
		{"result", "success"},
	}
	if len(evs) != len(want) {
		t.Fatalf("events = %+v", evs)
	}
	for i := range want {
		if evs[i] != want[i] {
			t.Errorf("event %d = %+v, want %+v", i, evs[i], want[i])
		}
	}
	if evs, _ := LatestEvents(dir, task, 1); len(evs) != 1 || evs[0].Kind != "result" {
		t.Errorf("last one: %+v", evs)
	}
}

func write(t *testing.T, path, s string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
}

// A long line (a tool's output) does not hide the events before it: more
// of the stream is read. A long text is shortened.
func TestLatestEventsReadsPastALongLine(t *testing.T) {
	dir := t.TempDir()
	task := "00001-fond-firefly"
	s := `{"type":"assistant","message":{"content":[{"type":"text","text":"before"}]}}` + "\n" +
		`{"type":"user","message":{"content":[{"type":"tool_result","content":"` + strings.Repeat("x", 2*StreamTail) + `"}]}}` + "\n" +
		`{"type":"assistant","message":{"content":[{"type":"text","text":"` + strings.Repeat("y", maxEventText+5) + `"}]}}` + "\n"
	write(t, filepath.Join(dir, task+"-20261205T010000.000000000Z.jsonl"), s)
	evs, err := LatestEvents(dir, task, 10)
	if err != nil || len(evs) != 2 || evs[0].Text != "before" {
		t.Fatalf("events: %+v %v", evs, err)
	}
	if r := []rune(evs[1].Text); len(r) != maxEventText+1 || !strings.HasSuffix(evs[1].Text, "…") {
		t.Errorf("text of %d runes", len(r))
	}
	if evs, err := LatestEvents(dir, task, 0); evs != nil || err != nil {
		t.Errorf("none asked for: %v %v", evs, err)
	}
}

// A first line that the window starts on exactly is whole, and is read;
// one the window cuts is not.
func TestLatestEventsWholeFirstLine(t *testing.T) {
	dir := t.TempDir()
	pre := `{"type":"assistant","message":{"content":[{"type":"text","text":"pre"}]}}` + "\n"
	first := `{"type":"assistant","message":{"content":[{"type":"text","text":"first"}]}}` + "\n"
	last := `{"type":"assistant","message":{"content":[{"type":"text","text":"last"}]}}` + "\n"
	path := filepath.Join(dir, "s.jsonl")
	write(t, path, pre+first+last)
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	size := int64(len(pre + first + last))
	evs, all, err := tailEvents(f, size, int64(len(first+last)))
	if err != nil || all || len(evs) != 2 || evs[0].Text != "first" {
		t.Errorf("a window on a line's start: %+v %v %v", evs, all, err)
	}
	evs, _, _ = tailEvents(f, size, int64(len(first+last)-1))
	if len(evs) != 1 || evs[0].Text != "last" {
		t.Errorf("a window that cuts a line: %+v", evs)
	}
}

// A subagent's messages are not the developer's, and what the developer
// wrote cannot drive the terminal.
func TestEventsSkipSubagentsAndCleanText(t *testing.T) {
	if evs := events([]byte(`{"type":"assistant","parent_tool_use_id":"t1","message":{"content":[{"type":"text","text":"sub"}]}}`)); evs != nil {
		t.Errorf("subagent: %+v", evs)
	}
	evs := events([]byte(`{"type":"assistant","parent_tool_use_id":null,"message":{"content":[{"type":"text","text":"a\u001b]52;c;eA==\u0007b"}]}}`))
	if len(evs) != 1 || strings.ContainsAny(evs[0].Text, "\x1b\x07") {
		t.Errorf("events = %q", evs)
	}
}
