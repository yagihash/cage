package review

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// The reviewer's verdicts (Verdict.Verdict).
const (
	VerdictApprove        = "approve"
	VerdictRequestChanges = "request_changes"
	// VerdictAskUser hands the pull request to the user: a comment that
	// starts with AskUserMarker, and the user's review asked for.
	VerdictAskUser = "ask_user"
)

// Bounds of a verdict: what GitHub takes in one review, and what one
// review may reasonably say. The lengths of texts are in characters, as
// GitHub and VerdictSchema count them, not in bytes.
const (
	maxVerdictBody = 60000
	maxLineBody    = 20000
	maxLines       = 50
	maxReplies     = 50
	maxPath        = 1024
	// maxReviewBody is GitHub's own limit of a review's body, which a
	// folded review must keep; its findings may take foldedFindings of it
	// even when the body is long.
	maxReviewBody  = 65536
	foldedFindings = 40000
)

// FixedPrefix starts the reviewer's reply to a thread of its own that the
// head fixes: the developer resolves the threads so answered.
const FixedPrefix = "Fixed in "

// Verdict is the reviewer's answer: what cage review posts for it. The
// reviewer has no token that writes; it says what the review is, and cage
// review, outside the sandbox, posts it on the commit it started the
// reviewer on.
type Verdict struct {
	Verdict string `json:"verdict"`
	// Body is the review's text; it ends with the follow-ups section.
	Body string `json:"body"`
	// Comments are the blocking findings, each on a line of the diff.
	Comments []VerdictComment `json:"comments"`
	// Replies answer threads the reviewer started on an earlier review.
	Replies []VerdictReply `json:"replies"`
	// RequestUserReview asks the user for a review beside an Approve.
	RequestUserReview bool `json:"request_user_review"`
}

// VerdictComment is a blocking finding on a line of the new side of the
// diff.
type VerdictComment struct {
	Path string `json:"path"`
	Line int    `json:"line"`
	Body string `json:"body"`
}

// VerdictReply answers the thread that the line comment CommentID starts.
type VerdictReply struct {
	CommentID int64  `json:"comment_id"`
	Body      string `json:"body"`
}

// VerdictSchema is the JSON schema of the reviewer's answer (claude
// --json-schema).
const VerdictSchema = `{
  "type": "object",
  "additionalProperties": false,
  "required": ["verdict", "body", "comments", "replies", "request_user_review"],
  "properties": {
    "verdict": {"type": "string", "enum": ["approve", "request_changes", "ask_user"], "description": "approve, request_changes, or ask_user (hand the pull request to the user)"},
    "body": {"type": "string", "minLength": 1, "maxLength": 60000, "description": "the review's text, ending with the follow-ups section"},
    "comments": {"type": "array", "maxItems": 50, "description": "blocking findings only, each on a line of the new side of the diff", "items": {
      "type": "object", "additionalProperties": false, "required": ["path", "line", "body"],
      "properties": {"path": {"type": "string", "minLength": 1}, "line": {"type": "integer", "minimum": 1}, "body": {"type": "string", "minLength": 1, "maxLength": 20000}}}},
    "replies": {"type": "array", "maxItems": 50, "description": "for each thread you started that the head fixes: the id of its first comment, and a body starting with 'Fixed in <short sha>: '", "items": {
      "type": "object", "additionalProperties": false, "required": ["comment_id", "body"],
      "properties": {"comment_id": {"type": "integer", "minimum": 1}, "body": {"type": "string", "minLength": 1, "maxLength": 20000}}}},
    "request_user_review": {"type": "boolean", "description": "ask the user for a review beside an approve"}
  }
}`

// ErrNoVerdict is returned when the reviewer ended without an answer.
var ErrNoVerdict = errors.New("the reviewer ended without a verdict")

