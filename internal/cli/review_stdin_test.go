package cli

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/yagihash/cage/internal/review"
)

// The task is not an argument, whose size the system bounds: the developer
// writes a part of it.
func TestTheReviewersTaskGoesOnStdin(t *testing.T) {
	dir := t.TempDir()
	writeFollowUpsConfig(t, dir)
	cfg, err := review.LoadConfig(dir + "/review.yaml")
	if err != nil {
		t.Fatal(err)
	}
	self := dir + "/cage"
	if err := os.WriteFile(self, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > "+dir+"/args\ncat > "+dir+"/stdin\necho '{}'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	env, _, _ := testEnv(dir)
	task := strings.Repeat("the task ", 1<<18) // past what arguments may hold
	if _, err := launchReviewer(context.Background(), self, cfg, "00007-keen-otter", "p", task, review.Target{Repo: "o/r", N: 3, Head: sha}, env); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(dir + "/stdin"); err != nil || string(b) != task {
		t.Errorf("stdin has %d bytes, %v; want %d", len(b), err, len(task))
	}
	if b, err := os.ReadFile(dir + "/args"); err != nil || strings.Contains(string(b), "the task") {
		t.Errorf("the task is in the arguments, or %v", err)
	}
}
