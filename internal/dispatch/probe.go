package dispatch

import (
	"context"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"time"

	"github.com/yagihash/cage/internal/quota"
	"github.com/yagihash/cage/internal/state"
)

// KindUsageProbe is the repeating timer that stands while cage holds the
// agents for the Claude account's usage. Each time it fires, Probe asks
// claude for one small answer, so that a report of the usage is written
// while no developer runs.
//
// Without it a hold is only ever lifted by the window's resetsAt: a hold
// runs no developer, so no new rate_limit_event comes, and a window the user
// reset (or one whose usage fell) is not noticed until then.
const KindUsageProbe = "usage_probe"

// UsageProbeEvery is how often a hold is probed. A probe costs about three
// thousand tokens of the smallest model (under a tenth of a cent); the
// holds that matter last hours (the 5h window) or days (the 7d). Half an
// hour finds a reset within half an hour, and costs about ten probes in a
// 5h hold. A constant, not a setting, as ReviewRetryDelays.
const UsageProbeEvery = 30 * time.Minute

// armUsageProbe keeps the probe's timer while the agents are held, and
// drops it when they are not. A timer that stands is not moved, so that a
// round does not push the next probe away.
func (d *Dispatcher) armUsageProbe(ctx context.Context, held bool) {
	if d.DryRun || d.Probe == nil {
		return
	}
	_, ok, err := d.Store.TimerOf(ctx, KindUsageProbe, "")
	switch {
	case err != nil:
		d.Log.Warn("cannot read the usage probe's timer", "err", err)
	case held && !ok:
		// The first probe is one interval after the hold starts: what
		// the streams said a moment ago needs no check.
		if _, err := d.Store.SetTimer(ctx, state.Timer{Kind: KindUsageProbe, Due: d.now().Add(UsageProbeEvery), Every: UsageProbeEvery}); err != nil {
			d.Log.Warn("cannot set the usage probe's timer", "err", err)
		}
	case !held && ok:
		if err := d.Store.DropTimers(ctx, "", KindUsageProbe); err != nil {
			d.Log.Warn("cannot drop the usage probe's timer", "err", err)
		}
	}
}

// fireUsageProbe runs the probe. Its failure is logged and does not leave
// the timer due: the next probe is one interval on, not a loop of tries
// that would use the usage it checks.
func (d *Dispatcher) fireUsageProbe(ctx context.Context, tm state.Timer) error {
	if d.DryRun {
		d.Log.Info("would probe the Claude account's usage")
		return nil
	}
	// A hold that ended while cage up was stopped, or since the last
	// round: nothing to check, and the round drops the timer.
	if d.usage != nil {
		if _, held := d.usage.Held(d.now()); !held {
			return d.Store.FinishTimer(ctx, tm.ID, d.now())
		}
	}
	if d.Probe == nil || d.Sessions == "" {
		return d.Store.DropTimers(ctx, "", KindUsageProbe)
	}
	if err := d.Probe(ctx, d.Sessions); err != nil {
		d.Log.Warn("the probe of the Claude account's usage failed", "attempt", tm.N+1, "err", err)
	} else {
		// What it reported is read by checkUsage, later in this round.
		args := []any{"attempt", tm.N + 1}
		if ws, err := quota.Reports(filepath.Join(d.Sessions, quota.ProbeFile)); err != nil {
			args = append(args, "read", err)
		} else if len(ws) == 0 {
			args = append(args, "windows", "none reported")
		} else {
			for _, name := range slices.Sorted(maps.Keys(ws)) {
				args = append(args, name, fmt.Sprintf("%.0f%% until %s", ws[name].Utilization*100, ws[name].ResetsAt.Local().Format(time.DateTime)))
			}
		}
		d.Log.Info("probed the Claude account's usage while the agents are held", args...)
	}
	if err := d.Store.FinishTimer(ctx, tm.ID, d.now()); err != nil {
		return fmt.Errorf("usage probe: %w", err)
	}
	return nil
}
