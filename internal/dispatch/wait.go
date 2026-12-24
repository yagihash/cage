package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/yagihash/cage/internal/gate"
	"github.com/yagihash/cage/internal/review"
	"github.com/yagihash/cage/internal/state"
)

// KindWake is the timer of a developer that ended with StatusWait: when it
// is due, the dispatcher wakes the developer, and says what it waited for.
// Its Ref holds the heads of the task's branches at the end and the reason
// (waitRef), so that no column is added to the store.
const KindWake = "wake"

// The least and the most a developer may wait. Constants, not a setting,
// as MaxWakes. The least keeps a wait from being a loop of wakes; the most
// is a week, so that a wait that was forgotten, or a date that was
// wrong, does not leave a task asleep for good. A time out of the bounds is
// moved into them, not refused: the developer is woken at the nearest time
// it may ask for, and may wait again.
const (
	MinWait = 5 * time.Minute
	MaxWait = 7 * 24 * time.Hour
)

// waitRef is what a wake timer's Ref holds.
type waitRef struct {
	// Heads is the heads of the task's branches when the developer ended
	// (TaskSnapshot.Heads): a push moves them, and wakes it early.
	Heads string `json:"heads"`
	// Reason is what the developer waits for, in its words.
	Reason string `json:"reason"`
	// Seen is set once the requests for changes that stood when the wait
	// began are noted: when the developer ended (endWait), or, if GitHub
	// could not be read then, at the first round that sees the wait. Asked
	// is the first of them: a wait that follows a request is not cancelled
	// by it, only by a new one.
	Seen  bool   `json:"seen,omitempty"`
	Asked string `json:"asked,omitempty"`
	// Asks is the requests for changes that stood on the heads then, each
	// by its review (Dispatcher.standing): another request on the same head,
	// of the same login or the other, is a new one, and one that went away
	// is not. A wait kept before Asks was has only Asked, and is compared
	// by it.
	Asks string `json:"asks,omitempty"`
}

func (r waitRef) String() string {
	b, _ := json.Marshal(r)
	return string(b)
}

// WaitReason is what the developer of a wake timer waits for; "" if tm is
// not one, or says none.
func WaitReason(tm state.Timer) string {
	if tm.Kind != KindWake {
		return ""
	}
	var r waitRef
	_ = json.Unmarshal([]byte(tm.Ref), &r)
	return r.Reason
}

// waitDue is the time a developer that ended with o is to be woken at,
// from now, kept within MinWait and MaxWait. The time is given as a date
// (o.WakeAt, RFC 3339) or as minutes from now (o.WaitMinutes), not both.
func waitDue(now time.Time, o Outcome) (time.Time, error) {
	var due time.Time
	switch {
	case o.WakeAt != "" && o.WaitMinutes != 0:
		return time.Time{}, errors.New("give wake_at or wait_minutes, not both")
	case o.WakeAt != "":
		t, err := time.Parse(time.RFC3339, o.WakeAt)
		if err != nil {
			return time.Time{}, fmt.Errorf("wake_at is not a time in RFC 3339: %w", err)
		}
		due = t
	case o.WaitMinutes > 0:
		// Kept below the most before it is multiplied: a huge number
		// would wrap round into the bounds.
		due = now.Add(time.Duration(min(o.WaitMinutes, int(MaxWait/time.Minute))) * time.Minute)
	default:
		return time.Time{}, errors.New("give wake_at or a wait_minutes above 0")
	}
	if lo := now.Add(MinWait); due.Before(lo) {
		due = lo
	}
	if hi := now.Add(MaxWait); due.After(hi) {
		due = hi
	}
	return due, nil
}

// MaxWaitReason is the longest reason for a wait that is kept, in bytes.
const MaxWaitReason = 500

// cleanReason is the developer's reason for a wait as cage keeps it: one
// line, with no control character, of MaxWaitReason at most. It is shown
// to the user (cage task show) and given back to the developer in the
// message that wakes it.
func cleanReason(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return -1
	}, strings.Join(strings.Fields(s), " "))
	if len(s) > MaxWaitReason {
		s = strings.ToValidUTF8(s[:MaxWaitReason], "") + "…"
	}
	return s
}

