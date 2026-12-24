package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/yagihash/cage/internal/gate"
	"github.com/yagihash/cage/internal/review"
	"github.com/yagihash/cage/internal/testenv"
)

// fakePoster is GitHub as postVerdict sees it: it keeps what was posted,
// in order.
type fakePoster struct {
	state, head string
	// position, when set, is read instead of state and head on main.
	position func() gate.Position
	// reviewErrs are the answers to the posts of the review, in order;
	// then it is taken.
	reviewErrs []error
	requestErr error
	threads    map[int64]gate.ThreadComment
	calls      []string
}

func (f *fakePoster) Position(context.Context, string, int) (gate.Position, error) {
	if f.position != nil {
		return f.position(), nil
	}
	return gate.Position{State: f.state, Head: f.head, Base: "main"}, nil
}
func (f *fakePoster) RequestReview(_ context.Context, _ string, _ int, login string) error {
	f.calls = append(f.calls, "request "+login)
	return f.requestErr
}
func (f *fakePoster) Review(_ context.Context, _ string, n int, sha, event, body string, comments []gate.LineComment) error {
	f.calls = append(f.calls, fmt.Sprintf("review #%d %s %s %d %q", n, sha, event, len(comments), body))
	if len(f.reviewErrs) > 0 {
		err := f.reviewErrs[0]
		f.reviewErrs = f.reviewErrs[1:]
		return err
	}
	return nil
}
func (f *fakePoster) ThreadComment(_ context.Context, _ string, id int64) (gate.ThreadComment, error) {
	c, ok := f.threads[id]
	if !ok {
		return c, errors.New("not found")
	}
	return c, nil
}
func (f *fakePoster) Reply(_ context.Context, _ string, n int, id int64, body string) error {
	f.calls = append(f.calls, fmt.Sprintf("reply #%d %d %s", n, id, body))
	return nil
}

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

var verdictTarget = review.Target{Repo: "o/r", N: 7, Head: sha, Base: "main"}

func unprocessable() error {
	return &gate.StatusError{Code: http.StatusUnprocessableEntity}
}

// The review goes on the commit the reviewer was started on, with the
// user asked first and the reviewer's own threads answered last.
func TestPostVerdictPostsTheReviewOnTheHead(t *testing.T) {
	gh := &fakePoster{state: gate.StateOpen, head: sha, threads: map[int64]gate.ThreadComment{
		11: {Author: "a-review[bot]", Pull: 7},
		12: {Author: "mallory", Pull: 7},                    // someone else's thread
		13: {Author: "a-review[bot]", Pull: 8},              // another pull request's
		14: {Author: "a-review[bot]", Pull: 7, Reply: true}, // not a thread's first comment
	}}
	v := review.Verdict{Verdict: review.VerdictApprove, Body: "fine", RequestUserReview: true,
		Replies: []review.VerdictReply{{CommentID: 11, Body: "Fixed in abc: a"}, {CommentID: 12, Body: "Fixed in abc: b"}, {CommentID: 13, Body: "Fixed in abc: c"}, {CommentID: 14, Body: "Fixed in abc: d"}, {CommentID: 99, Body: "Fixed in abc: e"}}}
	posted, err := postVerdict(context.Background(), gh, "a-review[bot]", "alice", verdictTarget, v, quiet(), nil)
	if err != nil || !posted {
		t.Fatalf("posted %v, err %v", posted, err)
	}
	want := []string{"request alice", fmt.Sprintf("review #7 %s APPROVE 0 %q", sha, "fine"), "reply #7 11 Fixed in abc: a"}
	if !slices.Equal(gh.calls, want) {
		t.Errorf("calls = %q, want %q", gh.calls, want)
	}
}

// A verdict on a commit that is no longer the head, or on a pull request
// that ended, is not posted.
func TestPostVerdictPostsNothingOnAPullRequestThatMovedOn(t *testing.T) {
	for name, gh := range map[string]*fakePoster{
		"a new head": {state: gate.StateOpen, head: strings.Repeat("b", 40)},
		"closed":     {state: gate.StateClosed, head: sha},
		"merged":     {state: gate.StateMerged, head: sha},
	} {
		posted, err := postVerdict(context.Background(), gh, "a-review[bot]", "alice", verdictTarget, review.Verdict{Verdict: review.VerdictApprove, Body: "fine", RequestUserReview: true}, quiet(), nil)
		if err != nil || posted || len(gh.calls) != 0 {
			t.Errorf("%s: posted %v, err %v, calls %q", name, posted, err, gh.calls)
		}
	}
}

