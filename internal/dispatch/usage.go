package dispatch

import (
	"context"
	"time"

	"github.com/yagihash/cage/internal/quota"
	"github.com/yagihash/cage/internal/state"
)

// checkUsage reads what the developers' streams said of the Claude account's
// usage since the last round, decides whether the agents are held, keeps it for cage review and cage task
// list, and reports whether they are held now. What cannot be read is
// logged, and the round goes on with what was read before: a stream that
// cannot be read does not stop the project.
func (d *Dispatcher) checkUsage(ctx context.Context, cfg Config) bool {
	if d.Sessions == "" {
		return false
	}
	now := time.Now()
	if d.Now != nil {
		now = d.Now()
	}
	if d.usage == nil {
		s, err := quota.Read(d.PullsDir)
		if err != nil {
			d.Log.Warn("cannot read what was kept of the usage; reading the streams again", "err", err)
			s = quota.State{}
		}
		d.usage = &s
	}
	if err := d.usage.Scan(d.Sessions, now); err != nil {
		d.Log.Warn("cannot read the usage from the developers' streams", "err", err)
	}
	d.usage.Decide(cfg.Usage.Or(quota.DefaultLimits), now)
	if !d.DryRun && d.PullsDir != "" {
		if err := quota.Write(d.PullsDir, *d.usage); err != nil {
			d.Log.Warn("cannot keep the usage", "err", err)
		}
	}
	h, held := d.usage.Held(now)
	switch said := ""; {
	case held:
		said = h.String()
		if said != d.usageHold {
			d.Log.Warn("holding every agent: the Claude account's usage is past its limit", "hold", said, "window", h.Window, "utilization", h.Utilization, "limit", h.Limit, "until", h.Until)
		}
		d.usageHold = said
	case d.usageHold != "":
		d.Log.Info("the agents are no longer held for the usage", "was", d.usageHold)
		d.usageHold = ""
	}
	d.armUsageProbe(ctx, held)
	return held
}

// modelHold is the hold of the task's next run for the usage limit of the
// model it was given with the extra place, when that is used up. It is
// asked of the task as it is now: another model, or none, ends it at once.
func (d *Dispatcher) modelHold(t state.Task) (quota.ModelHold, bool) {
	if d.usage == nil || !t.Extra {
		return quota.ModelHold{}, false
	}
	return d.usage.HeldModel(t.ExtraModel, d.now())
}

// modelHoldNow is modelHold of the task as the store has it now. The run
// takes its model from there (AgentActor.exec), and the round may have read
// the task long before, with reads of GitHub between. A task that cannot be
// read is not held here: its run reads it too, and fails.
//
// The streams are read again too: the task's last run may have ended, for
// that very limit, after the round read them.
func (d *Dispatcher) modelHoldNow(ctx context.Context, name string) (quota.ModelHold, bool) {
	t, err := d.Store.Get(ctx, name)
	if err != nil {
		return quota.ModelHold{}, false
	}
	h, held := d.modelHold(t)
	if held || d.usage == nil || !t.Extra || t.ExtraModel == "" {
		return h, held
	}
	if err := d.usage.Scan(d.Sessions, d.now()); err != nil {
		d.Log.Warn("cannot read the usage from the developers' streams", "err", err)
	}
	return d.modelHold(t)
}

// logModelHold logs, once each, that the task in the extra place begins to
// wait for its model's limit, and that it does not any more.
func (d *Dispatcher) logModelHold(tasks []state.Task) {
	said := ""
	for _, t := range tasks {
		if h, held := d.modelHold(t); held {
			said = h.Line(t.Name)
			if said != d.modelHeld {
				d.Log.Warn("holding the task in the extra place: "+said, "task", t.Name, "model", h.Model, "until", h.Until)
			}
		}
	}
	if said == "" && d.modelHeld != "" {
		d.Log.Info("the task in the extra place is no longer held for its model's usage limit", "was", d.modelHeld)
	}
	d.modelHeld = said
}
