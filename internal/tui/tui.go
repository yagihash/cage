// Package tui is cage's screen: the tasks
// and what needs the user on the left, what the selected task's developer
// does on the right, and the parts of cage up below. It is drawn from files
// only (package source), so that cage watch and cage up show the same.
package tui

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/yagihash/cage/internal/quota"
	"github.com/yagihash/cage/internal/state"
	"github.com/yagihash/cage/internal/tui/source"
)

// Snapshot is what the screen shows at one time.
type Snapshot struct {
	At time.Time
	// Run is what up.log says of the latest cage up, and Alive whether its
	// process runs. RunErr is why up.log could not be read.
	Run    source.Parts
	RunErr error
	Alive  bool
	// Tasks are the tasks still open, the ones that need the user first.
	Tasks    []state.Task
	TasksErr error
	// ModelHold is the hold of the task in the extra place for its model's
	// own usage limit, nil when there is none, and UsageErr why it could not
	// be read.
	ModelHold *quota.ModelHold
	UsageErr  error
	// Pulls are the open pull requests of the started tasks, drafts too, as
	// the dispatcher last wrote them (PullsAt), and PullsErr why they could
	// not be read. None written yet is no error.
	Pulls    []state.OpenPull
	PullsAt  time.Time
	PullsErr error
	// Events are the latest of the selected task's developer.
	Selected  string
	Events    []source.Event
	EventsErr error
}

// Loader reads a Snapshot from a project's files.
type Loader struct {
	StateDir string
	mu       sync.Mutex // the screen may load twice at once (a tick, a key)
	log      *source.Log
	// The events last read, and of which stream as it was then: a stream
	// that has not changed is not read again.
	stream streamKey
	events []source.Event
}

type streamKey struct {
	path string
	size int64
	mod  time.Time
}

// NewLoader reads the project whose state is in stateDir and whose log is
// upLog, rotated into upLog.1 to upLog.<keep>.
func NewLoader(stateDir, upLog string, keep int) *Loader {
	return &Loader{StateDir: stateDir, log: &source.Log{Path: upLog, Keep: keep}}
}

// eventsShown is how many of a developer's latest events a Snapshot has.
const eventsShown = 200

// Load reads the files now; selected is the task whose events it reads.
func (l *Loader) Load(ctx context.Context, selected string) Snapshot {
	l.mu.Lock()
	defer l.mu.Unlock()
	s := Snapshot{At: time.Now(), Selected: selected}
	// A log not read says nothing new: what was read before is kept.
	s.Run, s.RunErr = l.log.Read()
	s.Alive = s.Run.Up.Stopped.IsZero() && source.Alive(s.Run.Up.PID)
	ts, err := source.Tasks(ctx, l.StateDir)
	s.Tasks, s.TasksErr = open(ts), err
	s.Pulls, s.PullsAt, s.PullsErr = l.pulls(s.Tasks)
	s.ModelHold, s.UsageErr = l.modelHold(s.Tasks, s.At)
	if selected != "" {
		s.Events, s.EventsErr = l.readEvents(selected)
	}
	return s
}

// modelHold reads the hold of the task in the extra place, if one of the
// open tasks has it and a model.
func (l *Loader) modelHold(open []state.Task, now time.Time) (*quota.ModelHold, error) {
	i := slices.IndexFunc(open, func(t state.Task) bool { return t.ExtraModel != "" })
	if i < 0 {
		return nil, nil
	}
	q, err := quota.Read(l.StateDir)
	if err != nil {
		return nil, err
	}
	if h, held := q.HeldModel(open[i].ExtraModel, now); held {
		return &h, nil
	}
	return nil, nil
}

// pulls reads the open pull requests the dispatcher kept, of the tasks that
// are open. A task that ended since leaves its pull requests out.
func (l *Loader) pulls(open []state.Task) ([]state.OpenPull, time.Time, error) {
	p, err := state.ReadOpenPulls(l.StateDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, time.Time{}, nil
	}
	if err != nil {
		return nil, time.Time{}, err
	}
	var out []state.OpenPull
	for _, q := range p.Pulls {
		if slices.ContainsFunc(open, func(t state.Task) bool { return t.Name == q.Task }) {
			out = append(out, q)
		}
	}
	return out, p.At, nil
}

// readEvents reads the latest events of the task's developer, or keeps
// those of the last read when its stream has not changed since.
func (l *Loader) readEvents(task string) ([]source.Event, error) {
	path, err := source.LatestStream(filepath.Join(l.StateDir, "sessions"), task)
	if err != nil || path == "" {
		return nil, err
	}
	fi, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	key := streamKey{path, fi.Size(), fi.ModTime()}
	if key == l.stream {
		return l.events, nil
	}
	evs, err := source.ReadEvents(path, eventsShown)
	if err != nil {
		return nil, err
	}
	l.stream, l.events = key, evs
	return evs, nil
}

