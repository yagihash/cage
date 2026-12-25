package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yagihash/cage/internal/layout"
	"github.com/yagihash/cage/internal/review"
	agentusage "github.com/yagihash/cage/internal/usage"
)

// The reviewer's run keeps what it used next to the reviews, in state,
// counted toward the developer's task whose pull request it reviewed.
func TestTheReviewersRunKeepsItsUsage(t *testing.T) {
	dir := t.TempDir()
	writeFollowUpsConfig(t, dir)
	cfg, err := review.LoadConfig(dir + "/review.yaml")
	if err != nil {
		t.Fatal(err)
	}
	self := dir + "/cage"
	os.WriteFile(self, []byte("#!/bin/sh\necho '{\"type\":\"result\",\"result\":\"ok\",\"total_cost_usd\":0.25,\"num_turns\":3,"+
		"\"modelUsage\":{\"claude-opus-5-5\":{\"inputTokens\":5,\"cacheCreationInputTokens\":6,\"cacheReadInputTokens\":7,\"outputTokens\":8,\"costUSD\":0.25}}}'\n"), 0o755)
	env, _, _ := testEnv(dir)
	if _, err := launchReviewer(context.Background(), self, cfg, "00007-keen-otter", "p", "do it", review.Target{Repo: "o/r", N: 3, Head: sha, HeadRepo: "O/r", Branch: "cage/00002-calm-fox/1"}, env); err != nil {
		t.Fatal(err)
	}
	recs, bad, err := agentusage.Read(agentusage.Path(filepath.Dir(cfg.LogDir)), time.Time{})
	if err != nil || bad != 0 || len(recs) != 1 {
		t.Fatalf("records %+v, bad %d, err %v", recs, bad, err)
	}
	r := recs[0]
	if r.Role != "reviewer" || r.Task != "00002-calm-fox" || r.Repo != "o/r" || r.PR != 3 || r.CostUSD != 0.25 || r.Turns != 3 ||
		r.Tokens != (agentusage.Tokens{Input: 5, CacheCreation: 6, CacheRead: 7, Output: 8}) || len(r.Models) != 1 || r.Models[0] != "claude-opus-5-5" || r.Time.IsZero() {
		t.Errorf("record %+v", r)
	}
}

