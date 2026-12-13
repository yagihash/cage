package cli

import (
	"bytes"
	"context"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yagihash/cage/internal/layout"
	"github.com/yagihash/cage/internal/notice"
)

func TestNoticesPrintsOneLineEach(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	dir := writeProject(t)
	l, _ := layout.For("rivus")
	now := time.Now()
	for i, n := range []notice.Notice{
		{Time: now.Add(-48 * time.Hour), Task: "old", Kind: notice.ReviewStuck, Text: "stale"},
		{Time: now.Add(-time.Hour), Task: "add-x", Kind: notice.DesignQuestion, Text: "which one?\n\nA or B"},
	} {
		if err := notice.Append(l.Notices(), n); err != nil {
			t.Fatal(i, err)
		}
	}
	env, out, errb := testEnv(dir)
	if code := Main(context.Background(), []string{"cage", "notices"}, env); code != 0 || strings.Count(out.String(), "\n") != 2 {
		t.Fatalf("exit code %d, out %q, stderr %q", code, out.String(), errb.String())
	}
	env, out, _ = testEnv(dir)
	if code := Main(context.Background(), []string{"cage", "notices", "--since", "2h"}, env); code != 0 ||
		!strings.HasSuffix(out.String(), "design_question add-x: which one? A or B\n") || strings.Contains(out.String(), "old") {
		t.Errorf("--since 2h: %d, %q", code, out.String())
	}
	env, _, errb = testEnv(t.TempDir())
	if code := Main(context.Background(), []string{"cage", "notices"}, env); code == 0 {
		t.Errorf("outside a project directory: stderr %q", errb.String())
	}
}

// safeBuf is read by the test while the command writes to it.
type safeBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *safeBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *safeBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

func TestNoticesFollowPrintsOnlyNewOnes(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	old := noticePoll
	noticePoll = 5 * time.Millisecond
	t.Cleanup(func() { noticePoll = old })
	dir := writeProject(t)
	l, _ := layout.For("rivus")
	if err := notice.Append(l.Notices(), notice.Notice{Time: time.Now(), Task: "before", Kind: notice.ReviewStuck, Text: "start"}); err != nil {
		t.Fatal(err)
	}
	env, _, _ := testEnv(dir)
	out := &safeBuf{}
	env.Stdout = out
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int)
	go func() { done <- Main(ctx, []string{"cage", "notices", "--follow"}, env) }()
	time.Sleep(50 * time.Millisecond)
	if err := notice.Append(l.Notices(), notice.Notice{Time: time.Now(), Task: "after", Kind: notice.DesignQuestion, Text: "now"}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(out.String(), "after") && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	if code := <-done; code != 0 {
		t.Errorf("exit code %d", code)
	}
	if got := out.String(); strings.Contains(got, "before") || strings.Count(got, "\n") != 1 || !strings.Contains(got, "design_question after: now") {
		t.Errorf("out = %q", got)
	}
}

// runNext runs cage notices --next with args and returns its output, the
// exit code and whether it ended within the time.
func runNext(t *testing.T, dir string, wait time.Duration, args ...string) (string, int, bool) {
	t.Helper()
	env, _, _ := testEnv(dir)
	out := &safeBuf{}
	env.Stdout = out
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan int, 1)
	go func() { done <- Main(ctx, append([]string{"cage", "notices", "--next"}, args...), env) }()
	select {
	case code := <-done:
		return out.String(), code, true
	case <-time.After(wait):
		cancel()
		<-done
		return out.String(), 0, false
	}
}

func fastNotices(t *testing.T) {
	t.Helper()
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	p, s := noticePoll, noticeSettle
	noticePoll, noticeSettle = 5*time.Millisecond, 30*time.Millisecond
	t.Cleanup(func() { noticePoll, noticeSettle = p, s })
}

