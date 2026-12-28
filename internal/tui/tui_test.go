package tui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/yagihash/cage/internal/quota"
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
	out := Render(snapshot(), "00002-wise-owl", "↑/↓ select   q quit", 100, 20)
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
	for _, want := range []string{"cage up 0.9.3 running since", "(pid 42)", "Waits for you: SQLite or files?", "» Reading the code.", "$ Bash go test ./...", "= success", "proxy", "ERROR", "cannot read", "q quit"} {
		if !strings.Contains(plain, want) {
			t.Errorf("no %q in:\n%s", want, plain)
		}
	}
	// The list says the state in words, in groups with headings, and
	// what a task asks under it.
	if !regexp.MustCompile(`(?s)Needs you 1 +│[^\n]*\n +question +00002 +Pick a store +│[^\n]*\n +SQLite or files\? +│.*At work 1 +│[^\n]*\n +running +00001 +Write the README`).MatchString(plain) {
		t.Errorf("the list has no groups or states:\n%s", plain)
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
		"stopped":     {func(s *Snapshot) { s.Run.Up.Stopped = s.At }, "cage up 0.9.3 stopped at"},
		"gone":        {func(s *Snapshot) { s.Alive = false }, "pid 42 is gone"},
		"no pid":      {func(s *Snapshot) { s.Run.Up.PID = 0 }, "whether it runs is not known"},
		"another day": {func(s *Snapshot) { s.Run.Up.Started = time.Now().AddDate(0, 0, -2) }, time.Now().AddDate(0, 0, -2).Format("01-02 ")},
		"log error":   {func(s *Snapshot) { s.RunErr = os.ErrPermission }, "permission denied"},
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
		if out := ansi.Strip(Render(s, "00002-wise-owl", "", w, h)); !strings.Contains(out, c.want) {
			t.Errorf("%s: no %q in:\n%s", name, c.want, out)
		}
	}
}

func TestOpenTasks(t *testing.T) {
	got := open([]state.Task{
		{Name: "a", State: state.Running},
		{Name: "b", State: state.Merged},
		{Name: "c", State: state.ReviewStuck},
		{Name: "d", State: state.Waiting, Position: 2},
		{Name: "e", State: state.Cancelled},
		{Name: "f", State: state.Waiting},
		{Name: "g", State: state.Waiting, Position: 1},
		{Name: "h", State: state.PROpen},
	})
	var names []string
	for _, t := range got {
		names = append(names, t.Name)
	}
	// Those that need the user, those at work, then the queue in its order.
	if strings.Join(names, ",") != "c,a,h,g,d,f" {
		t.Errorf("open = %v", names)
	}
}

// A part whose last record is its problem says it once.
func TestRenderPartSaysItsProblemOnce(t *testing.T) {
	s := snapshot()
	at := s.At
	s.Run.Parts["proxy"] = source.Part{Last: source.Record{Time: at, Msg: "upstream failed"}, LastProblem: source.Record{Time: at, Level: "WARN", Msg: "upstream failed"}}
	out := ansi.Strip(Render(s, "00002-wise-owl", "", 100, 20))
	if n := strings.Count(out, "upstream failed"); n != 1 || !strings.Contains(out, "WARN upstream failed") {
		t.Errorf("%d times:\n%s", n, out)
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
	}, time.Hour, nil)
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

// When the selected task ends, the one now at its place is selected; a
// load for a task no longer selected is dropped.
func TestModelSelectionFollows(t *testing.T) {
	m := NewModel(func(string) Snapshot { return Snapshot{} }, time.Hour, nil)
	m.selected = "00002-wise-owl"
	s := snapshot()
	var model tea.Model
	model, _ = m.Update(snapMsg{snap: s})
	s.Tasks = s.Tasks[1:] // 00002 merged
	s.Selected = "00002-wise-owl"
	model, cmd := model.Update(snapMsg{snap: s})
	if model.(Model).selected != "00001-fond-firefly" || cmd == nil {
		t.Errorf("selected %q after it ended", model.(Model).selected)
	}
	stale := snapshot()
	stale.Selected = "00002-wise-owl"
	stale.Events = nil
	model, _ = model.Update(snapMsg{snap: stale})
	if len(model.(Model).snap.Tasks) != 1 {
		t.Error("a stale load replaced the newer one")
	}
}