// The head may be the commit that was read and the review still be of
// another diff: the base is another one, or either left and came back while
// the reviewer read. The timeline tells the last two.
func TestPostVerdictPostsNothingWhenTheHeadOrTheBaseMovedMeanwhile(t *testing.T) {
	forced := map[string]any{"event": "head_ref_force_pushed", "created_at": "2026-12-01T10:00:00Z"}
	rebased := map[string]any{"event": "base_ref_changed", "created_at": "2026-12-01T10:00:00Z"}
	merged := map[string]any{"event": "automatic_base_change_succeeded", "created_at": "2026-12-01T10:00:00Z"}
	for name, c := range map[string]struct {
		target review.Target
		events []map[string]any
		want   bool
	}{
		"nothing moved":                          {verdictTarget, nil, true},
		"it all moved before the review":         {review.Target{Repo: "o/r", N: 7, Head: sha, Base: "main", BaseChanges: 1, HeadRewrites: 1}, []map[string]any{forced, rebased}, true},
		"another base":                           {review.Target{Repo: "o/r", N: 7, Head: sha, Base: "lower"}, nil, false},
		"the one below merged":                   {review.Target{Repo: "o/r", N: 7, Head: sha, Base: "lower"}, []map[string]any{merged}, false},
		"the base left and came back":            {verdictTarget, []map[string]any{rebased, rebased}, false},
		"the head was pushed away and back":      {verdictTarget, []map[string]any{forced, forced}, false},
		"one more force push than when it began": {review.Target{Repo: "o/r", N: 7, Head: sha, Base: "main", HeadRewrites: 1}, []map[string]any{forced, forced}, false},
	} {
		t.Run(name, func(t *testing.T) {
			testenv.NeedsPorts(t)
			var posts []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodPost:
					posts = append(posts, r.URL.Path)
					w.Write([]byte("{}"))
				case strings.HasSuffix(r.URL.Path, "/timeline"):
					json.NewEncoder(w).Encode(c.events)
				default:
					json.NewEncoder(w).Encode(map[string]any{"number": 7, "state": "open", "base": map[string]any{"ref": "main"}, "head": map[string]any{"sha": sha}})
				}
			}))
			defer srv.Close()
			gh := &gate.GitHub{Base: srv.URL, HTTPClient: srv.Client(), Token: func(context.Context, string) (string, error) { return "t", nil }}
			posted, err := postVerdict(context.Background(), gh, "a-review[bot]", "alice", c.target, review.Verdict{Verdict: review.VerdictApprove, Body: "fine", RequestUserReview: true}, quiet(), nil)
			if err != nil || posted != c.want || (len(posts) > 0) != c.want {
				t.Errorf("posted %v, err %v, posts %q; want %v", posted, err, posts, c.want)
			}
		})
	}
}

// The wait before the review is posted again is long enough for the pull
// request to move.
func TestPostVerdictLooksAgainBeforeItTriesAgain(t *testing.T) {
	gh := &fakePoster{reviewErrs: []error{errors.New("502")}}
	reads := 0
	gh.position = func() gate.Position {
		reads++
		p := gate.Position{State: gate.StateOpen, Head: sha, Base: "main"}
		if reads > 1 {
			p.Base = "other"
		}
		return p
	}
	posted, err := postVerdict(context.Background(), gh, "a-review[bot]", "alice", verdictTarget, review.Verdict{Verdict: review.VerdictApprove, Body: "fine"}, quiet(), []time.Duration{time.Millisecond})
	if err != nil || posted || len(gh.calls) != 1 {
		t.Errorf("posted %v, err %v, calls %q", posted, err, gh.calls)
	}
}

// An Approve never stands without the user asked, when the reviewer wants
// the user: a failed ask posts no review. GitHub's refusal to ask the
// pull request's author is no failure.
func TestPostVerdictAsksTheUserBeforeItApproves(t *testing.T) {
	v := review.Verdict{Verdict: review.VerdictApprove, Body: "fine", RequestUserReview: true}
	gh := &fakePoster{state: gate.StateOpen, head: sha, requestErr: errors.New("connection reset")}
	if posted, err := postVerdict(context.Background(), gh, "a-review[bot]", "alice", verdictTarget, v, quiet(), nil); err == nil || posted || len(gh.calls) != 1 {
		t.Errorf("posted %v, err %v, calls %q", posted, err, gh.calls)
	}
	gh = &fakePoster{state: gate.StateOpen, head: sha, requestErr: unprocessable()}
	if posted, err := postVerdict(context.Background(), gh, "a-review[bot]", "alice", verdictTarget, v, quiet(), nil); err != nil || !posted || len(gh.calls) != 2 {
		t.Errorf("the user's own pull request: posted %v, err %v, calls %q", posted, err, gh.calls)
	}
}

// Line comments GitHub refuses go in the body; a failure of GitHub's is
// tried again, a refusal is not.
func TestPostVerdictFoldsRefusedLinesAndTriesAgain(t *testing.T) {
	v := review.Verdict{Verdict: review.VerdictRequestChanges, Body: "summary", Comments: []review.VerdictComment{{Path: "a.go", Line: 900, Body: "breaks"}}}
	gh := &fakePoster{state: gate.StateOpen, head: sha, reviewErrs: []error{unprocessable(), errors.New("502")}}
	posted, err := postVerdict(context.Background(), gh, "a-review[bot]", "alice", verdictTarget, v, quiet(), []time.Duration{time.Millisecond})
	if err != nil || !posted || len(gh.calls) != 3 {
		t.Fatalf("posted %v, err %v, calls %q", posted, err, gh.calls)
	}
	if last := gh.calls[2]; !strings.Contains(last, "REQUEST_CHANGES 0 ") || !strings.Contains(last, "a.go:900") || !strings.Contains(last, "breaks") {
		t.Errorf("the folded review = %s", last)
	}
	// Refused without line comments: nothing to change, so it fails at once.
	gh = &fakePoster{state: gate.StateOpen, head: sha, reviewErrs: []error{unprocessable()}}
	if posted, err := postVerdict(context.Background(), gh, "a-review[bot]", "alice", verdictTarget, review.Verdict{Verdict: review.VerdictApprove, Body: "fine"}, quiet(), []time.Duration{time.Millisecond}); err == nil || posted || len(gh.calls) != 1 {
		t.Errorf("refused: posted %v, err %v, calls %q", posted, err, gh.calls)
	}
	// A failure that lasts ends the try.
	gh = &fakePoster{state: gate.StateOpen, head: sha, reviewErrs: []error{errors.New("502"), errors.New("502")}}
	if posted, err := postVerdict(context.Background(), gh, "a-review[bot]", "alice", verdictTarget, review.Verdict{Verdict: review.VerdictApprove, Body: "fine"}, quiet(), []time.Duration{time.Millisecond}); err == nil || posted || len(gh.calls) != 2 {
		t.Errorf("failing: posted %v, err %v, calls %q", posted, err, gh.calls)
	}
}
