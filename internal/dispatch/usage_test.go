package dispatch

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/yagihash/cage/internal/quota"
	"github.com/yagihash/cage/internal/state"
)

// stream writes a developer's stream whose last report of the 7d window is
// at utilization u, resetting at reset.
func stream(t *testing.T, dir string, u string, reset time.Time) {
	t.Helper()
	line := `{"type":"rate_limit_event","rate_limit_info":{"status":"allowed_warning","rateLimitType":"seven_day","unifiedWindows":{"seven_day":{"utilization":` + u + `,"resetsAt":` + strconv.FormatInt(reset.Unix(), 10) + `,"status":"allowed_warning"}}}}`
	if err := os.WriteFile(filepath.Join(dir, "00001-a-20261211T000000.000000000Z.jsonl"), []byte(line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// ADR-20261211T174456Z-c472cbee: past a window's limit, no developer is
// started or woken, and the planner is not started, until the window
// starts again; cage review and cage task list read the hold from the
// state directory.
func TestUsagePastItsLimitHoldsEveryAgent(t *testing.T) {
	dev := &reasonOf{name: "changes requested", on: map[string]bool{}, head: "h1"}
	r := newRig(t, 2, dev)
	stateDir, sessions := t.TempDir(), t.TempDir()
	r.d.PullsDir, r.d.Sessions = stateDir, sessions
	now := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	reset := now.Add(48 * time.Hour)
	r.d.Now = func() time.Time { return now }
	stream(t, sessions, "0.98", reset)

	started := r.add(t, state.PROpen)
	dev.on[started] = true
	waiting := r.add(t, state.Waiting)
	if err := r.d.Round(ctx); err != nil {
		t.Fatal(err)
	}
	if len(r.actor.starts) != 0 || len(r.actor.wakes) != 0 {
		t.Fatalf("held, yet started %v and woke %v", r.actor.starts, r.actor.wakes)
	}
	kept, err := quota.Read(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if h, ok := kept.Held(now); !ok || h.Window != quota.SevenDay || h.Limit != 98 || !h.Until.Equal(reset) {
		t.Errorf("kept %+v %v", h, ok)
	}
	if n := strings.Count(r.logs.String(), "holding every agent"); n != 1 {
		t.Errorf("logged the hold %d times, want 1", n)
	}
	// Another round says nothing new.
	if err := r.d.Round(ctx); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(r.logs.String(), "holding every agent"); n != 1 {
		t.Errorf("logged the hold %d times after two rounds, want 1", n)
	}

	// The window starts again: the agents go on.
	now = reset
	if err := r.d.Round(ctx); err != nil {
		t.Fatal(err)
	}
	if len(r.actor.wakes) != 1 || len(r.actor.starts) != 1 || r.actor.starts[0] != waiting {
		t.Errorf("after the reset, woke %v and started %v", r.actor.wakes, r.actor.starts)
	}
	if !strings.Contains(r.logs.String(), "no longer held") {
		t.Errorf("the end of the hold is not logged:\n%s", r.logs)
	}
}

func TestUsageBelowItsLimitHoldsNothing(t *testing.T) {
	r := newRig(t, 1)
	sessions := t.TempDir()
	r.d.PullsDir, r.d.Sessions = t.TempDir(), sessions
	now := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	r.d.Now = func() time.Time { return now }
	stream(t, sessions, "0.97", now.Add(time.Hour))
	r.add(t, state.Waiting)
	if err := r.d.Round(ctx); err != nil || len(r.actor.starts) != 1 {
		t.Errorf("started %v, %v", r.actor.starts, err)
	}
	// The limit is read each round: lowered, it holds.
	r.cfg.Usage = quota.Limits{quota.SevenDay: 90}
	r.add(t, state.Waiting)
	r.actor.starts = nil
	n := 2
	r.cfg.Developers = &n
	if err := r.d.Round(ctx); err != nil || len(r.actor.starts) != 0 {
		t.Errorf("with the limit at 90%%, started %v, %v", r.actor.starts, err)
	}
}
