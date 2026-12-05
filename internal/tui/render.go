package tui

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/yagihash/cage/internal/state"
	"github.com/yagihash/cage/internal/tui/source"
)

var (
	bold     = lipgloss.NewStyle().Bold(true)
	faint    = lipgloss.NewStyle().Faint(true)
	selected = lipgloss.NewStyle().Reverse(true)
	warn     = lipgloss.NewStyle().Foreground(lipgloss.Color("3"))
	bad      = lipgloss.NewStyle().Foreground(lipgloss.Color("1"))
	good     = lipgloss.NewStyle().Foreground(lipgloss.Color("2"))
)

// partOrder is the order of the parts below the tasks; others come after,
// by name.
var partOrder = []string{"up", "proxy", "gate", "review", "dispatch", "developer", "planner"}

// Render draws s, with the task named sel selected and the keys of help at
// the bottom, in w columns and h rows. It only draws: everything comes
// from s.
func Render(s Snapshot, sel, help string, w, h int) string {
	if w <= 0 || h <= 0 {
		w, h = 80, 24
	}
	run := runLine(s)
	if s.RunErr != nil {
		run += "  " + bad.Render(s.RunErr.Error())
	}
	head := fit(bold.Render("cage")+"  "+run, w)
	parts := partLines(s.Run, w)
	if len(parts) > h/3 { // the tasks keep most of the screen
		parts = parts[:h/3]
	}
	help = fit(faint.Render(help), w)
	body := max(h-2-len(parts), 1)
	left := w * 2 / 5
	right := w - left - 1
	// The pull requests go under the tasks, in up to a third of the rows.
	// The tasks keep at least 8 rows, so that those that need the user stay
	// in view.
	pl := pullLines(s, sel, left, min(body/3, body-8))
	lc, rc := append(taskLines(s, sel, left, body-len(pl)), pl...), detailLines(s, sel, right, body)
	lines := []string{head}
	for i := range body {
		lines = append(lines, pad(lc[i], left)+faint.Render("│")+rc[i])
	}
	lines = append(lines, parts...)
	lines = append(lines, help)
	if len(lines) > h {
		lines = lines[:h]
	}
	return strings.Join(lines, "\n")
}

// runLine says whether the latest cage up runs.
func runLine(s Snapshot) string {
	up := s.Run.Up
	switch {
	case up.Started.IsZero():
		return faint.Render("no cage up has run yet")
	case !up.Stopped.IsZero():
		return warn.Render(fmt.Sprintf("cage up stopped at %s", clock(up.Stopped)))
	case up.PID == 0: // an older cage up wrote no pid
		return fmt.Sprintf("cage up %s started at %s (whether it runs is not known)", up.Version, clock(up.Started))
	case !s.Alive:
		return bad.Render(fmt.Sprintf("cage up is not running (pid %d is gone)", up.PID))
	}
	return good.Render(fmt.Sprintf("cage up %s running since %s (pid %d)", up.Version, clock(up.Started), up.PID))
}

// taskLines are h lines of the open tasks, w wide.
func taskLines(s Snapshot, sel string, w, h int) []string {
	lines := make([]string, 0, h)
	if s.TasksErr != nil {
		lines = append(lines, bad.Render(fit(s.TasksErr.Error(), w)))
	} else if len(s.Tasks) == 0 {
		lines = append(lines, faint.Render("no open task"))
	}
	// The list scrolls so that the selected task is drawn.
	ts := s.Tasks
	if i := slices.IndexFunc(ts, func(t state.Task) bool { return t.Name == sel }); i >= h-len(lines) {
		ts = ts[i-(h-len(lines))+1:]
	}
	// The names and states line up in columns, as wide as the widest of
	// all the open tasks, so that the columns do not move as the list
	// scrolls; unless that leaves the titles fewer than 20 columns, when
	// each is as wide as it is.
	nw, sw := 0, 0
	for _, t := range s.Tasks {
		nw, sw = max(nw, lipgloss.Width(source.Clean(t.Name))), max(sw, lipgloss.Width(source.Clean(string(t.State))))
	}
	if nw+1+sw+2 > w-2-20 {
		nw, sw = 0, 0
	}
	for _, t := range ts {
		mark := "  "
		if source.NeedsUser(t) {
			mark = "! "
		}
		line := mark + fit(padTo(source.Clean(t.Name), nw)+" "+padTo(source.Clean(string(t.State)), sw)+"  "+source.Clean(t.Title), w-2)
		switch {
		case t.Name == sel: // one style over the whole line: an inner reset would end it
			line = selected.Render(pad(line, w))
		case mark != "  ":
			line = warn.Render(mark) + line[len(mark):]
		}
		lines = append(lines, line)
	}
	return rows(lines, h)
}

