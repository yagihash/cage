package cli

import (
	"context"
	"io"
	"testing"

	"github.com/yagihash/cage/internal/review"
)

// A pull request whose worktree could never be made has no row: the give-up
// is kept all the same, for the dispatcher and the user to read.
func TestAGiveUpIsKeptWithoutAReviewRow(t *testing.T) {
	dir, _, _ := taskFixture(t, "claude")
	c := loadTaskConfig(t, dir)
	ctx := context.Background()
	tgt := review.Target{Repo: "o/r", N: 1, Head: sha}
	old := fetchBase
	fetchBase = func(*safeGit, string, string) error { return io.ErrUnexpectedEOF }
	_, err := reviewTask(ctx, c, tgt, reviewToken)
	fetchBase = old
	if err == nil {
		t.Fatal("a failed fetch went on")
	}
	if err := giveUp(ctx, c, tgt); err != nil {
		t.Fatal(err)
	}
	if gave, err := gaveUp(ctx, c, tgt, false); err != nil || !gave {
		t.Errorf("gave up = %v, %v", gave, err)
	}
	store, err := openStore(c)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if head, err := store.Reviews().Retry(ctx, "o/r", 1); err != nil || head != sha {
		t.Fatalf("retry: %s, %v", head, err)
	}
	// The row serves the review once the worktree can be made.
	if _, err := reviewTask(ctx, c, tgt, reviewToken); err != nil {
		t.Error(err)
	}
}
