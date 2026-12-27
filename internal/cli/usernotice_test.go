package cli

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yagihash/cage/internal/gate"
	"github.com/yagihash/cage/internal/notice"
	"github.com/yagihash/cage/internal/review"
)

const noticeHead = "0123456789abcdef0123456789abcdef01234567"

func testUserReviews(path string) *userReviews {
	return &userReviews{path: path, repo: "o/r", user: "alice", now: time.Now, log: slog.New(slog.NewTextHandler(io.Discard, nil)), done: map[string]bool{}}
}

func readNotices(t *testing.T, path string) []notice.Notice {
	t.Helper()
	ns, err := notice.Read(path, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	return ns
}

// fakeAsker records cage review's asks of the user.
type fakeAsker struct {
	comments, requests int
	fail               error
}

func (f *fakeAsker) Comment(context.Context, string, int, string, string) error {
	f.comments++
	return f.fail
}

func (f *fakeAsker) RequestReview(context.Context, string, int, string) error {
	f.requests++
	return f.fail
}

// The gate's wait for the user is told once per head, with the pull
// request, why, and the task of its branch; a restarted gate (a new
// userReviews) does not tell it again, and a new head is told anew.
func TestUserReviewNoticeOfTheGate(t *testing.T) {
	path := filepath.Join(t.TempDir(), notice.File)
	pr := gate.PullRequest{Number: 7, HeadSHA: noticeHead, HeadRef: "cage/00012-keen-otter", HeadRepo: "o/r"}
	d := gate.Decision{NeedsUser: true, Missing: []string{"the user has not approved the head commit (.github/x.yml is in a place where any change needs the user)"}, KeyFiles: []string{".github/x.yml"}}
	u := testUserReviews(path)
	for range 3 {
		u.gate(context.Background(), "o/r", pr, d)
	}
	testUserReviews(path).gate(context.Background(), "o/r", pr, d)
	ns := readNotices(t, path)
	if len(ns) != 1 {
		t.Fatalf("%d notices: %v", len(ns), ns)
	}
	n := ns[0]
	if n.Kind != notice.UserReview || n.Task != "00012-keen-otter" || !strings.Contains(n.Text, "https://github.com/o/r/pull/7") || !strings.Contains(n.Text, ".github/x.yml") || !strings.Contains(n.Text, "the user has not approved") {
		t.Errorf("notice %+v", n)
	}
	pr.HeadSHA = strings.Repeat("f", 40)
	u.gate(context.Background(), "o/r", pr, d)
	if ns := readNotices(t, path); len(ns) != 2 {
		t.Errorf("a new head: %d notices", len(ns))
	}
}

// A pull request that is no task's, or a fork's, is named by itself.
func TestUserReviewNoticeTask(t *testing.T) {
	u := testUserReviews("")
	for _, c := range []struct{ repo, headRepo, branch, want string }{
		{"o/r", "o/r", "cage/00012-keen-otter/2", "00012-keen-otter"},
		{"o/r", "o/r", "feature", "o/r#7"},
		{"o/r", "fork/r", "cage/00012-keen-otter", "o/r#7"},
		{"o/other", "o/other", "cage/00012-keen-otter", "o/other#7"},
	} {
		if got := u.task(c.repo, c.headRepo, c.branch, 7); got != c.want {
			t.Errorf("task(%v) = %q, want %q", c, got, c.want)
		}
	}
}

// cage review's hand-over and its ask again each tell the operator once
// per head, and only when the ask went out.
func TestUserReviewNoticeOfReview(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), notice.File)
	u := testUserReviews(path)
	gh := &fakeAsker{}
	tg := review.Target{Repo: "o/r", N: 3, Head: noticeHead, HeadRepo: "o/r", Branch: "cage/00013-calm-heron"}
	hand := handOver(gh, "yagihash", u, u.log)
	for range 2 {
		if err := hand(ctx, tg); err != nil {
			t.Fatal(err)
		}
	}
	ns := readNotices(t, path)
	if gh.comments != 2 || len(ns) != 1 || ns[0].Task != "00013-calm-heron" || ns[0].Kind != notice.UserReview || !strings.Contains(ns[0].Text, "https://github.com/o/r/pull/3") || !strings.Contains(ns[0].Text, "handed the pull request to the user") {
		t.Fatalf("hand-over: comments %d, notices %v", gh.comments, ns)
	}

	// The ask again, on a later head of another pull request.
	tg2 := review.Target{Repo: "o/r", N: 4, Head: noticeHead, HeadRepo: "o/r", Branch: "feature"}
	ask := askUserAgain(gh, "yagihash", u)
	gh.fail = errors.New("502")
	if err := ask(ctx, tg2); err == nil {
		t.Fatal("a failed ask succeeded")
	}
	if ns := readNotices(t, path); len(ns) != 1 {
		t.Fatalf("a failed ask told: %v", ns)
	}
	gh.fail = nil
	for range 2 {
		if err := ask(ctx, tg2); err != nil {
			t.Fatal(err)
		}
	}
	ns = readNotices(t, path)
	if len(ns) != 2 || ns[1].Task != "o/r#4" || !strings.Contains(ns[1].Text, "change request on an older commit") {
		t.Fatalf("ask again: %v", ns)
	}
	// The gate on the same head asks the same approval: nothing more.
	u.gate(ctx, "o/r", gate.PullRequest{Number: 4, HeadSHA: noticeHead, HeadRepo: "o/r", HeadRef: "feature"}, gate.Decision{NeedsUser: true})
	if ns := readNotices(t, path); len(ns) != 2 {
		t.Errorf("the gate told again: %v", ns)
	}
	// After a hand-over the reviewer may approve the same head: the gate's
	// wait for the user's approval is told, once.
	for range 2 {
		u.gate(ctx, "o/r", gate.PullRequest{Number: 3, HeadSHA: noticeHead, HeadRepo: "o/r", HeadRef: "cage/00013-calm-heron"}, gate.Decision{NeedsUser: true})
	}
	ns = readNotices(t, path)
	if len(ns) != 3 || ns[2].Task != "00013-calm-heron" || !strings.Contains(ns[2].Text, "the gate waits") {
		t.Errorf("the gate after a hand-over: %v", ns)
	}
}

