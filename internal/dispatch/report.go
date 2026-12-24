package dispatch

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/yagihash/cage/internal/state"
)

// Reporter judges how the tasks lead to the goals. It is the one part of
// the report that needs a model: the rest is read off the store.
type Reporter interface {
	Report(ctx context.Context, goals string, tasks []state.Task) (Analysis, error)
}

// Analysis is the Reporter's answer: for each goal in goals.md, the tasks
// and pull requests that go toward it, and the tasks that go toward none.
type Analysis struct {
	Summary string     `json:"summary"`
	Goals   []GoalLine `json:"goals"`
	OffGoal []OffGoal  `json:"off_goal"`
}

// GoalLine is one goal of goals.md and what goes toward it. Tasks are
// names, and PRs numbers, of the repository's pull requests.
type GoalLine struct {
	Goal  string   `json:"goal"`
	Tasks []string `json:"tasks"`
	PRs   []int    `json:"prs"`
	Note  string   `json:"note"`
}

// OffGoal is a task that has little to do with any goal.
type OffGoal struct {
	Task string `json:"task"`
	Why  string `json:"why"`
}

// A report lists at most this many of a kind, so that it stays far under
// the size GitHub keeps of an issue.
const (
	reportMaxLines = 40
	reportMaxText  = 300
	// reportMaxSummary is longer: it is the one thing the user is asked to read.
	reportMaxSummary = 1500
)

// ReportInput is what a report is made of.
type ReportInput struct {
	Title string
	Repo  string // owner/name, so that a pull request number links
	Now   time.Time
	// Since is when the last report was written; zero for the first.
	Since time.Time
	Every time.Duration
	Tasks []state.Task
	// Analysis is nil when the model's judgment is missing, with Failed
	// saying why.
	Analysis *Analysis
	Failed   string
}

// clean makes a line of text that is not the reader's to trust safe to put
// in the body: one line, short, and no @ that would notify someone.
func clean(s string) string { return cleanTo(s, reportMaxText) }

// cleanTo is clean with the length that the text may have.
func cleanTo(s string, n int) string {
	// No character that is not shown: a direction override would reorder
	// what the reader sees, and a zero-width one would hide in a word.
	s = strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return -1
	}, strings.Join(strings.Fields(s), " "))
	if utf8.RuneCountInString(s) > n {
		s = string([]rune(s)[:n]) + "…"
	}
	// Nothing in it is Markdown, a link, a mention or a reference to another
	// issue: the text is the model's or an agent's, and a report is read
	// where all of those act.
	return markdownless.Replace(s)
}

// A character reference (&commat;, &#35;) would write a mention or a
// reference the other rules took away, and GH-12 refers to an issue as #12
// does.
var markdownless = strings.NewReplacer("&", "&amp;", "GH-", "GH\u200b-", "gh-", "gh\u200b-", "Gh-", "Gh\u200b-", "gH-", "gH\u200b-",
	"@", "@\u200b", "#", "#\u200b", "`", "'", "<", "‹", ">", "›", "[", "(", "]", ")",
	"://", ":\u200b//", "www.", "www\u200b.", "*", "\\*", "_", "\\_", "~", "\\~", "|", "\\|")

// pullNumbers are the pull requests the task has shown: those it ended as
// ready on, and those it waits for CI on.
func pullNumbers(t state.Task) []int {
	seen := map[int]bool{}
	var out []int
	for _, m := range []map[int]string{t.ReadyHeads, t.CIHeads} {
		for n := range m {
			if n > 0 && !seen[n] {
				seen[n] = true
				out = append(out, n)
			}
		}
	}
	slices.Sort(out)
	return out
}

func prs(repo string, t state.Task) string {
	var out []string
	for _, n := range pullNumbers(t) {
		out = append(out, fmt.Sprintf("%s#%d", repo, n))
	}
	if len(out) == 0 {
		return ""
	}
	return " (" + strings.Join(out, ", ") + ")"
}