func TestUsagePrintsSumsByRoleAndTask(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	dir := writeProject(t)
	l, _ := layout.For("rivus")
	if err := l.Ensure(); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	two := 2
	for _, r := range []agentusage.Record{
		{Time: now.Add(-48 * time.Hour), Role: "developer", Task: "00001-old", CostUSD: 9},
		{Time: now.Add(-time.Hour), Role: "developer", Task: "00002-new", Tokens: agentusage.Tokens{Input: 1, CacheCreation: 2, CacheRead: 1234567, Output: 4}, CostUSD: 1.5, Compactions: &two},
		{Time: now.Add(-time.Hour), Role: "reviewer", Task: "00003-r\x1b[2J", CostUSD: 0.25},
		{Time: now.Add(-time.Hour), Role: "planner", CostUSD: 0.125},
		// Kept by a cage that made progress reports.
		{Time: now.Add(-time.Hour), Role: "report", CostUSD: 0.5},
	} {
		if err := agentusage.Append(l.Usage(), r); err != nil {
			t.Fatal(err)
		}
	}
	env, out, errb := testEnv(dir)
	if code := Main(context.Background(), []string{"cage", "usage", "--since", "24h"}, env); code != 0 {
		t.Fatalf("exit code %d, stderr %q", code, errb.String())
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	fields := func(i int) string { return strings.Join(strings.Fields(lines[i]), " ") }
	want := []string{
		"RUNS INPUT CACHE WRITE CACHE READ OUTPUT COST USD COMPACTIONS",
		"total 4 1 2 1,234,567 4 2.38 2",
		"by role",
		"developer 1 1 2 1,234,567 4 1.50 2",
		"report 1 0 0 0 0 0.50 -",
		"reviewer 1 0 0 0 0 0.25 -",
		"planner 1 0 0 0 0 0.12 -",
		"by task",
		"00002-new 1 1 2 1,234,567 4 1.50 2",
		"00003-r?[2J 1 0 0 0 0 0.25 -",
	}
	if len(lines) != len(want) {
		t.Fatalf("out %q", out.String())
	}
	for i, w := range want {
		if fields(i) != w {
			t.Errorf("line %d %q, want %q", i, fields(i), w)
		}
	}
	env, out, _ = testEnv(dir)
	if code := Main(context.Background(), []string{"cage", "usage"}, env); code != 0 || !strings.Contains(out.String(), "00001-old") {
		t.Errorf("without --since: %d %q", code, out.String())
	}
	env, _, _ = testEnv(dir)
	if code := Main(context.Background(), []string{"cage", "usage", "--since", "-1h"}, env); code == 0 {
		t.Error("a negative --since passed")
	}
}

// The developer's stream goes with its task; what the run used stays in state.
func TestTheDevelopersRunKeepsItsUsage(t *testing.T) {
	r := newActorRig(t, `echo '{"type":"system","subtype":"init"}'; echo '{"type":"system","subtype":"compact_boundary"}'; echo '{"type":"result","session_id":"s","result":"done","total_cost_usd":1.5,"num_turns":4,"usage":{"output_tokens":9}}'`, true)
	tk, _ := r.store.Add(ctx0, "t", "")
	if err := r.a.Start(ctx0, tk); err != nil {
		t.Fatal(err)
	}
	r.a.Wait()
	recs, bad, err := agentusage.Read(agentusage.Path(r.a.Agent.StateDir()), time.Time{})
	if err != nil || bad != 0 || len(recs) != 1 {
		t.Fatalf("records %+v, bad %d, err %v\n%s", recs, bad, err, r.logged())
	}
	if got := recs[0]; got.Role != "developer" || got.Task != tk.Name || got.Output != 9 || got.CostUSD != 1.5 || got.Turns != 4 || got.Compactions == nil || *got.Compactions != 1 {
		t.Errorf("record %+v", got)
	}
}

func TestPullTask(t *testing.T) {
	for _, c := range []struct {
		target review.Target
		want   string
	}{
		{review.Target{Repo: "o/r", HeadRepo: "o/r", Branch: "cage/00002-calm-fox"}, "00002-calm-fox"},
		{review.Target{Repo: "o/r", HeadRepo: "fork/r", Branch: "cage/00002-calm-fox/1"}, ""},
		{review.Target{Repo: "o/r", HeadRepo: "o/r", Branch: "feature"}, ""},
	} {
		if got := pullTask(c.target); got != c.want {
			t.Errorf("%+v: %q, want %q", c.target, got, c.want)
		}
	}
}

// show sums the compactions of the developer's runs of the task, and says
// nothing of them when no run told.
func TestTaskShowSaysTheCompactions(t *testing.T) {
	dir, _, _ := taskFixture(t, fakeClaude(t))
	c := loadTaskConfig(t, dir)
	s, err := openStore(c)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	tk, _ := s.Add(ctx0, "t", "")
	one, two := 1, 2
	keep := func(r agentusage.Record) {
		if err := agentusage.Append(agentusage.Path(c.StateDir()), r); err != nil {
			t.Fatal(err)
		}
	}
	keep(agentusage.Record{Role: "developer", Task: tk.Name}) // an older cage's
	keep(agentusage.Record{Role: "developer", Task: "00099-other", Compactions: &two})
	if out, _, code := cageTask(t, dir, "", "show", tk.Name); code != 0 || strings.Contains(out, "compactions") {
		t.Errorf("show with none told: %d %q", code, out)
	}
	keep(agentusage.Record{Role: "developer", Task: tk.Name, Compactions: &one})
	keep(agentusage.Record{Role: "developer", Task: tk.Name, Compactions: &two})
	if out, _, code := cageTask(t, dir, "", "show", tk.Name); code != 0 || !strings.Contains(out, "\ncompactions: 3 in 2 of the developer's runs\n") {
		t.Errorf("show: %d %q", code, out)
	}
}
