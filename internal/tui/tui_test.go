package tui

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/yagihash/cage/internal/state"
	"github.com/yagihash/cage/internal/tui/source"
)

func snapshot() Snapshot {
	at := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	return Snapshot{
		At:    at,
		Alive: true,
		Run: source.Parts{
			Up: source.Up{Started: at, PID: 42, Version: "0.9.3"},
			Parts: map[string]source.Part{
				"gate":  {Last: source.Record{Time: at, Msg: "reported"}, LastProblem: source.Record{Time: at, Level: "ERROR", Msg: "cannot read"}},
				"proxy": {Last: source.Record{Time: at, Msg: "listening"}},
			},
		},
		Tasks: []state.Task{
			{Name: "00002-wise-owl", Title: "Pick a store", State: state.DesignQuestion, Question: "SQLite or files?"},
			{Name: "00001-fond-firefly", Title: "Write the README", State: state.Running},
		},
		Selected: "00002-wise-owl",
		Events:   []source.Event{{Kind: "text", Text: "Reading the code."}, {Kind: "tool", Text: "Bash go test ./..."}, {Kind: "result", Text: "success"}},
	}
}

func TestRender(t *testing.T) {
	out := Render(snapshot(), "00002-wise-owl", 100, 20)
	lines := strings.Split(out, "\n")
	if len(lines) != 20 {
		t.Errorf("%d lines, want 20", len(lines))
	}
	for i, l := range lines {
		if w := lipgloss.Width(l); w > 100 {
			t.Errorf("line %d is %d wide", i, w)
		}
	}
	plain := ansi.Strip(out)
	for _, want := range []string{"cage up 0.9.3 running since", "(pid 42)", "! 00002-wise-owl design_question", "waits for you: SQLite or files?", "» Reading the code.", "$ Bash go test ./...", "= success", "proxy", "ERROR", "cannot read", "q quit"} {
		if !strings.Contains(plain, want) {
			t.Errorf("no %q in:\n%s", want, plain)
		}
	}
	// proxy comes before gate, as cage up starts them.
	if strings.Index(plain, "proxy ") > strings.Index(plain, "gate  ") {
		t.Errorf("parts out of order:\n%s", plain)
	}
}

func TestRenderStates(t *testing.T) {
	for name, c := range map[string]struct {
		edit func(*Snapshot)
		want string
	}{
		"no run":      {func(s *Snapshot) { s.Run = source.Parts{} }, "no cage up has run yet"},
		"stopped":     {func(s *Snapshot) { s.Run.Up.Stopped = s.At }, "cage up stopped at"},
		"gone":        {func(s *Snapshot) { s.Alive = false }, "pid 42 is gone"},
		"no tasks":    {func(s *Snapshot) { s.Tasks = nil }, "no open task"},
		"no run yet":  {func(s *Snapshot) { s.Events = nil }, "no developer run yet"},
		"other task":  {func(s *Snapshot) { s.Selected = "00001-fond-firefly" }, "reading…"},
		"tiny screen": {func(s *Snapshot) {}, "cage"},
	} {
		s := snapshot()
		c.edit(&s)
		w, h := 100, 20
		if name == "tiny screen" {
			w, h = 10, 3
		}
		if out := ansi.Strip(Render(s, "00002-wise-owl", w, h)); !strings.Contains(out, c.want) {
			t.Errorf("%s: no %q in:\n%s", name, c.want, out)
		}
	}
}

func TestOpenTasks(t *testing.T) {
	got := open([]state.Task{
		{Name: "a", State: state.Running},
		{Name: "b", State: state.Merged},
		{Name: "c", State: state.ReviewStuck},
		{Name: "d", State: state.Waiting},
		{Name: "e", State: state.Cancelled},
	})
	var names []string
	for _, t := range got {
		names = append(names, t.Name)
	}
	if strings.Join(names, ",") != "c,a,d" {
		t.Errorf("open = %v", names)
	}
}

// The keys move the selection and load its events; q quits; one chain of
// ticks runs whatever the keys do.
func TestModel(t *testing.T) {
	var asked []string
	m := NewModel(func(sel string) Snapshot {
		asked = append(asked, sel)
		s := snapshot()
		s.Selected = sel
		return s
	}, time.Hour)
	run := func(c tea.Cmd) []tea.Msg {
		if c == nil {
			return nil
		}
		msg := c()
		if b, ok := msg.(tea.BatchMsg); ok {
			var out []tea.Msg
			for _, c := range b {
				if c != nil {
					out = append(out, c())
				}
			}
			return out
		}
		return []tea.Msg{msg}
	}
	var model tea.Model = m
	first := run(model.Init())
	// The first snapshot: a tick is asked for (not run: an hour), and the
	// first task is selected and read.
	model, cmd := model.Update(first[0])
	if model.(Model).selected != "00002-wise-owl" || cmd == nil {
		t.Fatalf("selected %q", model.(Model).selected)
	}
	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	if model.(Model).selected != "00001-fond-firefly" {
		t.Errorf("down: %q", model.(Model).selected)
	}
	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	if model.(Model).selected != "00001-fond-firefly" {
		t.Errorf("down at the end: %q", model.(Model).selected)
	}
	model, _ = model.Update(tea.KeyPressMsg{Code: 'k', Text: "k"})
	if model.(Model).selected != "00002-wise-owl" {
		t.Errorf("k: %q", model.(Model).selected)
	}
	// A load a key asked for asks for no tick.
	if _, cmd := model.Update(snapMsg{snap: snapshot(), tick: false}); cmd != nil {
		if msgs := run(cmd); len(msgs) > 0 {
			t.Errorf("a key's load asked for %v", msgs)
		}
	}
	if _, cmd := model.Update(tea.KeyPressMsg{Code: 'q', Text: "q"}); cmd == nil || cmd() != tea.Quit() {
		t.Error("q does not quit")
	}
	if !strings.Contains(ansi.Strip(model.View().Content), "Pick a store") {
		t.Error("the view does not draw the snapshot")
	}
}

func TestLoader(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st := filepath.Join(dir, "state")
	s, err := state.Open(st, filepath.Join(st, "tasks"))
	if err != nil {
		t.Fatal(err)
	}
	tk, err := s.Add(ctx, "t", "")
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	log := filepath.Join(dir, "up.log")
	line := "time=2026-12-05T10:00:00Z level=INFO msg=\"cage up started\" component=up version=dev pid=" + strconv.Itoa(os.Getpid()) + "\n"
	if err := os.WriteFile(log, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	ld := NewLoader(st, log, 5)
	defer ld.Close()
	got := ld.Load(ctx, tk.Name)
	if got.TasksErr != nil || len(got.Tasks) != 1 || !got.Alive || got.Run.Up.PID != os.Getpid() || got.Selected != tk.Name || got.EventsErr != nil {
		t.Errorf("snapshot = %+v", got)
	}
}
