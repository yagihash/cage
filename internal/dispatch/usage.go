package dispatch

import (
	"context"
	"time"

	"github.com/yagihash/cage/internal/quota"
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
