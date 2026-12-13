package cli

import (
	"bytes"
	"context"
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
