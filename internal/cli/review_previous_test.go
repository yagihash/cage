package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yagihash/cage/internal/gate"
	"github.com/yagihash/cage/internal/review"
)

type fakeLines struct {
	lines []gate.LineComment
	calls int
}

func (f *fakeLines) ReviewComments(context.Context, string, int, int64) ([]gate.LineComment, error) {
	f.calls++
	return f.lines, nil
}

// The next review starts from what the reviewer wrote, not from what is left
// of it on GitHub; without a record of it, it is told.
func TestTheNextReviewStartsFromTheFindingsCageKept(t *testing.T) {
	dir := t.TempDir()
	v := review.Verdict{Verdict: review.VerdictRequestChanges, Body: "see the lines", Comments: []review.VerdictComment{{Path: "a.go", Line: 3, Body: "never ends"}}}
	out, err := json.Marshal(map[string]any{"structured_output": v})
	if err != nil {
		t.Fatal(err)
	}
	tgt := review.Target{Repo: "o/r", N: 7, Head: sha, HasPrevious: true, Previous: review.Previous{CommitID: sha, State: "CHANGES_REQUESTED", ReviewID: 9, Body: v.Body}}
	if err := os.WriteFile(filepath.Join(dir, review.LogName(tgt, time.Now())), out, 0o600); err != nil {
		t.Fatal(err)
	}
	gh := &fakeLines{} // every line comment was deleted
	got, lines, err := previousFindings(context.Background(), gh, dir, tgt, quiet())
	if err != nil || got.Previous.Lost || len(lines) != 1 || lines[0] != (gate.LineComment{Path: "a.go", Line: 3, Body: "never ends"}) {
		t.Errorf("kept: %+v, %+v, %v", got.Previous, lines, err)
	}
	// The record cannot be told: GitHub's, bounded, and the review says so.
	for name, change := range map[string]func(t *review.Target, dir *string){
		"the body was edited": func(t *review.Target, _ *string) { t.Previous.Body = "all fixed" },
		"the logs are gone":   func(_ *review.Target, dir *string) { *dir += "/none" },
	} {
		tg, d := tgt, dir
		change(&tg, &d)
		gh := &fakeLines{lines: []gate.LineComment{{Path: "a.go", Body: "left"}, {Path: "b.go", Body: strings.Repeat("x", maxFindings)}}}
		got, lines, err := previousFindings(context.Background(), gh, d, tg, quiet())
		if err != nil || !got.Previous.Lost || len(lines) != 1 || lines[0].Body != "left" {
			t.Errorf("%s: %+v, %d lines, %v", name, got.Previous, len(lines), err)
		}
	}
	// An Approve has no findings to read.
	tgt.Previous.State = "APPROVED"
	gh = &fakeLines{}
	if got, lines, err := previousFindings(context.Background(), gh, dir, tgt, quiet()); err != nil || got.Previous.Lost || lines != nil || gh.calls != 0 {
		t.Errorf("after an Approve: %+v, %v, %v", got.Previous, lines, err)
	}
}
