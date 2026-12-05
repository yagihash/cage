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
	tk, _ := s.Add(ctx, "first", "")
	if err := s.Start(ctx, tk.Name); err != nil {
		t.Fatal(err)
	}
	if err := s.AskDesign(ctx, tk.Name, "A or B?"); err != nil {
		t.Fatal(err)
	}
	s.Add(ctx, "second", "")
	s.Close()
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
	os.WriteFile(filepath.Join(dir, task+"-20261205T000000.000000000Z.jsonl"), []byte(`{"type":"result","subtype":"old"}`+"\n"), 0o600)
	os.WriteFile(filepath.Join(dir, task+"-20261205T010000.000000000Z.jsonl"), []byte(stream), 0o600)
	os.WriteFile(filepath.Join(dir, "00002-other-task-20261206T000000.000000000Z.jsonl"), []byte(`{"type":"result","subtype":"theirs"}`+"\n"), 0o600)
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

// Only the end of a long stream is read; its first line, cut, is not an
// event, and a long text is shortened.
func TestLatestEventsReadsTheEnd(t *testing.T) {
	dir := t.TempDir()
	task := "00001-fond-firefly"
	long := strings.Repeat("x", StreamTail)
	s := `{"type":"assistant","message":{"content":[{"type":"text","text":"` + long + `"}]}}` + "\n" +
		`{"type":"assistant","message":{"content":[{"type":"text","text":"` + strings.Repeat("y", maxEventText+5) + `"}]}}` + "\n"
	os.WriteFile(filepath.Join(dir, task+"-20261205T010000.000000000Z.jsonl"), []byte(s), 0o600)
	evs, err := LatestEvents(dir, task, 10)
	if err != nil || len(evs) != 1 {
		t.Fatalf("events: %d %v", len(evs), err)
	}
	if r := []rune(evs[0].Text); len(r) != maxEventText+1 || !strings.HasSuffix(evs[0].Text, "…") {
		t.Errorf("text of %d runes", len(r))
	}
}
