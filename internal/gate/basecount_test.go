package gate

import (
	"context"
	"testing"
)

// The gate saw the base change twice, and the timeline tells of one change:
// an approval from between the two would count for the last base.
func TestABaseChangeTheTimelineLacksIsNotDecided(t *testing.T) {
	for moved, want := range map[int]bool{0: true, 1: true, 2: false} {
		f, r := newMoving(t)
		r.Records = &fakeRecords{moved: moved}
		f.timeline("2026-12-01T10:30:00Z", map[string]any{"event": "base_ref_changed", "created_at": "2026-12-01T10:00:00Z"})
		err := r.Round(context.Background())
		if got := f.latest("aaa") == "pass"; got != want || (err == nil) != want {
			t.Errorf("seen %d changes, 1 in the timeline: pass %v, err %v; want %v", moved, got, err, want)
		}
	}
}
