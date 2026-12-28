package quota

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"
)

// Some models have a limit of their own in the Claude account, besides the
// windows every model shares. cage cannot see from a stream alone whose
// choice the run's model was, so it writes down the model of each run it
// starts on one named with the extra place (WriteRunModel). What such a run
// says of a limit cage does not know by name holds that model alone; from
// any other run it holds every agent, as the model is then the project's.

// usedUp is claude's word for a window that is used up.
const usedUp = "rejected"

// ModelReport is the last report of one limit by the runs cage started on
// one model named with the extra place.
type ModelReport struct {
	// Window is the report. Its Status is rejected when the limit is used
	// up, also when claude said so with at_limit, not with the status.
	Window
	// Asked is the model as the operator named it, and Model as the run's
	// init event did: an alias (fable) and the full name it stood for.
	Asked string `json:"asked"`
	Model string `json:"model,omitempty"`
	// Scope is claude's id of the limit, "" when it gave none, and Name the
	// name of the window, for one reported as a window.
	Scope string `json:"scope,omitempty"`
	Name  string `json:"name,omitempty"`
}

// ScopeReport is the last report of the limit with one id, from whatever
// run: a run on another model says how the limits it does not use stand.
type ScopeReport struct {
	Window
	// From is when the run that said so started. claude repeats what an
	// earlier answer of the run said, so only a run that started after a
	// limit was used up can say that it is not any more.
	From time.Time `json:"from"`
}

// ModelHold is until when the developer of the task in the extra place is
// not started or woken, because its model's own limit is used up.
type ModelHold struct {
	Model string
	Until time.Time
}

// Line says, for the operator, that the task waits for h, and how to run it
// without the wait.
func (h ModelHold) Line(task string) string {
	return fmt.Sprintf("the task %s waits: the usage limit of its model %s is used up until %s; its developer is not started or woken before that, and the other tasks go on. To run it on developer.model instead: cage task extra %s",
		task, h.Model, h.Until.Local().Format(time.DateTime), task)
}

// HeldModel is the hold at now of a task whose developer runs on model, as
// named with the extra place. Of the limits that hold, the one that holds
// the longest counts.
func (s State) HeldModel(model string, now time.Time) (ModelHold, bool) {
	h := ModelHold{Model: model}
	for _, r := range s.Models {
		if r.Status == usedUp && now.Before(r.ResetsAt) && r.ResetsAt.After(h.Until) && r.of(model) && !s.freed(r) {
			h.Until = r.ResetsAt
		}
	}
	return h, !h.Until.IsZero()
}

// freed reports whether the same limit, by its id, was said since r not to
// be used up: by a run that started after r was written, or by one on the
// same model, for a window that is the limit told a second time (addWindow).
func (s State) freed(r ModelReport) bool {
	if r.Scope == "" {
		return false
	}
	if sc, ok := s.Scopes[r.Scope]; ok && sc.Status != usedUp && sc.From.After(r.Seen) {
		return true
	}
	own, ok := s.Models[scopeKey(r.Asked, r.Scope)]
	return ok && own.Status != usedUp && own.Seen.After(r.Seen)
}

// scopeKey is the key in State.Models of asked's report of the limit id.
func scopeKey(asked, id string) string { return asked + " scope:" + id }

// of reports whether r is about model: the name it was asked by, the full
// name, or an alias of that, which is a part of it (fable of
// claude-fable-5-2). An alias of another version of the model is taken for
// the same: held too long, the operator can name another model; not held,
// the run may cost money.
func (r ModelReport) of(model string) bool {
	model, asked, full := bareModel(model), bareModel(r.Asked), bareModel(r.Model)
	switch {
	case model == "":
		return false
	case model == asked || model == full:
		return true
	}
	return !strings.HasPrefix(model, "claude-") && strings.Contains("-"+full+"-", "-"+model+"-")
}

// bareModel is a model's name without the context size (fable[1m]) and the
// date of its release, which do not change whose limit it uses.
func bareModel(m string) string {
	m, _, _ = strings.Cut(strings.ToLower(m), "[")
	return releaseDate.ReplaceAllString(m, "")
}

var releaseDate = regexp.MustCompile(`-[0-9]{8}$`)

// runModelFile is where the model of the run whose stream is at path is
// kept. It goes with the stream, by the name they share.
func runModelFile(stream string) string {
	return strings.TrimSuffix(stream, ".jsonl") + ".extra-model"
}

// WriteRunModel keeps that the run whose stream will be at path runs on
// model, named with the extra place. It is written before the run starts:
// what the task has now says nothing of a run that started earlier.
func WriteRunModel(stream, model string) error {
	return os.WriteFile(runModelFile(stream), []byte(model+"\n"), 0o600)
}

// runModel is what WriteRunModel kept for the stream, "" for a run on the
// project's own model.
func runModel(stream string) (string, error) {
	b, err := os.ReadFile(runModelFile(stream))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	return strings.TrimSpace(string(b)), nil
}

// CutOff is the hold that the run whose stream is at path asks for: the run
// was on a model named with the extra place, and the last it said of that
// model's own limit is that it is used up. It is false for a run on the
// project's own model, for a report that cannot be true at now (plausible),
// and for a limit that reset before the run began. One that reset since
// counts: the run ended for it all the same. room says that the run had said
// before that the same limit was not used up: it used up the rest itself.
func CutOff(stream string, began, now time.Time) (h ModelHold, room, ok bool, err error) {
	asked, err := runModel(stream)
	if err != nil || asked == "" {
		return ModelHold{}, false, false, err
	}
	fi, err := os.Stat(stream)
	if err != nil {
		return ModelHold{}, false, false, err
	}
	rs, err := readStream(stream, asked, fi.ModTime(), now)
	if err != nil {
		return ModelHold{}, false, false, err
	}
	h, ok = State{Models: rs.models, Scopes: rs.scopes}.HeldModel(asked, began)
	for k, r := range rs.models {
		room = room || r.Status == usedUp && rs.room[k]
	}
	return h, ok && room, ok, nil
}