// RenderReport writes the report, in GitHub's Markdown.
func RenderReport(in ReportInput) string {
	var b strings.Builder
	line := func(f string, a ...any) { fmt.Fprintf(&b, f+"\n", a...) }
	more := func(n int) {
		if n > reportMaxLines {
			line("- … and %d more", n-reportMaxLines)
		}
	}
	line("_Updated %s by cage; it is written again every %s. Do not edit: the next run replaces this text._\n", in.Now.UTC().Format("2006-01-02 15:04 MST"), every(in.Every))

	if in.Analysis != nil && in.Analysis.Summary != "" {
		line("%s\n", cleanTo(in.Analysis.Summary, reportMaxSummary))
	}
	if in.Failed != "" {
		line("> The judgment against the goals is missing this time: %s\n", clean(in.Failed))
	}

	var attention, live, merged []state.Task
	for _, t := range in.Tasks {
		switch {
		case t.State == state.Merged:
			if in.Since.IsZero() || t.UpdatedAt.After(in.Since) {
				merged = append(merged, t)
			}
		case t.State.Ended():
		case t.State == state.DesignQuestion || t.State == state.ReviewStuck:
			attention = append(attention, t)
		default:
			live = append(live, t)
		}
	}

	line("## Needs you")
	if len(attention) == 0 {
		line("Nothing.")
	}
	for _, t := range attention[:min(len(attention), reportMaxLines)] {
		what := "design question: " + clean(t.Question)
		if t.State == state.ReviewStuck {
			what = "review stuck: the reviewer gave up on its pull request" + prs(in.Repo, t)
		}
		line("- `%s` %s: %s", t.Name, clean(t.Title), what)
	}
	more(len(attention))

	line("\n## Under way and waiting")
	if len(live) == 0 {
		line("No task.")
	}
	for _, t := range live[:min(len(live), reportMaxLines)] {
		s := string(t.State)
		switch {
		case t.Blocked():
			s = "waiting, blocked by a task that has not merged"
		case t.State == state.Waiting:
			s = fmt.Sprintf("waiting, number %d in the queue", t.Position)
		}
		line("- `%s` %s: %s%s", t.Name, clean(t.Title), s, prs(in.Repo, t))
	}
	more(len(live))

	slices.SortFunc(merged, func(a, b state.Task) int { return b.UpdatedAt.Compare(a.UpdatedAt) })
	since := "the start"
	if !in.Since.IsZero() {
		since = in.Since.UTC().Format("2006-01-02 15:04 MST")
	}
	line("\n## Merged since %s", since)
	if len(merged) == 0 {
		line("Nothing.")
	}
	for _, t := range merged[:min(len(merged), reportMaxLines)] {
		line("- `%s` %s%s", t.Name, clean(t.Title), prs(in.Repo, t))
	}
	more(len(merged))

	if a := in.Analysis; a != nil {
		known := map[string]bool{}
		for _, t := range live {
			known[t.Name] = true
		}
		for _, t := range attention {
			known[t.Name] = true
		}
		placed := map[string]bool{}
		ours := map[int]bool{}
		for _, t := range in.Tasks {
			for _, n := range pullNumbers(t) {
				ours[n] = true
			}
		}
		line("\n## Goals")
		for _, g := range a.Goals[:min(len(a.Goals), reportMaxLines)] {
			var refs []string
			for _, n := range g.Tasks {
				// A name the model made up is not shown as a task.
				if known[n] {
					refs = append(refs, "`"+n+"`")
					placed[n] = true
				}
			}
			// Nor is a pull request number that no task has.
			for _, n := range g.PRs {
				if ours[n] {
					refs = append(refs, fmt.Sprintf("%s#%d", in.Repo, n))
				}
			}
			if len(refs) > reportMaxLines {
				refs = append(refs[:reportMaxLines], "…")
			}
			status := "toward it: " + strings.Join(refs, ", ")
			if len(refs) == 0 {
				status = "**no task or pull request goes toward it**"
			}
			line("- %s: %s", clean(g.Goal), status)
			if g.Note != "" {
				line("  - %s", clean(g.Note))
			}
		}
		more(len(a.Goals))
		line("\n## Tasks that go toward no goal")
		var off []string
		for _, o := range a.OffGoal {
			if known[o.Task] && !placed[o.Task] {
				placed[o.Task] = true
				off = append(off, fmt.Sprintf("- `%s`: %s", o.Task, clean(o.Why)))
			}
		}
		for _, t := range slices.Concat(attention, live) {
			if !placed[t.Name] {
				off = append(off, fmt.Sprintf("- `%s`: the judgment did not place it", t.Name))
			}
		}
		if len(off) == 0 {
			line("None.")
		}
		for _, l := range off[:min(len(off), reportMaxLines)] {
			line("%s", l)
		}
		more(len(off))
	}
	return b.String()
}

// every writes an interval as a person would: 6h, not 6h0m0s.
func every(d time.Duration) string {
	s := d.String()
	if t, ok := strings.CutSuffix(s, "m0s"); ok {
		s = t + "m"
	}
	if t, ok := strings.CutSuffix(s, "h0m"); ok {
		s = t + "h"
	}
	return s
}
