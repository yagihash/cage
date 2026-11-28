package cli

import (
	"context"
	"os/exec"
	"strings"
	"testing"

	"github.com/yagihash/cage/internal/review"
)

func TestCheckOutRefusesAWorktreeThatNamesDrivers(t *testing.T) {
	for _, key := range []string{"filter.x.smudge", "diff.x.textconv", "merge.x.driver", "include.path"} {
		dir := t.TempDir()
		for _, args := range [][]string{{"init", "-q", dir}, {"-C", dir, "config", key, "touch /tmp/pwned"}} {
			if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v %s", args, err, out)
			}
		}
		err := checkOut(context.Background(), dir, review.Target{Repo: "o/r", N: 1, Head: "abc"})
		if err == nil || !strings.Contains(err.Error(), "refused") {
			t.Errorf("%s: err = %v", key, err)
		}
	}
}
