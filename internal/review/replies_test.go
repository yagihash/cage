package review

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestTheRepliesAreBounded(t *testing.T) {
	if got := joinReplies([]string{"a", "b"}); got != "a\n\n---\n\nb" {
		t.Errorf("short answers: %q", got)
	}
	long := strings.Repeat("あ", 30000)
	got := joinReplies([]string{"first", long, long, "last" + long})
	if len(got) > maxQuoted+200 || !strings.HasPrefix(got, "(2 earlier comments left out") || !strings.Contains(got, "last") {
		t.Errorf("%d bytes, starting %.60q", len(got), got)
	}
	got = joinReplies([]string{"first", strings.Repeat("あ", 80000)})
	if len(got) > maxQuoted+200 || !utf8.ValidString(got) || !strings.Contains(got, "cut here") {
		t.Errorf("one answer past the bound: %d bytes", len(got))
	}
}