// endWait keeps the wait a developer ended with: the task is not woken
// until the time, however the pull requests stand (see waitingTurn). It
// holds no place of the developers: unlike a wait for CI, which is
// minutes, this one may be a week, and a task that waits that long must not
// keep another from starting. The wake that follows is made as any is, and
// needs a free place then.
//
// The requests for changes that stand now are noted with it: one that comes
// before the first round (cage was stopped) is new, and cancels the wait.
func (d *Dispatcher) endWait(ctx context.Context, name string, o Outcome, s TaskSnapshot) error {
	reason := cleanReason(o.WaitReason)
	if reason == "" {
		reason = "(the developer gave no reason)"
	}
	due, err := waitDue(d.now(), o)
	if err != nil {
		// The developer is woken at the least wait, and told why.
		d.Log.Warn("the developer ended to wait, but its time cannot be used", "task", name, "err", err)
		due = d.now().Add(MinWait)
		reason = fmt.Sprintf("%s (cage could not use the time you gave: %v)", reason, err)
	}
	if d.DryRun {
		d.Log.Info("would keep the wait of the developer", "task", name, "until", due, "reason", reason)
		return nil
	}
	ref := waitRef{Heads: s.Heads(), Reason: reason}
	if err := d.readTalk(ctx, &s); err != nil {
		// The wait is worth more than what it is compared with.
		d.Log.Warn("cannot read what stands on the task's pull requests; the next round notes it", "task", name, "err", err)
	} else {
		ref.note(d, s)
	}
	if _, err := d.Store.SetTimer(ctx, state.Timer{Kind: KindWake, Task: name, Due: due, Ref: ref.String()}); err != nil {
		return err
	}
	d.Log.Info("the developer ended to wait", "task", name, "until", due, "reason", reason)
	return nil
}

// readTalk reads what was said on each of s's pull requests.
func (d *Dispatcher) readTalk(ctx context.Context, s *TaskSnapshot) error {
	for i := range s.Pulls {
		tl, err := d.GitHub.Timeline(ctx, d.Repo, s.Pulls[i].Pull.Number)
		if err != nil {
			return err
		}
		s.Pulls[i].Talk = tl.Live()
	}
	return nil
}

// fireWake is a wake timer that is due. The wake is made by the task's
// round (one), which has the turn and the free places, so there is nothing
// to do here but drop a timer of a task that has ended. The timer stays due
// until it is woken, and the round is not made to wait for it.
func (d *Dispatcher) fireWake(ctx context.Context, tm state.Timer) error {
	t, err := d.Store.Get(ctx, tm.Task)
	if errors.Is(err, state.ErrNotFound) {
		return d.Store.DropTimers(ctx, tm.Task)
	}
	if err != nil {
		return err
	}
	if !started(t.State) {
		// Ended, cancelled, or asked a design question meanwhile.
		return d.Store.DropTimers(ctx, tm.Task, KindWake)
	}
	d.timersLeft = true
	return nil
}

