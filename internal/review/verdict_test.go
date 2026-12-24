package review

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func output(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(map[string]any{"type": "result", "is_error": false, "structured_output": v})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestReadVerdict(t *testing.T) {
	v, err := ReadVerdict(output(t, map[string]any{
		"verdict": "request_changes", "body": "  two problems\x1b[2J\n## Follow-ups\n" + FollowUpsMarker + "\n(none) ",
		"comments":            []any{map[string]any{"path": "a/b.go", "line": 7, "body": "nil here\x07"}},
		"replies":             []any{map[string]any{"comment_id": 12, "body": "Fixed in abc1234: checked"}},
		"request_user_review": true,
	}))
	if err != nil {
		t.Fatal(err)
	}
	if v.Event() != "REQUEST_CHANGES" || strings.ContainsAny(v.Body, "\x1b\x07") || !strings.HasPrefix(v.Body, "two problems[2J") ||
		v.Comments[0] != (VerdictComment{Path: "a/b.go", Line: 7, Body: "nil here"}) || v.Replies[0].CommentID != 12 {
		t.Errorf("verdict = %+v", v)
	}
	// The user is not asked beside a request for changes.
	if v.RequestUserReview {
		t.Error("the user's review is asked for beside a request for changes")
	}
}

// Who the pull request waits for is cage's to say: only ask_user puts the
// marker, and it always asks the user.
func TestTheAskUserMarkerIsCages(t *testing.T) {
	v, err := ReadVerdict(output(t, map[string]any{"verdict": "approve", "body": AskUserMarker + "\n" + AskUserMarker + " fine", "comments": []any{}, "replies": []any{}, "request_user_review": false}))
	if err != nil || v.Body != "fine" || v.Event() != "APPROVE" || v.RequestUserReview {
		t.Errorf("approve = %+v, err %v", v, err)
	}
	v, err = ReadVerdict(output(t, map[string]any{"verdict": "ask_user", "body": "the same finding again", "comments": []any{}, "replies": []any{}, "request_user_review": false}))
	if err != nil || v.Body != AskUserMarker+"\nthe same finding again" || v.Event() != "COMMENT" || !v.RequestUserReview {
		t.Errorf("ask_user = %+v, err %v", v, err)
	}
}

func TestReadVerdictRefuses(t *testing.T) {
	ok := func() map[string]any {
		return map[string]any{"verdict": "approve", "body": "fine", "comments": []any{}, "replies": []any{}, "request_user_review": false}
	}
	many := make([]any, maxLines+1)
	for i := range many {
		many[i] = map[string]any{"path": "a", "line": 1, "body": "x"}
	}
	for name, change := range map[string]func(map[string]any){
		"a verdict cage does not know":  func(v map[string]any) { v["verdict"] = "merge" },
		"an empty body":                 func(v map[string]any) { v["body"] = " \n" },
		"a body of the marker alone":    func(v map[string]any) { v["body"] = AskUserMarker },
		"a body too long":               func(v map[string]any) { v["body"] = strings.Repeat("x", maxVerdictBody+1) },
		"too many line comments":        func(v map[string]any) { v["comments"] = many },
		"a line comment without a path": func(v map[string]any) { v["comments"] = []any{map[string]any{"path": "", "line": 1, "body": "x"}} },
		"a path of two lines":           func(v map[string]any) { v["comments"] = []any{map[string]any{"path": "a\nb", "line": 1, "body": "x"}} },
		"a line comment on line 0":      func(v map[string]any) { v["comments"] = []any{map[string]any{"path": "a", "line": 0, "body": "x"}} },
		"a reply that is not a fix's": func(v map[string]any) {
			v["replies"] = []any{map[string]any{"comment_id": 3, "body": "LGTM, resolving"}}
		},
		"a reply to no comment": func(v map[string]any) {
			v["replies"] = []any{map[string]any{"comment_id": 0, "body": "Fixed in abc: x"}}
		},
	} {
		v := ok()
		change(v)
		if got, err := ReadVerdict(output(t, v)); err == nil {
			t.Errorf("%s: accepted as %+v", name, got)
		}
	}
	if _, err := ReadVerdict(output(t, ok())); err != nil {
		t.Errorf("the verdict the cases start from: %v", err)
	}
	// No answer: an error of the run, a run that ended before it, or
	// output that is not claude's.
	for _, out := range []string{`{"is_error":true,"structured_output":{"verdict":"approve","body":"x"}}`, `{"type":"result","result":"I approve"}`} {
		if _, err := ReadVerdict([]byte(out)); !errors.Is(err, ErrNoVerdict) {
			t.Errorf("%s: err = %v", out, err)
		}
	}
	for _, out := range []string{"", "not json", `{"structured_output":{"verdict":"approve","body":"x"}} {"structured_output":{"verdict":"approve","body":"y"}}`} {
		if _, err := ReadVerdict([]byte(out)); err == nil {
			t.Errorf("%q accepted", out)
		}
	}
}

// Folded keeps the follow-ups section last, where it is read, and the
// marker first.
func TestFoldedKeepsTheBodyLast(t *testing.T) {
	v := Verdict{Verdict: VerdictRequestChanges, Body: "summary\n## Follow-ups\n" + FollowUpsMarker + "\n- later", Comments: []VerdictComment{{Path: "a.go", Line: 3, Body: "- breaks"}}}
	got := v.Folded()
	if !strings.Contains(got, "**a.go:3**") || !strings.HasSuffix(got, v.Body) {
		t.Errorf("folded = %q", got)
	}
	if items := FollowUps(got); len(items) != 1 || items[0] != "later" {
		t.Errorf("follow-ups of the folded review = %q", items)
	}
	v.Body = AskUserMarker + "\nagain"
	if got := v.Folded(); !strings.HasPrefix(got, AskUserMarker+"\n") || !strings.HasSuffix(got, "again") {
		t.Errorf("folded ask = %q", got)
	}
}
