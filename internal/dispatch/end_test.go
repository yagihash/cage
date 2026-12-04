package dispatch

import (
	"testing"

	"github.com/yagihash/cage/internal/agent"
	"github.com/yagihash/cage/internal/github"
	"github.com/yagihash/cage/internal/state"
)

// The end of a task (ADR-20261204T033039Z-486406ff): not while a pull
// request is open; then by those ended as ready on, or else by the newest
// of each branch; a closed one among them closes it.
func TestTaskEnd(t *testing.T) {
	const merged, closed = github.PullMerged, github.PullClosed
	m := github.BranchPulls{Merged: 1, Last: merged}
	c := github.BranchPulls{Closed: 1, Last: closed}
	remade := github.BranchPulls{Merged: 1, Closed: 1, Last: merged}
	for name, tc := range map[string]struct {
		by    map[string]github.BranchPulls // by the branch's suffix: "" is the form before stacks
		seen  []int                         // seen open on /1, with no ready head
		ready []int                         // ended as ready on, on /1
		ends  map[int]github.PullEnd
		want  End
	}{
		"one open":                 {by: map[string]github.BranchPulls{"/2": {Open: 1}}, want: EndOpen},
		"ready ones merged":        {seen: []int{7}, ready: []int{8, 9}, ends: map[int]github.PullEnd{7: closed, 8: merged, 9: merged}, want: EndMerged},
		"a ready one closed":       {ready: []int{8, 9}, ends: map[int]github.PullEnd{8: merged, 9: closed}, want: EndClosed},
		"a ready one opened again": {ready: []int{8}, ends: map[int]github.PullEnd{8: github.PullOpen}, want: EndOpen},
		"branches merged":          {seen: []int{7}, by: map[string]github.BranchPulls{"/1": m, "/2": m}, want: EndMerged},
		"a branch closed":          {by: map[string]github.BranchPulls{"/1": m, "/2": c}, want: EndClosed},
		"closed, then remade":      {by: map[string]github.BranchPulls{"": remade}, want: EndMerged},
		"a later branch merged":    {by: map[string]github.BranchPulls{"/3": m}, want: EndMerged},
		"none at all":              {want: EndNone},
		"no such task":             {by: map[string]github.BranchPulls{"/1": m}, want: EndMerged},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, 2)
			n := agent.TaskName(99)
			if name != "no such task" {
				n = r.add(t, state.PROpen)
			}
			p := &fakePulls{by: map[string]github.BranchPulls{}, errs: map[string]error{}, ends: tc.ends}
			for suffix, st := range tc.by {
				p.by[agent.TaskBranch(n)+suffix] = st
			}
			b := agent.StackBranch(n, 1)
			if name != "no such task" {
				var seen, ready []state.Pull
				for _, k := range tc.seen {
					seen = append(seen, state.Pull{Number: k, Branch: b})
				}
				for _, k := range tc.ready {
					ready = append(ready, state.Pull{Number: k, Branch: b, Head: "h"})
				}
				if err := r.store.SawPulls(ctx, n, seen); err != nil {
					t.Fatal(err)
				}
				tk, _ := r.store.Get(ctx, n)
				if err := r.store.SetReadyHeads(ctx, n, ready, tk.Starts); err != nil {
					t.Fatal(err)
				}
			}
			if got, err := TaskEnd(ctx, p, r.store, "o/r", n); got != tc.want || err != nil {
				t.Errorf("end = %v, %v; want %v", got, err, tc.want)
			}
		})
	}
}