// waiting is what the wait of a task that has one means for the round: the
// task's wake timer tm, and the turn m and why that one decided from the
// snapshot s.
//
//   - Due: the developer is woken, whatever the pull requests say, for what
//     it waited for.
//   - Not due, and the heads moved (a push of the user's, or of another
//     part) or the user or the reviewer requested changes on the head: the
//     wait is cancelled and the developer is woken now, and told so. It
//     may wait again. A push or a review is news that the wait did not
//     expect; CI that fails or a conflict is not, as a developer may wait
//     for what its CI needs (a release of a dependency), so they do not
//     cancel it.
//   - Otherwise it waits: while the pull request stays as it was, the turn
//     is the developer's only because the developer is not working (a
//     draft, no pull request, a head not ended as ready), and waking it
//     for that would end the wait at once. The others' turns (the
//     reviewer's, the merge) go on.
//
// wake says that the developer is to be woken, with the returned m and why,
// and that the timer is the one to drop for it; with it false, skip says
// whether the round leaves the task alone.
func (d *Dispatcher) waiting(tm state.Timer, s TaskSnapshot, m Mover, why string) (nm Mover, nwhy string, wake, timed, skip bool) {
	if m == Done {
		return m, why, false, false, false
	}
	var ref waitRef
	_ = json.Unmarshal([]byte(tm.Ref), &ref)
	reason := ref.Reason
	if reason == "" {
		reason = "(no reason)"
	}
	switch {
	case !tm.Due.After(d.now()):
		return Developer, fmt.Sprintf("the wait you asked for is over (you waited for: %s)", reason), true, true, false
	case s.Heads() != ref.Heads:
		return Developer, fmt.Sprintf("the pull requests moved while you waited until %s for %s: that wait is cancelled; end with wait again if it still applies", tm.Due.Format(time.RFC3339), reason), true, false, false
	}
	ask := ""
	if ref.Asks != "" || ref.Asked == "" {
		known := strings.Fields(ref.Asks)
		for _, a := range d.standing(s) {
			if !slices.Contains(known, a.id) {
				ask = a.what
				break
			}
		}
	} else if a := d.askedOnHead(s); a != ref.Asked {
		ask = a
	}
	if ask != "" {
		return Developer, fmt.Sprintf("%s while you waited until %s for %s: that wait is cancelled; end with wait again if it still applies", ask, tm.Due.Format(time.RFC3339), reason), true, false, false
	}
	if m == Developer || m == CIPassed {
		return m, why, false, false, true
	}
	return m, why, false, false, false
}

// ask is a request for changes that stands on the head of a pull request.
type ask struct {
	// id names it by its review, with no space in it.
	id string
	// what says it to the developer.
	what string
}

// standing is every request for changes that stands on the head of one of
// the task's open pull requests, the user's and the reviewer's.
func (d *Dispatcher) standing(s TaskSnapshot) []ask {
	var out []ask
	for _, p := range s.Pulls {
		pr := gate.PullRequest{Number: p.Pull.Number, HeadSHA: p.Pull.Head, Talk: p.Talk}
		for _, w := range []struct{ who, login string }{{"user", d.User}, {"reviewer", d.Reviewer}} {
			if w.login == "" {
				continue
			}
			prev, ok := review.PreviousOf(pr, w.login)
			if !ok || prev.State != "CHANGES_REQUESTED" || prev.CommitID != p.Pull.Head {
				continue
			}
			a := ask{
				id:   fmt.Sprintf("#%d:%s-asked-%d", p.Pull.Number, w.who, prev.ReviewID),
				what: fmt.Sprintf("#%d: the %s requested changes on the head", p.Pull.Number, w.who),
			}
			// A change request the reviewer made on reading the head again
			// at the developer's ask is told apart from the one before it,
			// on the same head.
			if id := review.ProgressOf(pr, d.Reviewer, d.Developer, d.User).Reread; id != 0 && w.login == d.Reviewer {
				a.what += fmt.Sprintf(" again (review %d)", id)
			}
			out = append(out, a)
		}
	}
	return out
}

// askedOnHead says the first request for changes that stands; "" if none.
func (d *Dispatcher) askedOnHead(s TaskSnapshot) string {
	if as := d.standing(s); len(as) > 0 {
		return as[0].what
	}
	return ""
}

// asks names every request for changes that stands, by its review: "" for
// none. Two requests on one head differ.
func (d *Dispatcher) asks(s TaskSnapshot) string {
	var out []string
	for _, a := range d.standing(s) {
		out = append(out, a.id)
	}
	return strings.Join(out, " ")
}

// note keeps the requests for changes that stand in s as those the wait
// follows, so that only a later one cancels it.
func (r *waitRef) note(d *Dispatcher, s TaskSnapshot) {
	r.Seen, r.Asked, r.Asks = true, d.askedOnHead(s), d.asks(s)
}

// markWait notes what stands at the first round that sees the wait, if its
// end did not.
func (d *Dispatcher) markWait(ctx context.Context, tm state.Timer, s TaskSnapshot) (state.Timer, error) {
	var ref waitRef
	_ = json.Unmarshal([]byte(tm.Ref), &ref)
	if ref.Seen || d.DryRun {
		return tm, nil
	}
	ref.note(d, s)
	tm.Ref = ref.String()
	return d.Store.SetTimer(ctx, tm)
}