// The task list scrolls to the selected task.
func TestRenderScrolls(t *testing.T) {
	s := snapshot()
	s.Tasks = nil
	for i := range 30 {
		s.Tasks = append(s.Tasks, state.Task{Name: "task-" + strconv.Itoa(i), State: state.Waiting})
	}
	out := ansi.Strip(Render(s, "task-29", "", 100, 12))
	if !strings.Contains(out, "task-29") || strings.Contains(out, "task-0 ") {
		t.Errorf("not scrolled:\n%s", out)
	}
}

// A stream that has not changed is not read again.
func TestLoaderKeepsUnchangedEvents(t *testing.T) {
	dir := t.TempDir()
	st := filepath.Join(dir, "state")
	if err := os.MkdirAll(filepath.Join(st, "sessions"), 0o700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(st, "sessions", "t-20261205T010000.000000000Z.jsonl")
	if err := os.WriteFile(p, []byte(`{"type":"result","subtype":"success"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ld := NewLoader(st, filepath.Join(dir, "up.log"), 5)
	defer ld.Close()
	first, err := ld.readEvents("t")
	if err != nil || len(first) != 1 {
		t.Fatalf("events %v %v", first, err)
	}
	ld.events = []source.Event{{Kind: "text", Text: "kept"}}
	if again, _ := ld.readEvents("t"); again[0].Text != "kept" {
		t.Error("an unchanged stream was read again")
	}
	if err := os.WriteFile(p, []byte(`{"type":"result","subtype":"error_max_turns"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if now, _ := ld.readEvents("t"); now[0].Text != "error_max_turns" {
		t.Errorf("a changed stream was not read: %v", now)
	}
}

// cage up's screen: Ctrl-C stops cage up and says so; q does not quit it.
func TestModelOfCageUp(t *testing.T) {
	stops := 0
	var model tea.Model = NewModel(func(string) Snapshot { return Snapshot{} }, time.Hour, func() { stops++ })
	if _, cmd := model.Update(tea.KeyPressMsg{Code: 'q', Text: "q"}); cmd != nil {
		t.Error("q does something on cage up's screen")
	}
	model, cmd := model.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	if stops != 1 || cmd != nil {
		t.Errorf("ctrl+c: %d stops, cmd %v", stops, cmd)
	}
	if !strings.Contains(ansi.Strip(model.View().Content), "ctrl+c stops them now") {
		t.Error("the screen does not say it stops")
	}
	model.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	if stops != 2 {
		t.Errorf("%d stops", stops)
	}
}

func TestModelHelpAfterTwoStops(t *testing.T) {
	m := NewModel(func(string) Snapshot { return Snapshot{} }, time.Hour, func() {})
	m.stops = 2
	if !strings.Contains(m.help(), "stopping the developers now") {
		t.Errorf("help = %q", m.help())
	}
	if _, cmd := m.Update(tea.KeyPressMsg{Code: 'z', Mod: tea.ModCtrl}); cmd == nil || cmd() != tea.Suspend() {
		t.Error("ctrl+z does not suspend")
	}
}

// The tasks' states and titles start in the same column whatever the
// names' and states' lengths.
func TestRenderTaskColumns(t *testing.T) {
	s := snapshot()
	s.Tasks = []state.Task{
		{Name: "00184-mighty-donkey", Title: "First", State: state.DesignQuestion},
		{Name: "00185-tawny-rabbit", Title: "Second", State: state.Running},
		{Name: "00181-topaz-hamster", Title: "Third", State: state.Waiting},
	}
	out := ansi.Strip(Render(s, "00185-tawny-rabbit", "", 160, 20))
	var numbers, titles []int
	for _, l := range strings.Split(out, "\n") {
		for _, tk := range s.Tasks {
			if n, _, _ := strings.Cut(tk.Name, "-"); strings.Contains(l, n+"  "+tk.Title) {
				numbers = append(numbers, strings.Index(l, n))
				titles = append(titles, strings.Index(l, tk.Title))
			}
		}
	}
	if len(numbers) != 3 || slices.Max(numbers) != slices.Min(numbers) || slices.Max(titles) != slices.Min(titles) {
		t.Errorf("columns: numbers at %v, titles at %v in:\n%s", numbers, titles, out)
	}
	for _, word := range []string{"question", "running", "queued"} {
		if !strings.Contains(out, word) {
			t.Errorf("no %q in:\n%s", word, out)
		}
	}
}

func pullsSnapshot() Snapshot {
	s := snapshot()
	s.PullsAt = time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	s.Pulls = []state.OpenPull{
		{Task: "00001-fond-firefly", Number: 8, Title: "Write the README", Draft: true, URL: "https://github.com/o/r/pull/8"},
		{Task: "00002-wise-owl", Number: 9, Title: "Pick a store\x1b[31m", URL: "https://github.com/o/r/pull/9"},
		{Task: "00002-wise-owl", Number: 10, Title: "bad link", URL: "javascript:alert(1)"},
		{Task: "00002-wise-owl", Number: 11, Title: "c1", URL: "https://github.com/o/r/pull/11\u009c"},
	}
	return s
}

func TestRenderPullsAreLinksAndDraftsSayIt(t *testing.T) {
	out := Render(pullsSnapshot(), "00002-wise-owl", "", 120, 24)
	plain := ansi.Strip(out)
	for _, want := range []string{"Pull requests 4  as of ", "#8 draft Write the README", "#9 Pick a store", "› #9"} {
		if !strings.Contains(plain, want) {
			t.Errorf("no %q in:\n%s", want, plain)
		}
	}
	if !strings.Contains(out, ansi.SetHyperlink("https://github.com/o/r/pull/8")) || !strings.Contains(out, ansi.SetHyperlink("https://github.com/o/r/pull/9")) {
		t.Errorf("no link in:\n%q", out)
	}
	if strings.Contains(out, "javascript:") || strings.Contains(out, "pull/11") {
		t.Error("a link that is not GitHub's, or has a control character, was made")
	}
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(ansi.Strip(l), "#9 Pick") && strings.Contains(l, "\x1b[31m") {
			t.Errorf("a title's escape sequence reached the screen: %q", l)
		}
	}
	// The order is the one written, whatever is selected.
	if strings.Index(plain, "#8") > strings.Index(plain, "#9") {
		t.Errorf("the pull requests were reordered:\n%s", plain)
	}
	for i, l := range strings.Split(out, "\n") {
		if w := lipgloss.Width(l); w > 120 {
			t.Errorf("line %d is %d wide", i, w)
		}
	}
}

func TestRenderPullsFitAndSayWhenThereAreMore(t *testing.T) {
	s := pullsSnapshot()
	for i := 20; i < 40; i++ {
		s.Pulls = append(s.Pulls, state.OpenPull{Task: "00001-fond-firefly", Number: i, Title: "t", URL: "https://github.com/o/r/pull/" + strconv.Itoa(i)})
	}
	out := Render(s, "00002-wise-owl", "", 100, 18)
	if lines := strings.Split(out, "\n"); len(lines) != 18 {
		t.Errorf("%d lines, want 18", len(lines))
	}
	if !strings.Contains(ansi.Strip(out), "more") {
		t.Errorf("no count of the rest in:\n%s", ansi.Strip(out))
	}
}

func TestLoaderReadsThePullsOfOpenTasksOnly(t *testing.T) {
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
	ld := NewLoader(st, filepath.Join(dir, "up.log"), 5)
	defer ld.Close()
	// None written yet is no error.
	if got := ld.Load(ctx, ""); got.PullsErr != nil || len(got.Pulls) != 0 {
		t.Fatalf("no file: %+v", got)
	}
	err = state.WriteOpenPulls(st, state.OpenPulls{At: time.Now(), Pulls: []state.OpenPull{
		{Task: tk.Name, Number: 1, Title: "x", URL: "https://github.com/o/r/pull/1"},
		{Task: "gone", Number: 2, Title: "y"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	got := ld.Load(ctx, "")
	if got.PullsErr != nil || len(got.Pulls) != 1 || got.Pulls[0].Number != 1 || got.PullsAt.IsZero() {
		t.Errorf("pulls = %+v, err %v", got.Pulls, got.PullsErr)
	}
	os.WriteFile(filepath.Join(st, state.PullsFile), []byte("{"), 0o600)
	if got := ld.Load(ctx, ""); got.PullsErr == nil {
		t.Error("a broken file is no error")
	}
}

// The pull requests are a pane at the top of the right column, tall enough
// for all of them when the screen is, and the detail of the task keeps its
// rows below.
func TestRenderPullsPaneIsAtTheTopOfTheRightColumn(t *testing.T) {
	s := snapshot()
	for i := 1; i <= 12; i++ {
		s.Pulls = append(s.Pulls, state.OpenPull{Task: "00001-fond-firefly", Number: 100 + i, Title: "title", URL: "https://github.com/o/r/pull/" + strconv.Itoa(100+i)})
	}
	pr := regexp.MustCompile(`#1(0[1-9]|1[0-2]) title`)
	out := ansi.Strip(Render(s, "00002-wise-owl", "", 120, 50)) // rows enough for all of them
	shown, first, detail := 0, -1, -1
	for i, l := range strings.Split(out, "\n") {
		left, right, ok := strings.Cut(l, "│")
		if !ok {
			continue
		}
		if pr.MatchString(left) {
			t.Errorf("a pull request in the left column: %q", l)
		}
		if pr.MatchString(right) {
			shown++
			if first < 0 {
				first = i
			}
		}
		if strings.Contains(right, "Pick a store") && detail < 0 {
			detail = i
		}
	}
	if shown != 12 {
		t.Errorf("%d of 12 pull requests shown:\n%s", shown, out)
	}
	if first < 0 || detail < first {
		t.Errorf("the pull requests (line %d) are not above the detail (line %d)", first, detail)
	}
}

// With more pull requests than rows the window moves just far enough to show
// the selected task's, and the last line counts those out of view; the detail
// keeps its rows. A short screen has no pane, and a broken file is said.
func TestRenderPullsPaneWindowAndLimits(t *testing.T) {
	s := snapshot()
	for i := 1; i <= 30; i++ {
		task := "00001-fond-firefly"
		if i == 25 {
			task = "00002-wise-owl" // the selected one's, far down
		}
		s.Pulls = append(s.Pulls, state.OpenPull{Task: task, Number: 100 + i, Title: "title", URL: "https://github.com/o/r/pull/" + strconv.Itoa(100+i)})
	}
	out := ansi.Strip(Render(s, "00002-wise-owl", "", 120, 30))
	if !strings.Contains(out, "› #125 title") || !strings.Contains(out, "more") {
		t.Errorf("the selected task's pull request is not in view:\n%s", out)
	}
	if !strings.Contains(out, "Pick a store") || !strings.Contains(out, "» Reading the code.") {
		t.Errorf("the detail lost its rows:\n%s", out)
	}
	if lines := strings.Split(out, "\n"); len(lines) != 30 {
		t.Errorf("%d lines, want 30", len(lines))
	}
	// A screen too short for a pane and the detail: no pane.
	if short := ansi.Strip(Render(s, "00002-wise-owl", "", 120, 14)); strings.Contains(short, "pull requests") {
		t.Errorf("a pane on a short screen:\n%s", short)
	}
	s.PullsErr = errors.New("pulls.json: broken")
	if out := ansi.Strip(Render(s, "00002-wise-owl", "", 120, 30)); !strings.Contains(out, "pull requests: pulls.json: broken") {
		t.Errorf("the error is not said:\n%s", out)
	}
}

// At any size, no line is wider than the screen, there are as many lines as
// rows, the help is on the last, and the selected task is drawn.
func TestRenderFitsAnySize(t *testing.T) {
	s := pullsSnapshot()
	s.Run.Parts["review"] = source.Part{Last: source.Record{Time: s.At, Msg: "reviewed"}}
	s.Tasks[0].Question = "Read https://github.com/o/r/pull/123456/files#diff-0123456789abcdef0123456789abcdef first?"
	s.Events = append(s.Events, source.Event{Kind: "tool", Text: "ReadXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXX"})
	for i := range 3 {
		s.Tasks = append(s.Tasks, state.Task{Name: fmt.Sprintf("0010%d-late-owl", i), Title: "Later", State: state.Waiting, Position: 100 + i})
	}
	for _, sel := range []string{"00002-wise-owl", "00102-late-owl"} {
		for w := 8; w <= 160; w += 7 {
			for h := 1; h <= 30; h++ {
				out := Render(s, sel, "q quit", w, h)
				lines := strings.Split(out, "\n")
				if len(lines) != h {
					t.Fatalf("%dx%d: %d lines", w, h, len(lines))
				}
				for i, l := range lines {
					if lw := lipgloss.Width(l); lw > w {
						t.Fatalf("%dx%d: line %d is %d wide: %q", w, h, i, lw, ansi.Strip(l))
					}
				}
				if h >= 4 && w >= 10 && !strings.Contains(ansi.Strip(lines[h-1]), "q quit") {
					t.Fatalf("%dx%d: no help on the last line:\n%s", w, h, ansi.Strip(out))
				}
				if h >= 6 && w >= 40 && !strings.Contains(ansi.Strip(out), sel[:5]) && !strings.Contains(ansi.Strip(out), "Later") {
					t.Fatalf("%dx%d: %s is not drawn:\n%s", w, h, sel, ansi.Strip(out))
				}
			}
		}
	}
}

// A short list shows the selected task, even with a line below it.
func TestRenderShortListShowsTheSelected(t *testing.T) {
	s := snapshot()
	lines := taskLines(s, "00002-wise-owl", 60, 1)
	if !strings.Contains(ansi.Strip(lines[0]), "Pick a store") {
		t.Errorf("%q", ansi.Strip(lines[0]))
	}
}

// The detail shows a question whole, a long word too, and yellow from its
// label on.
func TestRenderQuestionWhole(t *testing.T) {
	s := snapshot()
	url := "https://github.com/o/r/pull/123456/files#diff-abcdef"
	s.Tasks[0].Question = "See " + url
	out := detailLines(s, "00002-wise-owl", 30, 20)
	joined := ""
	for _, l := range out {
		joined += strings.TrimRight(ansi.Strip(l), " ")
	}
	if !strings.Contains(joined, url) {
		t.Errorf("the question is cut:\n%s", strings.Join(out, "\n"))
	}
	for _, l := range out {
		if strings.Contains(l, "Waits for you:") && !strings.Contains(l, "\x1b[m\x1b[33m") {
			t.Errorf("the rest of the first line is not yellow: %q", l)
		}
	}
}

// Queue places of three digits keep the titles in a column, and a narrow
// list keeps room for the titles.
func TestRenderTaskColumnsWiden(t *testing.T) {
	s := snapshot()
	s.Tasks = []state.Task{
		{Name: "00001-a", Title: "First", State: state.Waiting, Position: 9},
		{Name: "00002-b", Title: "Second", State: state.Waiting, Position: 100},
	}
	out := ansi.Strip(Render(s, "00001-a", "", 160, 20))
	col := func(s string) int {
		i := strings.Index(out, s)
		if i < 0 {
			return -1
		}
		return i - strings.LastIndex(out[:i], "\n")
	}
	if a, b := col("00001  First"), col("00002  Second"); a < 0 || a != b {
		t.Errorf("titles not in a column:\n%s", out)
	}
	if narrow := ansi.Strip(Render(s, "00001-a", "", 60, 20)); !strings.Contains(narrow, "Second") {
		t.Errorf("narrow:\n%s", narrow)
	}
}

// A task whose developer waits for CI says so in the list and the detail.
func TestRenderSaysATaskWaitsForCI(t *testing.T) {
	s := snapshot()
	s.Tasks[1].State = state.PROpen
	s.Tasks[1].CIHeads = map[int]string{7: "h"}
	s.Tasks[1].CISince = s.At
	s.Selected = "00001-fond-firefly"
	out := ansi.Strip(Render(s, "00001-fond-firefly", "", 120, 20))
	if !regexp.MustCompile(`CI +00001 +Write the README`).MatchString(out) || !strings.Contains(out, "ended to wait for CI at") {
		t.Errorf("no CI wait in:\n%s", out)
	}
}

// The task in the extra place says so, and the model it was given with it.
func TestRenderSaysTheExtraPlaceAndItsModel(t *testing.T) {
	s := snapshot()
	s.Selected = "00001-fond-firefly"
	for model, want := range map[string]string{"": "In the extra place: runs", "fable": "In the extra place, on fable: runs"} {
		s.Tasks[1].Extra, s.Tasks[1].ExtraModel = true, model
		if out := ansi.Strip(Render(s, "00001-fond-firefly", "", 120, 20)); !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
}

// The task in the extra place says that it waits for its model's usage
// limit, until when, and how to run it now, as the Loader reads it.
func TestTheScreenSaysTheHoldOfTheExtraPlacesModel(t *testing.T) {
	st := t.TempDir()
	until := time.Now().Add(time.Hour)
	if err := quota.Write(st, quota.State{Models: map[string]quota.ModelReport{
		"fable scope:s1": {Asked: "fable", Scope: "s1", Window: quota.Window{Status: "rejected", ResetsAt: until}},
	}}); err != nil {
		t.Fatal(err)
	}
	ld := NewLoader(st, filepath.Join(st, "up.log"), 5)
	defer ld.Close()
	for model, held := range map[string]bool{"": false, "opus": false, "fable": true} {
		s := snapshot()
		s.Selected = "00001-fond-firefly"
		s.Tasks[1].Extra, s.Tasks[1].ExtraModel = true, model
		if s.ModelHold, s.UsageErr = ld.modelHold(s.Tasks, time.Now()); s.UsageErr != nil {
			t.Fatal(s.UsageErr)
		}
		out := ansi.Strip(Render(s, s.Selected, "", 160, 20))
		for _, want := range []string{"Waits until " + until.Local().Format(time.DateTime) + ": the usage limit of fable is used up", "cage task extra 00001-fond-firefly runs it"} {
			if strings.Contains(out, want) != held {
				t.Errorf("on %q, %q said: %v, want %v:\n%s", model, want, !held, held, out)
			}
		}
		if out := ansi.Strip(Render(s, "00002-wise-owl", "", 160, 20)); strings.Contains(out, "usage limit") {
			t.Errorf("another task says it waits:\n%s", out)
		}
	}
}

// A task that ended keeps its heads, but no longer waits for CI.
func TestRenderSaysNothingOfCIOnceATaskEnded(t *testing.T) {
	s := snapshot()
	s.Tasks[1].State = state.ReviewStuck
	s.Tasks[1].CIHeads = map[int]string{7: "h"}
	out := ansi.Strip(Render(s, "00001-fond-firefly", "", 120, 20))
	if strings.Contains(out, "wait for CI") || regexp.MustCompile(`CI +00001`).MatchString(out) {
		t.Errorf("a CI wait in:\n%s", out)
	}
}