// pullLines are up to h lines under the tasks: the open pull requests of
// the started tasks (a draft says so), each a link to its page where the
// terminal follows links. Those of the selected task are marked. None, or
// no room for a line and its header, is none.
func pullLines(s Snapshot, sel string, w, h int) []string {
	if s.PullsErr != nil && h >= 2 {
		return []string{faint.Render(strings.Repeat("─", max(w, 0))), bad.Render(fit("pull requests: "+s.PullsErr.Error(), w))}[:min(h, 2)]
	}
	if len(s.Pulls) == 0 || h < 2 {
		return nil
	}
	head := "pull requests"
	if !s.PullsAt.IsZero() {
		head += " as of " + clock(s.PullsAt)
	}
	lines := []string{faint.Render(fit("─ "+head+" ", w))}
	// The selected task's first, then in the order they were written.
	ps := slices.Clone(s.Pulls)
	slices.SortStableFunc(ps, func(a, b state.OpenPull) int {
		switch ma, mb := a.Task == sel, b.Task == sel; {
		case ma && !mb:
			return -1
		case mb && !ma:
			return 1
		}
		return 0
	})
	for _, p := range ps {
		if len(lines) == h {
			lines[h-1] = faint.Render(fit(fmt.Sprintf("… and %d more", len(ps)-(h-2)), w))
			break
		}
		kind := ""
		if p.Draft {
			kind = "draft "
		}
		mark := "  "
		if p.Task == sel {
			mark = "› "
		}
		// The text is cut first, and the link put round it: a cut would
		// otherwise leave the link open.
		text := fit(fmt.Sprintf("#%d %s%s", p.Number, kind, source.Clean(p.Title)), w-2)
		lines = append(lines, mark+link(p.URL, text))
	}
	return lines
}

// link is text as a link to url, for terminals that follow them. A url that
// is not a GitHub page, or has a space, a control character or a character
// that is not ASCII (a C1 control among them), makes no link: it comes
// from a file, and what a terminal does with a link is its own.
func link(url, text string) string {
	if !strings.HasPrefix(url, "https://github.com/") || strings.ContainsFunc(url, func(r rune) bool { return r <= ' ' || r >= 0x7f }) {
		return text
	}
	return ansi.SetHyperlink(url) + text + ansi.ResetHyperlink()
}

// detailLines are h lines of the selected task: what it is, what it waits
// for, and its developer's latest events, the newest at the bottom.
func detailLines(s Snapshot, sel string, w, h int) []string {
	i := slices.IndexFunc(s.Tasks, func(t state.Task) bool { return t.Name == sel })
	if i < 0 {
		return rows(nil, h)
	}
	t := s.Tasks[i]
	lines := []string{
		bold.Render(fit(source.Clean(t.Title), w)),
		faint.Render(fit(fmt.Sprintf("%s · %s · updated %s", t.Name, t.State, clock(t.UpdatedAt)), w)),
	}
	if t.Question != "" {
		lines = append(lines, warn.Render(fit("waits for you: "+source.Clean(t.Question), w)))
	}
	lines = append(lines, "")
	head := len(lines)
	var evs []string
	switch {
	case s.Selected != sel:
		evs = []string{faint.Render("reading…")}
	case s.EventsErr != nil:
		evs = []string{bad.Render(fit(s.EventsErr.Error(), w))}
	case len(s.Events) == 0:
		evs = []string{faint.Render("no developer run yet")}
	}
	if s.Selected == sel {
		for _, e := range s.Events {
			evs = append(evs, eventLine(e, w))
		}
	}
	if room := h - head; len(evs) > room {
		evs = evs[len(evs)-max(room, 0):]
	}
	return rows(append(lines, evs...), h)
}

// eventLine is one event of a developer, w wide.
func eventLine(e source.Event, w int) string {
	switch e.Kind {
	case "tool":
		return faint.Render("$ ") + fit(e.Text, w-2)
	case "result":
		return bold.Render("= " + fit(e.Text, w-2))
	}
	return "» " + fit(e.Text, w-2)
}

// partLines are a line a part of the latest cage up: its last record, and
// its last warning or error when there is one.
func partLines(run source.Parts, w int) []string {
	names := make([]string, 0, len(run.Parts))
	for n := range run.Parts {
		names = append(names, n)
	}
	slices.SortFunc(names, func(a, b string) int {
		ia, ib := rank(a), rank(b)
		if ia != ib {
			return ia - ib
		}
		return strings.Compare(a, b)
	})
	var lines []string
	for _, n := range names {
		p := run.Parts[n]
		line := fmt.Sprintf("%-9s %s %s", n, clock(p.Last.Time), p.Last.Msg)
		if !p.LastProblem.Time.IsZero() {
			st := warn
			if p.LastProblem.Level == "ERROR" {
				st = bad
			}
			line += "   " + st.Render(fmt.Sprintf("%s %s %s", p.LastProblem.Level, clock(p.LastProblem.Time), p.LastProblem.Msg))
		}
		lines = append(lines, fit(line, w))
	}
	return lines
}

func rank(name string) int {
	if i := slices.Index(partOrder, name); i >= 0 {
		return i
	}
	return len(partOrder)
}

// rows is lines made exactly h long: cut at the end, or filled with empty
// lines.
func rows(lines []string, h int) []string {
	if len(lines) > h {
		lines = lines[:h]
	}
	for len(lines) < h {
		lines = append(lines, "")
	}
	return lines
}

// fit is s cut to w columns.
func fit(s string, w int) string {
	if w <= 0 {
		return ""
	}
	return ansi.Truncate(s, w, "…")
}

// pad is s filled with spaces to w columns, or cut to them.
func pad(s string, w int) string {
	s = fit(s, w)
	if n := w - lipgloss.Width(s); n > 0 {
		s += strings.Repeat(" ", n)
	}
	return s
}

// padTo is s with spaces after it up to w wide; never cut.
func padTo(s string, w int) string {
	return s + strings.Repeat(" ", max(0, w-lipgloss.Width(s)))
}

// clock is t as the local time of day, with the date when it is not
// today, or dashes.
func clock(t time.Time) string {
	if t.IsZero() {
		return "--:--:--"
	}
	t = t.Local()
	if y, m, d := time.Now().Date(); t.Year() != y || t.Month() != m || t.Day() != d {
		return t.Format("01-02 15:04:05")
	}
	return t.Format("15:04:05")
}