// scope is one entry of a rate_limit_event's usageScopes.
type scope struct {
	ID          string   `json:"usage_scope"`
	Utilization *float64 `json:"utilization"`
	ResetsAt    int64    `json:"resets_at"`
	AtLimit     *bool    `json:"at_limit"`
}

// window is what the entry says, or false when it does not say whether the
// limit is used up, or until when.
func (sc scope) window(seen time.Time, timed bool, now time.Time) (Window, bool) {
	resets, ok := resetTime(sc.ResetsAt)
	if !ok || sc.AtLimit == nil {
		return Window{}, false
	}
	w := Window{ResetsAt: resets, Status: "allowed", Seen: seen, Timed: timed}
	if *sc.AtLimit {
		w.Status = usedUp
	}
	if sc.Utilization != nil {
		w.Utilization = *sc.Utilization
	}
	return w, plausible("", w, now)
}

// scopes reads usageScopes: the limit the request counted against, if any,
// and the others by id. Each entry is read alone, so that one in a form cage
// does not know loses neither the others nor the event's windows.
func scopes(raw json.RawMessage) (claimed *scope, others map[string]scope) {
	var u struct {
		Claimed json.RawMessage `json:"claimed"`
		Others  json.RawMessage `json:"others"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &u) != nil {
		return nil, nil
	}
	var c *scope
	if json.Unmarshal(u.Claimed, &c) == nil {
		claimed = c
	}
	var os map[string]json.RawMessage
	if json.Unmarshal(u.Others, &os) == nil {
		others = map[string]scope{}
		for id, b := range os {
			var sc scope
			if json.Unmarshal(b, &sc) == nil {
				others[id] = sc
			}
		}
	}
	return claimed, others
}

// reports are what one stream says.
type reports struct {
	windows map[string]Window
	models  map[string]ModelReport
	scopes  map[string]ScopeReport
	// room has the keys of models whose limit the stream said, at any time,
	// not to be used up.
	room map[string]bool
}

// keepModel is addModel to r, of the stream's next report.
func (r *reports) keepModel(m ModelReport) {
	if m.Status != usedUp {
		r.room[m.key()] = true
	}
	addModel(r.models, m, later)
}

// key is r's key in State.Models.
func (r ModelReport) key() string {
	if r.Name == "" {
		return scopeKey(r.Asked, r.Scope)
	}
	return r.Asked + " window:" + r.Name
}

// addModel keeps r, or the report of the same limit it has, by the rule of
// pick.
func addModel(m map[string]ModelReport, r ModelReport, pick func(old, w Window) Window) {
	key := r.key()
	if old, ok := m[key]; ok {
		// The id that one report of a window gave (addWindow) stays with
		// the window until it resets: another may come without it.
		if old.ResetsAt.Equal(r.ResetsAt) {
			if r.Scope == "" {
				r.Scope = old.Scope
			} else if old.Scope == "" {
				old.Scope = r.Scope
			}
		}
		if w := pick(old.Window, r.Window); w != r.Window {
			old.Window = w
			r = old
		}
	}
	m[key] = r
}

// addScope keeps r unless a run that started later, or this one later on,
// said otherwise.
func addScope(m map[string]ScopeReport, id string, r ScopeReport) {
	old, ok := m[id]
	if !ok || r.From.After(old.From) || r.From.Equal(old.From) && !r.Seen.Before(old.Seen) {
		m[id] = r
	}
}

// addScopes keeps what an event of the stream says in usageScopes. asked and
// model are the run's (ModelReport), asked "" for a run on the project's own
// model, whose claimed limit holds nothing. It returns the claimed limit,
// when it is used up.
func (r *reports) addScopes(raw json.RawMessage, asked, model string, from, seen time.Time, timed bool, now time.Time) *ModelReport {
	claimed, others := scopes(raw)
	add := func(id string, w Window) {
		if id != "" && timed && !from.IsZero() {
			addScope(r.scopes, id, ScopeReport{Window: w, From: from})
		}
	}
	for id, sc := range others {
		if w, ok := sc.window(seen, timed, now); ok {
			add(id, w)
		}
	}
	if claimed == nil {
		return nil
	}
	w, ok := claimed.window(seen, timed, now)
	if !ok {
		return nil
	}
	add(claimed.ID, w)
	if asked == "" {
		return nil
	}
	m := ModelReport{Window: w, Asked: asked, Model: model, Scope: claimed.ID}
	r.keepModel(m)
	if w.Status != usedUp {
		return nil
	}
	return &m
}

// addWindow keeps what an event says of a window. One cage does not know,
// from a run on a model named with the extra place, is that model's. It has
// the id of the event's claimed limit when both are used up until the same
// time: they are then one limit told twice.
func (r *reports) addWindow(name string, w Window, asked, model string, claim *ModelReport) {
	if asked == "" || name == FiveHour || name == SevenDay {
		r.windows[name] = later(r.windows[name], w)
		return
	}
	m := ModelReport{Window: w, Asked: asked, Model: model, Name: name}
	if claim != nil && w.Status == usedUp && w.ResetsAt.Equal(claim.ResetsAt) {
		m.Scope = claim.Scope
	}
	r.keepModel(m)
}
