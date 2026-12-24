package cli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/yagihash/cage/internal/state"
)

// A start the store refuses removes the worktree it made, and only that: a
// task that waits again after a design question has the work of its earlier
// runs in its worktree, which may not be pushed.
func TestARefusedStartKeepsTheWork(t *testing.T) {
	dir, _, _ := taskFixture(t, fakeClaude(t))
	c := loadTaskConfig(t, dir)
	s, err := openStore(c)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	first, err := s.Add(ctx0, "a prerequisite", "")
	if err != nil {
		t.Fatal(err)
	}
	add := func() state.Task {
		t.Helper()
		tk, err := s.Add(ctx0, "a", "old")
		if err != nil {
			t.Fatal(err)
		}
		return tk
	}
	depend := func(name string) {
		t.Helper()
		if _, e, code := cageTask(t, dir, "", "depend", name, "--on", first.Name); code != 0 {
			t.Fatalf("depend: %d %s", code, e)
		}
	}

	worked := add()
	if e, code := runAgentTask(t, dir, "--task", worked.Name); code != 0 {
		t.Fatalf("the first run: %d %s", code, e)
	}
	work := filepath.Join(c.TaskWorktree(worked.Name), "wip.txt")
	if err := os.WriteFile(work, []byte("not pushed yet\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.AskDesign(ctx0, worked.Name, "A or B?"); err != nil {
		t.Fatal(err)
	}
	body := filepath.Join(t.TempDir(), "b.md")
	if err := os.WriteFile(body, []byte("A\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, e, code := cageTask(t, dir, "", "revise", worked.Name, "--body", body); code != 0 {
		t.Fatalf("revise: %d %s", code, e)
	}
	depend(worked.Name)
	if _, code := runAgentTask(t, dir, "--task", worked.Name); code == 0 {
		t.Fatal("the start was not refused")
	}
	if _, err := os.Stat(work); err != nil {
		t.Errorf("the work is gone: %v", err)
	}

	fresh := add()
	depend(fresh.Name)
	if _, code := runAgentTask(t, dir, "--task", fresh.Name); code == 0 {
		t.Fatal("the start of the new task was not refused")
	}
	if _, err := os.Lstat(c.TaskWorktree(fresh.Name)); !os.IsNotExist(err) {
		t.Errorf("the worktree just made stays: %v", err)
	}
}
