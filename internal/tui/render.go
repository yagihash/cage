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

// The screen uses the terminal's own 16 colors, so that it follows the
// user's theme, and spends them on one thing each: yellow is what waits for
// the user, and only that is bold among the tasks; green is what runs, cyan
// a pull request under review, red what failed. The rest is the plain
// color, or faint where it is only context.
var (
	bold     = lipgloss.NewStyle().Bold(true)
	faint    = lipgloss.NewStyle().Faint(true)
	selected = lipgloss.NewStyle().Reverse(true)
	warn     = lipgloss.NewStyle().Foreground(lipgloss.Color("3"))
	bad      = lipgloss.NewStyle().Foreground(lipgloss.Color("1"))
	good     = lipgloss.NewStyle().Foreground(lipgloss.Color("2"))
	review   = lipgloss.NewStyle().Foreground(lipgloss.Color("6"))
	yours    = warn.Bold(true)
)

// minDetail is how many rows the selected task's detail keeps when the
// pull requests take the top of its column.
const minDetail = 8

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
	head := fit(run, w)
	parts := partLines(s.Run, w)
	left := w * 2 / 5
	right := w - left - 1
	// The tasks keep most of the screen: the parts take up to a third of
	// it, and a rule above them, which ends the columns, counts in it.
	// With no room for the rule and a part, there is no rule.
	switch room := h / 3; {
	case len(parts) > 0 && room >= 2:
		parts = parts[:min(len(parts), room-1)]
		rule := strings.Repeat("─", left) + "┴" + strings.Repeat("─", max(right, 0))
		parts = append([]string{faint.Render(fit(rule, w))}, parts...)
	case len(parts) > room:
		parts = parts[:room]
	}
	help = fit(faint.Render(help), w)
	// An empty line keeps the head apart from the columns, when there is
	// room for it.
	gap := []string{}
	if h >= 12 {
		gap = []string{""}
	}
	body := max(h-2-len(gap)-len(parts), 1)
	// The pull requests are a pane at the top of the right column, as tall
	// as they need and up to half the rows; the selected task's detail
	// keeps minDetail rows below it, and an empty line.
	want := len(s.Pulls) + 1
	if s.PullsErr != nil {
		want = 2
	}
	pl := pullLines(s, sel, right, min(want, body/2, body-minDetail-1))
	if len(pl) > 0 {
		pl = append(pl, "") // a line between it and the detail
	}
	lc := taskLines(s, sel, left, body)
	rc := append(pl, detailLines(s, sel, right, body-len(pl))...)
	lines := append([]string{head}, gap...)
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
	name := bold.Render("cage up")
	if up.Version != "" {
		name = bold.Render("cage up " + up.Version)
	}
	// The word that says how it is takes the color; the rest is faint.
	switch {
	case up.Started.IsZero():
		return faint.Render("no cage up has run yet")
	case !up.Stopped.IsZero():
		return name + " " + warn.Render("stopped") + faint.Render(" at "+clock(up.Stopped))
	case up.PID == 0: // an older cage up wrote no pid
		return name + faint.Render(fmt.Sprintf(" started at %s (whether it runs is not known)", clock(up.Started)))
	case !s.Alive:
		return name + " " + bad.Render(fmt.Sprintf("is not running (pid %d is gone)", up.PID))
	}
	return name + " " + good.Render("running") + faint.Render(fmt.Sprintf(" since %s (pid %d)", clock(up.Started), up.PID))
}

// group is where a task is listed: what waits for the user, what is at
// work, and what waits its turn. Each is a block with a heading.
type group int

const (
	groupYours group = iota
	groupWork
	groupQueue
)

var groupNames = []string{"Needs you", "At work", "Queued"}

func groupOf(t state.Task) group {
	switch {
	case source.NeedsUser(t):
		return groupYours
	case t.State == state.Waiting:
		return groupQueue
	}
	return groupWork
}

// minTitle is the fewest columns the list keeps for a title: with fewer,
// it drops its columns.
const minTitle = 20

// stateWord is the task's state in a few words and its style: what the
// user reads in the list. The detail has the state's own name.
//
// A task whose developer ended to wait for CI says so until it is woken.
func stateWord(t state.Task) (string, lipgloss.Style) {
	switch t.State {
	case state.DesignQuestion:
		return "question", yours
	case state.ReviewStuck:
		return "stuck", yours
	case state.Running, state.PROpen:
		if waitsForCI(t) {
			return "CI", review
		}
		if t.State == state.Running {
			return "running", good
		}
		return "in review", review
	case state.Waiting:
		if t.Position > 0 {
			return fmt.Sprintf("queued %d", t.Position), faint
		}
		return "queued", faint
	}
	return source.Clean(string(t.State)), faint
}

