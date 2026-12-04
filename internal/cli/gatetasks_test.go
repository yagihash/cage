package cli

import (
	"path/filepath"
	"testing"

	"github.com/yagihash/cage/internal/agent"
	"github.com/yagihash/cage/internal/gate"
	"github.com/yagihash/cage/internal/state"
)

// ADR-057: the gate reads a cage branch's task from the
// store, read-only; a branch that is not a task's has none, and a store it
// cannot read is an error, so that the pull request is not passed unread.
func TestGateTasks(t *testing.T) {
	dir := agentFixture(t, "/nonexistent/claude")
	ac, err := agent.LoadConfig(filepath.Join(dir, "agent.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	read := gateTasks(ac)
	repo := ac.Tasks.Repository
	if _, err := read(ctx0, repo, repo, agent.TaskBranch("00001-brave-dolphin"), 7); err == nil {
		t.Error("a store that is not there was read")
	}
	s, err := openStore(ac)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	started, err := s.Add(ctx0, "t", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Start(ctx0, started.Name); err != nil {
		t.Fatal(err)
	}
	if err := s.SetReadyHeads(ctx0, started.Name, []state.Pull{{Number: 7, Branch: agent.TaskBranch(started.Name), Head: "h1"}}, 1); err != nil {
		t.Fatal(err)
	}
	waits, err := s.Add(ctx0, "w", "")
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		repo, headRepo, branch string
		number                 int
		want                   *gate.TaskState
	}{
		"started":            {repo, repo, agent.TaskBranch(started.Name), 7, &gate.TaskState{Started: true, ReadyHead: "h1"}},
		"another pull":       {repo, repo, agent.TaskBranch(started.Name), 8, &gate.TaskState{Started: true}},
		"a stack's":          {repo, repo, agent.StackBranch(started.Name, 2), 7, &gate.TaskState{Started: true, ReadyHead: "h1"}},
		"not a stack's":      {repo, repo, agent.StackBranch(started.Name, 2) + "/x", 7, nil},
		"waits":              {repo, repo, agent.TaskBranch(waits.Name), 7, &gate.TaskState{}},
		"no such task":       {repo, repo, agent.TaskBranch("00099-noble-otter"), 7, nil},
		"not a task's":       {repo, repo, "feat/x", 7, nil},
		"a fork":             {repo, "someone/fork", agent.TaskBranch(started.Name), 7, nil},
		"another repository": {"o/other", "o/other", agent.TaskBranch(started.Name), 7, nil},
	} {
		got, err := read(ctx0, c.repo, c.headRepo, c.branch, c.number)
		if err != nil || (got == nil) != (c.want == nil) || got != nil && *got != *c.want {
			t.Errorf("%s: %+v, %v; want %+v", name, got, err, c.want)
		}
	}
}
