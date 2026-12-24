package review

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// The schema counts characters, and so does GitHub: a verdict claude was
// allowed to give is not lost for its bytes.
func TestTheBoundsAreCharacters(t *testing.T) {
	v := map[string]any{"verdict": "request_changes", "body": strings.Repeat("あ", maxVerdictBody), "request_user_review": false, "replies": []any{},
		"comments": []any{map[string]any{"path": "a.go", "line": 1, "body": strings.Repeat("あ", maxLineBody)}}}
	if _, err := ReadVerdict(output(t, v)); err != nil {
		t.Error(err)
	}
	v["body"] = strings.Repeat("あ", maxVerdictBody+1)
	if _, err := ReadVerdict(output(t, v)); err == nil {
		t.Error("a body past the bound was taken")
	}
}

func TestAFoldedReviewFitsInOne(t *testing.T) {
	const githubMax = 65536
	for name, c := range map[string]struct {
		body             string
		findings, length int
		all              bool // the findings fit
	}{
		"many findings, a short body": {"summary", 50, 5000, false},
		"many findings, a long body":  {strings.Repeat("あ", maxVerdictBody-10), 50, 5000, false},
		"few findings, a long body":   {strings.Repeat("あ", maxVerdictBody-10), 2, 15000, true},
		"the marker":                  {AskUserMarker + "\n" + strings.Repeat("b", maxVerdictBody), 1, 20000, true},
	} {
		v := Verdict{Verdict: VerdictRequestChanges, Body: c.body + "\nthe end"}
		for i := 0; i < c.findings; i++ {
			v.Comments = append(v.Comments, VerdictComment{Path: "a.go", Line: i + 1, Body: strings.Repeat("い", c.length)})
		}
		got := v.Folded()
		if n := utf8.RuneCountInString(got); n > githubMax {
			t.Errorf("%s: %d characters; GitHub takes %d", name, n, githubMax)
		}
		if !strings.Contains(got, "**a.go:1**") || !strings.HasSuffix(got, "\nthe end") || strings.Contains(got, "more findings did not fit") == c.all {
			t.Errorf("%s: the first finding, the body's end or the note is wrong", name)
		}
		if strings.HasPrefix(c.body, AskUserMarker) != strings.HasPrefix(got, AskUserMarker) {
			t.Errorf("%s: the marker is not first", name)
		}
	}
}