// A head read again at the developer's ask may be handed over once more
// after the user's word: each reading's hand-over is told once.
func TestEachReadingsHandOverIsTold(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), notice.File)
	u := testUserReviews(path)
	hand := handOver(&fakeAsker{}, "yagihash", u, u.log)
	tg := review.Target{Repo: "o/r", N: 3, Head: noticeHead, HeadRepo: "o/r", Branch: "cage/00013-calm-heron"}
	for _, reread := range []int{0, 2, 2, 4} {
		tg.Reread = reread
		if err := hand(ctx, tg); err != nil {
			t.Fatal(err)
		}
	}
	if ns := readNotices(t, path); len(ns) != 3 {
		t.Errorf("notices = %v; want 3, one for each reading", ns)
	}
}

// The release pull request waits for the user at every head, and each merge
// moves the head: that it waits is told once. A fork's branch of the same
// name is no release. Once the user approved a head, the next head that
// waits is told again: the approval went with the old one.
func TestUserReviewNoticeOfTheReleaseIsOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), notice.File)
	d := gate.Decision{NeedsUser: true, Missing: []string{"the user has not approved the head commit"}}
	pr := gate.PullRequest{Repo: "o/r", Number: 9, HeadRef: "tagpr-from-v1.2.3", HeadRepo: "o/r"}
	for _, c := range []struct {
		number   int
		headRepo string
		want     int
	}{{9, "o/r", 1}, {10, "o/r", 2}, {11, "fork/r", 4}} {
		pr.Number, pr.HeadRepo = c.number, c.headRepo
		for _, h := range []string{"a", "b"} {
			pr.HeadSHA = strings.Repeat(h, 40)
			testUserReviews(path).gate(context.Background(), "o/r", pr, d)
		}
		if ns := readNotices(t, path); len(ns) != c.want {
			t.Errorf("#%d of %s: %d notices, want %d", c.number, c.headRepo, len(ns), c.want)
		}
	}
	pr.Number, pr.HeadRepo = 9, "o/r"
	pr.Reviews = []gate.Review{{Login: "bob", State: "APPROVED", ID: 5}, {Login: "Alice", State: "COMMENTED", ID: 6}}
	testUserReviews(path).gate(context.Background(), "o/r", pr, d)
	if ns := readNotices(t, path); len(ns) != 4 {
		t.Errorf("after another's approval and a comment: %d notices, want 4", len(ns))
	}
	pr.Reviews = append(pr.Reviews, gate.Review{Login: "Alice", State: "DISMISSED", ID: 7})
	for _, h := range []string{"c", "d"} {
		pr.HeadSHA = strings.Repeat(h, 40)
		testUserReviews(path).gate(context.Background(), "o/r", pr, d)
	}
	if ns := readNotices(t, path); len(ns) != 5 {
		t.Errorf("after the user's approval: %d notices, want 5", len(ns))
	}
}

// The release that merged is told once, by a restarted gate too.
func TestReleaseMergedNotice(t *testing.T) {
	path := filepath.Join(t.TempDir(), notice.File)
	for range 2 {
		if err := testUserReviews(path).released(context.Background(), "O/r", gate.Merged{Number: 7, Title: "Release for v1.2.3", Release: true}); err != nil {
			t.Fatal(err)
		}
	}
	ns := readNotices(t, path)
	if len(ns) != 1 || ns[0].Kind != notice.ReleaseMerged || ns[0].Task != "O/r#7" || !strings.Contains(ns[0].Text, "https://github.com/O/r/pull/7 (Release for v1.2.3)") {
		t.Errorf("notices %+v", ns)
	}
}