// ReadVerdict reads the reviewer's answer from claude's JSON output
// (--output-format json with VerdictSchema), checked and made safe to
// post: the answer is an agent's, written after reading a pull request
// that anyone may have opened.
func ReadVerdict(out []byte) (Verdict, error) {
	var r struct {
		IsError    bool     `json:"is_error"`
		Structured *Verdict `json:"structured_output"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(out), &r); err != nil {
		return Verdict{}, fmt.Errorf("the reviewer's output is not JSON: %w", err)
	}
	if r.IsError || r.Structured == nil {
		return Verdict{}, ErrNoVerdict
	}
	return checkVerdict(*r.Structured)
}

func checkVerdict(v Verdict) (Verdict, error) {
	switch v.Verdict {
	case VerdictApprove, VerdictRequestChanges, VerdictAskUser:
	default:
		return Verdict{}, fmt.Errorf("the reviewer's verdict %q is none cage knows", clip(v.Verdict))
	}
	v.Body = strings.TrimSpace(plain(v.Body))
	// The marker is cage's to put: it decides who the pull request waits
	// for, and only ask_user says that.
	for strings.HasPrefix(v.Body, AskUserMarker) {
		v.Body = strings.TrimSpace(strings.TrimPrefix(v.Body, AskUserMarker))
	}
	if v.Body == "" || utf8.RuneCountInString(v.Body) > maxVerdictBody {
		return Verdict{}, fmt.Errorf("the reviewer's review body is empty or longer than %d characters", maxVerdictBody)
	}
	if len(v.Comments) > maxLines || len(v.Replies) > maxReplies {
		return Verdict{}, fmt.Errorf("the reviewer's verdict has %d line comments and %d replies; the limits are %d and %d", len(v.Comments), len(v.Replies), maxLines, maxReplies)
	}
	for i := range v.Comments {
		c := &v.Comments[i]
		c.Body = strings.TrimSpace(plain(c.Body))
		if c.Path == "" || len(c.Path) > maxPath || plain(c.Path) != c.Path || strings.ContainsAny(c.Path, "\n\t") || c.Line < 1 || c.Body == "" || utf8.RuneCountInString(c.Body) > maxLineBody {
			return Verdict{}, fmt.Errorf("the reviewer's line comment %d is not one to post (its path, line or body)", i+1)
		}
	}
	for i := range v.Replies {
		r := &v.Replies[i]
		r.Body = strings.TrimSpace(plain(r.Body))
		if r.CommentID < 1 || utf8.RuneCountInString(r.Body) > maxLineBody || !strings.HasPrefix(r.Body, FixedPrefix) {
			return Verdict{}, fmt.Errorf("the reviewer's reply %d is not one to post: it names no comment, or does not start with %q", i+1, FixedPrefix)
		}
	}
	if v.Verdict == VerdictAskUser {
		v.Body = AskUserMarker + "\n" + v.Body
		v.RequestUserReview = true
	}
	// The user is asked to look at what the reviewer approves: never
	// beside a request for changes, which is the developer's to answer.
	if v.Verdict == VerdictRequestChanges {
		v.RequestUserReview = false
	}
	return v, nil
}

// Event is the verdict as GitHub's review event.
func (v Verdict) Event() string {
	switch v.Verdict {
	case VerdictApprove:
		return "APPROVE"
	case VerdictRequestChanges:
		return "REQUEST_CHANGES"
	}
	return "COMMENT"
}

// Folded is the review's body with the line comments put before it, for a
// review whose line comments GitHub refuses (a line that is not in the
// diff). The body stays at the end, where its follow-ups section is read.
// When both do not fit in one review, the body gives way first, from its
// start: the findings are what blocks the merge.
func (v Verdict) Folded() string {
	const (
		sep  = "\n\n---\n\n"
		more = "\n\n(more findings did not fit)"
		cut  = "(the start of the review did not fit)\n\n"
	)
	lead, body := "", v.Body
	if rest, ok := strings.CutPrefix(body, AskUserMarker); ok {
		lead, body = AskUserMarker+"\n", strings.TrimSpace(rest)
	}
	text := []rune(body)
	all := maxReviewBody - utf8.RuneCountInString(lead+sep)
	room := max(all-len(text), foldedFindings) - len(more)
	findings := "Blocking findings (GitHub did not take their lines, so they are here):"
	used := len(findings)
	for _, c := range v.Comments {
		f := fmt.Sprintf("\n\n**%s:%d**\n\n%s", c.Path, c.Line, c.Body)
		if used+utf8.RuneCountInString(f) > room {
			findings, used = findings+more, used+len(more)
			break
		}
		findings, used = findings+f, used+utf8.RuneCountInString(f)
	}
	if left := all - used; len(text) > left {
		body = cut + string(text[len(text)-left+len(cut):])
	}
	return lead + findings + sep + body
}

const logTime = "20060102T150405Z"

// LogName is the name of the file that keeps the output of the run on t
// that started at now, in Config.LogDir.
func LogName(t Target, now time.Time) string {
	return fmt.Sprintf("%s%.12s-%s.json", logPrefix(t), t.Head, now.UTC().Format(logTime))
}

func logPrefix(t Target) string {
	return fmt.Sprintf("%s-%d-", strings.ReplaceAll(t.Repo, "/", "-"), t.N)
}

// Kept finds, among the outputs that cage keeps in dir, the verdict that was
// posted as t.Previous, a request for changes. GitHub's copy is not enough
// to start the next review from: whoever may write to the pull request can
// edit or delete the line comments. The output does not say whether it was
// posted, so the one is taken whose text is the review's; false for none.
func Kept(dir string, t Target) (Verdict, bool, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return Verdict{}, false, err
	}
	// The latest first: the names of one pull request's differ in the
	// commit and the time.
	type run struct{ name, at string }
	var runs []run
	for _, e := range entries {
		rest, ok := strings.CutPrefix(e.Name(), logPrefix(t))
		commit, at, ok2 := strings.Cut(rest, "-")
		if !ok || !ok2 || len(commit) != 12 || len(at) != len(logTime+".json") {
			continue
		}
		// The commit is empty when the base was changed since.
		if t.Previous.CommitID == "" || strings.HasPrefix(t.Previous.CommitID, commit) {
			runs = append(runs, run{e.Name(), at})
		}
	}
	slices.SortFunc(runs, func(a, b run) int { return strings.Compare(b.at, a.at) })
	same := func(posted string) bool {
		return strings.TrimSpace(posted) == strings.TrimSpace(plain(t.Previous.Body))
	}
	for _, r := range runs {
		out, err := os.ReadFile(filepath.Join(dir, r.name))
		if err != nil {
			return Verdict{}, false, err
		}
		v, err := ReadVerdict(out)
		if err == nil && v.Verdict == VerdictRequestChanges && (same(v.Body) || same(v.Folded())) {
			return v, true, nil
		}
	}
	return Verdict{}, false, nil
}

// plain is s as valid text without control characters, other than newline
// and tab.
func plain(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if r == utf8.RuneError || unicode.IsControl(r) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, ""))
}

func clip(s string) string {
	s = plain(s)
	if len(s) > 40 {
		s = strings.ToValidUTF8(s[:40], "")
	}
	return s
}