// Close lets the log go.
func (l *Loader) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.log.Close()
}

// open are the tasks that have not ended, in the order of the screen's
// groups: those that need the user, those at work, and those that wait,
// these by their place in the queue; within a group, in the order of the
// store.
func open(ts []state.Task) []state.Task {
	var out []state.Task
	for _, t := range ts {
		switch t.State {
		case state.Merged, state.Closed, state.Cancelled:
		default:
			out = append(out, t)
		}
	}
	slices.SortStableFunc(out, func(a, b state.Task) int {
		if ga, gb := groupOf(a), groupOf(b); ga != gb {
			return int(ga) - int(gb)
		}
		if a.State == state.Waiting && b.State == state.Waiting {
			return queued(a) - queued(b)
		}
		return 0
	})
	return out
}

// queued is a waiting task's place in the queue; one with none comes last.
func queued(t state.Task) int {
	if t.Position > 0 {
		return t.Position
	}
	return math.MaxInt
}

// Model is the screen as a Bubble Tea model.
type Model struct {
	load     func(selected string) Snapshot
	interval time.Duration
	// stop, when set, is what Ctrl-C does instead of quitting: the screen
	// is cage up's, and stops it; stops counts the presses.
	stop     func()
	stops    int
	snap     Snapshot
	selected string
	w, h     int
}

// NewModel is a screen that loads a snapshot with load every interval.
// With stop, it is cage up's: Ctrl-C calls stop, and the screen goes when
// it is quit from outside (Program.Quit). Without, it is cage watch's: q
// and Ctrl-C quit it.
func NewModel(load func(selected string) Snapshot, interval time.Duration, stop func()) Model {
	return Model{load: load, interval: interval, stop: stop}
}

// snapMsg is a snapshot loaded; one that a tick asked for asks for the
// next tick, so that there is one chain of ticks whatever the keys do.
type snapMsg struct {
	snap Snapshot
	tick bool
}

type tickMsg struct{}

func (m Model) loadCmd(tick bool) tea.Cmd {
	sel, load := m.selected, m.load
	return func() tea.Msg { return snapMsg{load(sel), tick} }
}

func (m Model) Init() tea.Cmd { return m.loadCmd(true) }

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case snapMsg:
		var cmds []tea.Cmd
		if msg.tick {
			cmds = append(cmds, tea.Tick(m.interval, func(time.Time) tea.Msg { return tickMsg{} }))
		}
		// A load for a task no longer selected (a key moved on while it
		// read) is older than the one the key asked for.
		if msg.snap.Selected != m.selected {
			return m, tea.Batch(cmds...)
		}
		old := m.snap.Tasks
		m.snap = msg.snap
		// None selected yet, or the selected one ended: the one now at its
		// place.
		if ts := m.snap.Tasks; len(ts) > 0 && !slices.ContainsFunc(ts, m.isSelected) {
			i := max(slices.IndexFunc(old, m.isSelected), 0)
			m.selected = ts[min(i, len(ts)-1)].Name
			cmds = append(cmds, m.loadCmd(false))
		}
		return m, tea.Batch(cmds...)
	case tickMsg:
		return m, m.loadCmd(true)
	case tea.WindowSizeMsg:
		m.w, m.h = msg.Width, msg.Height
	case tea.KeyPressMsg:
		switch k := msg.String(); {
		case k == "ctrl+c" && m.stop != nil:
			m.stop()
			m.stops++
			return m, nil
		case k == "q" || k == "ctrl+c":
			if m.stop == nil {
				return m, tea.Quit
			}
		case k == "ctrl+z":
			return m, tea.Suspend
		case k == "up" || k == "k":
			return m.move(-1)
		case k == "down" || k == "j":
			return m.move(1)
		}
	}
	return m, nil
}

// move selects the task d places away, and reads its events at once.
func (m Model) move(d int) (tea.Model, tea.Cmd) {
	ts := m.snap.Tasks
	if len(ts) == 0 {
		return m, nil
	}
	i := slices.IndexFunc(ts, m.isSelected)
	i = min(max(i+d, 0), len(ts)-1)
	if ts[i].Name == m.selected {
		return m, nil
	}
	m.selected = ts[i].Name
	return m, m.loadCmd(false)
}

// help is the line of keys at the bottom.
func (m Model) help() string {
	switch {
	case m.stop == nil:
		return "↑/↓ select   q quit"
	case m.stops == 0:
		return "↑/↓ select   ctrl+c stop cage up"
	case m.stops == 1:
		return "stopping: developers pause after their current tool   ctrl+c stops them now"
	}
	return "stopping the developers now"
}

func (m Model) isSelected(t state.Task) bool { return t.Name == m.selected }

func (m Model) View() tea.View {
	v := tea.NewView(Render(m.snap, m.selected, m.help(), m.w, m.h))
	v.AltScreen = true
	return v
}