// waitsForCI reports whether the task's developer ended to wait for CI and
// has not been woken since. The heads stay after a task ends, so its state
// is asked too.
func waitsForCI(t state.Task) bool {
	return len(t.CIHeads) > 0 && (t.State == state.Running || t.State == state.PROpen)
}

// number is the number at the start of a task's name, or the name.
func number(name string) string {
	if n, _, ok := strings.Cut(name, "-"); ok && n != "" && strings.Trim(n, "0123456789") == "" {
		return n
	}
	return name
}

// taskLines are h lines of the open tasks, w wide, in their groups (the
// tasks come in the order of the groups: Snapshot.Tasks). A task that
// waits for the user has what it asks on a line below it.
func taskLines(s Snapshot, sel string, w, h int) []string {
	if s.TasksErr != nil {
		return rows([]string{bad.Render(fit(s.TasksErr.Error(), w))}, h)
	}
	if len(s.Tasks) == 0 {
		return rows([]string{faint.Render(fit("no open task", w))}, h)
	}
	// The states and numbers line up in columns, as wide as the widest of
	// all the open tasks, so that the titles do not move as the list
	// scrolls; unless that leaves the titles fewer than minTitle columns,
	// when the numbers are left out and each state is as wide as it is.
	sw, nw := 0, 0
	for _, t := range s.Tasks {
		word, _ := stateWord(t)
		sw, nw = max(sw, lipgloss.Width(word)), max(nw, lipgloss.Width(number(source.Clean(t.Name))))
	}
	indent := 2 + sw + 2 + nw + 2 // where the titles start
	columns := w-indent >= minTitle
	if !columns {
		sw, indent = 0, 4
	}
	var lines []string
	at := -1 // the line of the selected task
	for i, t := range s.Tasks {
		g := groupOf(t)
		if i == 0 || groupOf(s.Tasks[i-1]) != g {
			n := 0
			for _, u := range s.Tasks {
				if groupOf(u) == g {
					n++
				}
			}
			if i > 0 {
				lines = append(lines, "")
			}
			head := bold
			if g == groupYours {
				head = yours
			}
			lines = append(lines, fit(head.Render(groupNames[g])+" "+faint.Render(fmt.Sprint(n)), w))
		}
		word, st := stateWord(t)
		num := ""
		if columns {
			num = padTo(number(source.Clean(t.Name)), nw) + "  "
		}
		title := source.Clean(t.Title)
		var line string
		if t.Name == sel { // one style over the whole line: an inner reset would end it
			at = len(lines)
			line = selected.Render(pad("  "+padTo(word, sw)+"  "+num+title, w))
		} else {
			line = fit("  "+st.Render(padTo(word, sw))+"  "+faint.Render(num)+title, w)
		}
		lines = append(lines, line)
		if q := source.Clean(t.Question); g == groupYours && q != "" {
			lines = append(lines, warn.Render(fit(strings.Repeat(" ", indent)+q, w)))
		}
	}
	// The list scrolls so that the selected task is drawn, with the line
	// below it when there is room.
	if end := min(at+2, len(lines)); at >= 0 && end > h {
		lines = lines[max(0, min(at, end-h)):]
	}
	return rows(lines, h)
}

