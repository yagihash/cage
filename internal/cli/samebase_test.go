package cli

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"

	"github.com/yagihash/cage/internal/review"
)

type fakeMergeBases map[string]string // by commit; a missing commit cannot be read

func (f fakeMergeBases) MergeBase(_ context.Context, repo, base, commit string) (string, error) {
	if repo != "o/r" || base != "main" {
		return "", errors.New("unexpected " + repo + " " + base)
	}
	sha, ok := f[commit]
	if !ok {
		return "", errors.New("not found")
	}
	return sha, nil
}

// A later review reads only the diff since the previous verdict when the
// two commits have the same merge base with the base branch. After a merge
// of the base into the branch, or a rebase, or when GitHub cannot tell,
// it does not.
func TestSameBase(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	bases := fakeMergeBases{"prev": "m1", "next": "m1", "merged-main": "m2"}
	target := func(prev, head string) review.Target {
		return review.Target{Repo: "o/r", N: 7, Head: head, Base: "main", HasPrevious: true, Previous: review.Previous{CommitID: prev}}
	}
	for name, c := range map[string]struct {
		t    review.Target
		want bool
	}{
		"commits on the same base":         {target("prev", "next"), true},
		"the base was merged in":           {target("prev", "merged-main"), false},
		"the previous commit is gone":      {target("gone", "next"), false},
		"the head cannot be compared":      {target("prev", "unknown"), false},
		"the same commit, read again":      {target("prev", "prev"), true},
		"no previous verdict":              {review.Target{Repo: "o/r", N: 7, Head: "next", Base: "main"}, false},
		"the base branch is not known":     {review.Target{Repo: "o/r", N: 7, Head: "next", HasPrevious: true, Previous: review.Previous{CommitID: "prev"}}, false},
		"the previous verdict has no head": {target("", "next"), false},
	} {
		if got := sameBase(context.Background(), bases, c.t, log); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}