func TestNoticesNextPrintsWhatIsAfterTheCursorAtOnce(t *testing.T) {
	fastNotices(t)
	dir := writeProject(t)
	l, _ := layout.For("rivus")
	t0 := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	for _, task := range []string{"a", "b", "c"} {
		notice.Append(l.Notices(), notice.Notice{Time: t0, Task: task, Kind: notice.ReviewStuck, Text: "x"})
	}
	notice.Append(l.Notices(), notice.Notice{Time: t0.Add(time.Second), Task: "d", Kind: notice.DesignQuestion, Text: "q"})
	cur := notice.Cursor{Time: t0, N: 2}.String()
	out, code, ended := runNext(t, dir, 5*time.Second, "--after", cur)
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if !ended || code != 0 || len(lines) != 2 ||
		!strings.HasPrefix(lines[0], "[2026-12-13T10:00:00Z_3] ") || !strings.Contains(lines[0], "review_stuck c: x") ||
		!strings.HasPrefix(lines[1], "[2026-12-13T10:00:01Z_1] ") || !strings.Contains(lines[1], "design_question d: q") {
		t.Fatalf("ended %v, code %d, out %q", ended, code, out)
	}
	// Its last cursor takes up where it ended: nothing is left, so it waits.
	last := lines[1][1:strings.Index(lines[1], "]")]
	if out, _, ended := runNext(t, dir, 100*time.Millisecond, "--after", last); ended || out != "" {
		t.Errorf("with the last cursor: ended %v, out %q", ended, out)
	}
}

func TestNoticesNextWaitsForANewOneAndBatchesABurst(t *testing.T) {
	fastNotices(t)
	dir := writeProject(t)
	l, _ := layout.For("rivus")
	notice.Append(l.Notices(), notice.Notice{Time: time.Now(), Task: "before", Kind: notice.ReviewStuck, Text: "old"})
	go func() {
		time.Sleep(50 * time.Millisecond)
		now := time.Now()
		notice.Append(l.Notices(), notice.Notice{Time: now, Task: "one", Kind: notice.DesignQuestion, Text: "1"})
		notice.Append(l.Notices(), notice.Notice{Time: now, Task: "two", Kind: notice.DesignQuestion, Text: "2"})
	}()
	out, code, ended := runNext(t, dir, 5*time.Second)
	if !ended || code != 0 || strings.Contains(out, "before") || strings.Count(out, "\n") != 2 ||
		!strings.Contains(out, "one: 1") || !strings.Contains(out, "two: 2") ||
		!strings.Contains(out, "_1] ") || !strings.Contains(out, "_2] ") {
		t.Errorf("ended %v, code %d, out %q", ended, code, out)
	}
}

func TestNoticesNextFileMissingOrRotated(t *testing.T) {
	fastNotices(t)
	dir := writeProject(t)
	l, _ := layout.For("rivus")
	// No file yet: it waits, and a notice that makes the file ends it.
	go func() {
		time.Sleep(50 * time.Millisecond)
		notice.Append(l.Notices(), notice.Notice{Time: time.Now(), Task: "first", Kind: notice.PlannerStopped, Text: "x"})
	}()
	if out, _, ended := runNext(t, dir, 5*time.Second); !ended || !strings.Contains(out, "planner_stopped first: x") {
		t.Fatalf("no file: ended %v, out %q", ended, out)
	}
	// The file is rotated while it waits: the notice in the new file comes.
	cur := notice.Cursor{Time: time.Now(), N: 1}.String()
	go func() {
		time.Sleep(50 * time.Millisecond)
		os.Rename(l.Notices(), l.Notices()+".1")
		notice.Append(l.Notices(), notice.Notice{Time: time.Now().Add(time.Minute), Task: "after-rotation", Kind: notice.GoalsReached, Text: "y"})
	}()
	if out, _, ended := runNext(t, dir, 5*time.Second, "--after", cur); !ended || !strings.Contains(out, "goals_reached after-rotation: y") || strings.Count(out, "\n") != 1 {
		t.Errorf("rotated: ended %v, out %q", ended, out)
	}
}

func TestNoticesNextFlags(t *testing.T) {
	fastNotices(t)
	dir := writeProject(t)
	for _, args := range [][]string{
		{"--next", "--follow"}, {"--next", "--since", "1h"}, {"--after", "2026-12-13T10:00:00Z_1"}, {"--next", "--after", "bogus"},
	} {
		env, _, errb := testEnv(dir)
		if code := Main(context.Background(), append([]string{"cage", "notices"}, args...), env); code == 0 || errb.Len() == 0 {
			t.Errorf("%v: exit code %d, stderr %q", args, code, errb.String())
		}
	}
}
