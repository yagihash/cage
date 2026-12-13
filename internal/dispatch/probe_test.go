package dispatch

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/yagihash/cage/internal/state"
)

// probeRig is a rig held for the usage (the 7d window at 98%), with a clock
// the test moves and a probe that counts its runs and writes, as claude
// would, a report of the usage at *now (a stream newer than the others).
func probeRig(t *testing.T) (r *rig, now *time.Time, runs *int, sessions string) {
	t.Helper()
	r = newRig(t, 2)
	stateDir := t.TempDir()
	sessions = t.TempDir()
	r.d.PullsDir, r.d.Sessions = stateDir, sessions
	t0 := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	now = &t0
	r.d.Now = func() time.Time { return *now }
	stream(t, sessions, "0.98", t0.Add(48*time.Hour))
	runs = new(int)
	r.d.Probe = func(context.Context, string) error { *runs++; return nil }
	return r, now, runs, sessions
}

// While the agents are held for the usage, a timer probes it every
// UsageProbeEvery; when the probe finds the usage lower (the user reset
// the window), the hold ends at the same round and the timer goes.
func TestAHoldIsProbedUntilTheUsageFalls(t *testing.T) {
	r, now, runs, _ := probeRig(t)
	waiting := r.add(t, state.Waiting)
	r.round(t)
	tm, ok, _ := r.store.TimerOf(ctx, KindUsageProbe, "")
	if !ok || tm.Every != UsageProbeEvery || !tm.Due.Equal(now.Add(UsageProbeEvery)) {
		t.Fatalf("timer %+v %v, want one every %s", tm, ok, UsageProbeEvery)
	}
	// Rounds before it is due do not move it, nor probe.
	*now = now.Add(UsageProbeEvery - time.Minute)
	r.round(t)
	if again, _, _ := r.store.TimerOf(ctx, KindUsageProbe, ""); !again.Due.Equal(tm.Due) || *runs != 0 {
		t.Fatalf("timer %+v after %d probes, want it as it was and none", again, *runs)
	}
	// Due, and the usage still high: probed, held, probed again later.
	*now = now.Add(time.Minute)
	r.round(t)
	if *runs != 1 || len(r.actor.starts) != 0 {
		t.Fatalf("%d probes, started %v: want one, and held", *runs, r.actor.starts)
	}
	if next, _, _ := r.store.TimerOf(ctx, KindUsageProbe, ""); !next.Due.Equal(tm.Due.Add(UsageProbeEvery)) {
		t.Errorf("next probe %v, want one interval on", next.Due)
	}
	// The user resets the window: the probe finds it low, and a later reset.
	r.d.Probe = func(_ context.Context, dir string) error {
		*runs++
		// A reset window starts again, so it resets later than before.
		line := `{"type":"rate_limit_event","written_at":"` + now.Format(time.RFC3339Nano) + `","rate_limit_info":{"status":"allowed","rateLimitType":"seven_day","unifiedWindows":{"seven_day":{"utilization":0.1,"resetsAt":` + strconv.FormatInt(now.Add(7*24*time.Hour).Unix(), 10) + `,"status":"allowed"}}}}`
		return os.WriteFile(filepath.Join(dir, "usage-probe.jsonl"), []byte(line+"\n"), 0o600)
	}
	*now = now.Add(UsageProbeEvery)
	r.round(t)
	if len(r.actor.starts) != 1 || r.actor.starts[0] != waiting {
		t.Fatalf("started %v after the probe found the usage low, want %s", r.actor.starts, waiting)
	}
	if _, ok, _ := r.store.TimerOf(ctx, KindUsageProbe, ""); ok {
		t.Error("the timer stays after the hold ended")
	}
	if log := r.logs.String(); !strings.Contains(log, "probed the Claude account's usage") || !strings.Contains(log, "no longer held") {
		t.Errorf("the log does not say what the probe found:\n%s", log)
	}
}

// A probe that fails is logged and tried again one interval on, not at
// every round.
func TestAFailedProbeIsNotRetriedAtOnce(t *testing.T) {
	r, now, runs, _ := probeRig(t)
	r.d.Probe = func(context.Context, string) error { *runs++; return errors.New("no login") }
	r.round(t)
	*now = now.Add(UsageProbeEvery)
	for range 3 {
		r.round(t)
	}
	if *runs != 1 || !strings.Contains(r.logs.String(), "no login") {
		t.Errorf("%d probes; log:\n%s", *runs, r.logs)
	}
}

// Nothing is probed when nothing is held, or in a dry run.
func TestNothingIsProbedWithoutAHold(t *testing.T) {
	r, now, runs, sessions := probeRig(t)
	stream(t, sessions, "0.10", now.Add(48*time.Hour))
	r.round(t)
	if _, ok, _ := r.store.TimerOf(ctx, KindUsageProbe, ""); ok {
		t.Error("a timer without a hold")
	}
	stream(t, sessions, "0.99", now.Add(48*time.Hour))
	r.d.DryRun = true
	r.round(t)
	if _, ok, _ := r.store.TimerOf(ctx, KindUsageProbe, ""); ok || *runs != 0 {
		t.Errorf("a dry run set a timer or probed (%d)", *runs)
	}
}