// pullLines are up to h lines at the top of the right column: a header, and
// the open pull requests of the started tasks (a draft says so), each a
// link to its page where the terminal follows links. They keep the order
// they were written in, and those of the selected task are marked. When
// they do not all fit, the window moves down just far enough to show the
// selected task's first, and a last line says how many are out of view.
// No room for the header and a line is no lines.
func pullLines(s Snapshot, sel string, w, h int) []string {
	if s.PullsErr != nil && h >= 2 {
		return []string{fit(bold.Render("Pull requests"), w), bad.Render(fit("pull requests: "+s.PullsErr.Error(), w))}[:min(h, 2)]
	}
	if len(s.Pulls) == 0 || h < 2 {
		return nil
	}
	head := bold.Render("Pull requests") + " " + faint.Render(fmt.Sprint(len(s.Pulls)))
	if !s.PullsAt.IsZero() {
		head += faint.Render("  as of " + clock(s.PullsAt))
	}
	lines := []string{fit(head, w)}
	ps, room := s.Pulls, h-1
	rest := 0
	if len(ps) > room {
		// The last line is the count, so one line less is shown.
		room--
		start := 0
		if i := slices.IndexFunc(ps, func(p state.OpenPull) bool { return p.Task == sel }); i >= room {
			start = i - room + 1
		}
		ps, rest = ps[start:min(start+room, len(ps))], len(s.Pulls)-min(room, len(s.Pulls)-start)
	}
	for _, p := range ps {
		mark := "  "
		if p.Task == sel {
			mark = "› "
		}
		// The text is cut first, and the link put round it: a cut would
		// otherwise leave the link open. The cut counts the styles out.
		pre := fmt.Sprintf("#%d ", p.Number)
		if p.Draft {
			pre += "draft "
		}
		text := fit(pre+source.Clean(p.Title), w-2)
		if rest, ok := strings.CutPrefix(text, pre); ok {
			text = faint.Render(pre) + rest
		} else {
			text = faint.Render(text)
		}
		lines = append(lines, mark+link(p.URL, text))
	}
	if rest > 0 {
		lines = append(lines, faint.Render(fit(fmt.Sprintf("… and %d more", rest), w)))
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
		faint.Render(fit(fmt.Sprintf("%s   %s   updated %s", source.Clean(t.Name), source.Clean(string(t.State)), clock(t.UpdatedAt)), w)),
	}
	if t.Extra {
		text := "In the extra place: runs beyond developer.parallel"
		if t.ExtraModel != "" {
			// First, so that a narrow screen does not cut it.
			text = "In the extra place, on " + source.Clean(t.ExtraModel) + ": runs beyond developer.parallel"
		}
		lines = append(lines, faint.Render(fit(text, w)))
		if t.ExtraModel != "" && s.UsageErr != nil {
			lines = append(lines, bad.Render(fit("usage: "+s.UsageErr.Error(), w)))
		}
		if h := s.ModelHold; h != nil && h.Model == t.ExtraModel {
			// Two lines, so that a narrow screen cuts neither the time nor
			// the command.
			lines = append(lines,
				warn.Render(fit("Waits until "+h.Until.Local().Format(time.DateTime)+": the usage limit of "+source.Clean(h.Model)+" is used up", w)),
				warn.Render(fit("cage task extra "+source.Clean(t.Name)+" runs it on developer.model instead", w)))
		}
	}
	if waitsForCI(t) {
		lines = append(lines, review.Render(fit("The developer ended to wait for CI at "+clock(t.CISince), w)))
	}
	if t.Question != "" {
		// What it asks is read whole, up to questionLines lines.
		lines = append(lines, "")
		const label = "Waits for you:"
		q := strings.Split(ansi.Wrap(label+" "+source.Clean(t.Question), w, ""), "\n")
		if len(q) > questionLines {
			q = append(q[:questionLines-1], fit(strings.Join(q[questionLines-1:], " "), w))
		}
		for i, l := range q {
			l = fit(l, w)
			// Each part its own style: an inner reset would end an outer one.
			if rest, ok := strings.CutPrefix(l, label); ok && i == 0 {
				lines = append(lines, yours.Render(label)+warn.Render(rest))
				continue
			}
			lines = append(lines, warn.Render(l))
		}
	}
	lines = append(lines, "")
	head := len(lines)
	var evs []string
	switch {
	case s.Selected != sel:
		evs = []string{faint.Render(fit("reading…", w))}
	case s.EventsErr != nil:
		evs = []string{bad.Render(fit(s.EventsErr.Error(), w))}
	case len(s.Events) == 0:
		evs = []string{faint.Render(fit("no developer run yet", w))}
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

// questionLines is how many lines the detail gives what a task asks.
const questionLines = 4

// eventLine is one event of a developer, w wide. What it wrote is read;
// the tools it called are faint, but for what they were given; how it
// ended is bold.
func eventLine(e source.Event, w int) string {
	switch e.Kind {
	case "tool":
		tool, arg, found := strings.Cut(fit(e.Text, w-2), " ")
		if !found {
			return faint.Render("$ " + tool)
		}
		return faint.Render("$ "+tool) + " " + arg
	case "result":
		return bold.Render("= " + fit(e.Text, w-2))
	}
	return faint.Render("» ") + fit(e.Text, w-2)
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
		msg := p.Last.Msg
		pr := p.LastProblem
		st := warn
		if pr.Level == "ERROR" {
			st = bad
		}
		// A last record that is the problem is said once, in its color.
		if !pr.Time.IsZero() && pr.Time.Equal(p.Last.Time) && pr.Msg == p.Last.Msg {
			msg, pr = st.Render(pr.Level+" "+msg), source.Record{}
		}
		line := fmt.Sprintf("%-9s %s  %s", n, faint.Render(clock(p.Last.Time)), msg)
		if !pr.Time.IsZero() {
			line += "   " + st.Render(pr.Level) + faint.Render(" "+clock(pr.Time)+" ") + st.Render(pr.Msg)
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
