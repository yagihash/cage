package cli

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"reflect"
	"testing"

	"github.com/yagihash/cage/internal/review"
)

type fakeChanges map[string]map[string]string // by commit

func (f fakeChanges) Changes(_ context.Context, _, _, commit string) (map[string]string, error) {
	if c, ok := f[commit]; ok {
		return c, nil
	}
	return nil, errors.New("no such commit")
}

// What cannot be compared is told as nothing: all is then reviewed.
func TestSince(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	gh := fakeChanges{"prev": {"a": "1", "b": "1"}, "head": {"a": "1", "b": "2"}}
	target := func(prev, head, base string) review.Target {
		return review.Target{Repo: "o/r", N: 7, Head: head, Base: base, HasPrevious: true, Previous: review.Previous{CommitID: prev}}
	}
	if got := since(context.Background(), gh, target("prev", "head", "main"), log); !reflect.DeepEqual(got, &review.Since{Changed: []string{"b"}}) {
		t.Errorf("got %+v", got)
	}
	for name, tg := range map[string]review.Target{
		"the previous commit is gone":      target("gone", "head", "main"),
		"the head cannot be read":          target("prev", "unknown", "main"),
		"the previous verdict has no head": target("", "head", "main"),
		"the base branch is not known":     target("prev", "head", ""),
		"no previous verdict":              {Repo: "o/r", N: 7, Head: "head", Base: "main"},
	} {
		if got := since(context.Background(), gh, tg, log); got != nil {
			t.Errorf("%s: %+v", name, got)
		}
	}
}
