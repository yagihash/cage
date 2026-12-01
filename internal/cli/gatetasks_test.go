package cli

import (
	"path/filepath"
	"testing"

	"github.com/yagihash/cage/internal/agent"
	"github.com/yagihash/cage/internal/gate"
)

// ADR-20261201T004307Z-c7a5e86a: the gate reads a cage branch's task from the
// store, read-only; a branch that is not a task's has none, and a store it
// cannot read is an error, so that the pull request is not passed unread.
func TestGateTasks(t *testing.T) {
	dir := agentFixture(t, "/nonexistent/claude")
	ac, err := agent.LoadConfig(filepath.Join(dir, "agent.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	read := gateTasks(ac)
	if _, err := read(ctx0, agent.TaskBranch("00001-brave-dolphin")); err == nil {
		t.Error("a store that is not there was read")
	}
	s, err := openStore(ac)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	tk, _ := s.Add(ctx0, "t", "")
	s.Start(ctx0, tk.Name)
	s.SetReadyHead(ctx0, tk.Name, "h1", 1)
	for branch, want := range map[string]*gate.TaskState{
		agent.TaskBranch(tk.Name):             {Started: true, ReadyHead: "h1"},
		agent.TaskBranch("00099-noble-otter"): nil,
		"feat/x":                              nil,
	} {
		got, err := read(ctx0, branch)
		if err != nil || (got == nil) != (want == nil) || got != nil && *got != *want {
			t.Errorf("%s: %+v, %v; want %+v", branch, got, err, want)
		}
	}
}
