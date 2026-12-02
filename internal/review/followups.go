package review

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Record is one follow-up the reviewer listed, as kept in the follow-ups
// file (one JSON object per line).
type Record struct {
	Repo string `json:"repo"`
	N    int    `json:"pr"`
	Head string `json:"head"`
	// State is the pull request's state when the record was made: when
	// the review ended (open, or merged or closed if it ended meanwhile),
	// or, in an Ended record, merged or closed.
	State string    `json:"state"`
	Item  string    `json:"item"`
	Time  time.Time `json:"time"`
	// Ended marks the record cage review adds when it finds the pull
	// request merged or closed: it has no item, and is no review
	// (ADR-20261201T182203Z-e385771a).
	Ended bool `json:"ended,omitempty"`
}

// ResultText returns the "result" field of claude's JSON output
// (--output-format json): the reviewer's last message.
func ResultText(out []byte) (string, error) {
	var r struct {
		Result *string `json:"result"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(out), &r); err != nil {
		return "", fmt.Errorf("the reviewer's output is not JSON: %w", err)
	}
	if r.Result == nil {
		return "", errors.New("the reviewer's output has no result")
	}
	return *r.Result, nil
}

// RecordsOf returns the follow-ups in the reviewer's report, as records of
// t's review that ended at now with the pull request in state. A report
// with the section but no item gives one record with an empty Item: that
// review lists none, so it replaces the earlier ones (LatestRecords). A
// report without the section gives nothing.
func RecordsOf(report string, t Target, state string, now time.Time) []Record {
	var recs []Record
	for _, item := range FollowUps(report) {
		recs = append(recs, Record{Repo: t.Repo, N: t.N, Head: t.Head, State: state, Item: item, Time: now.UTC()})
	}
	if len(recs) == 0 && strings.Contains(report, FollowUpsMarker) {
		recs = append(recs, Record{Repo: t.Repo, N: t.N, Head: t.Head, State: state, Time: now.UTC()})
	}
	return recs
}

// key is a pull request, its repository in any case.
type key struct {
	repo string
	n    int
}

func keyOf(r Record) key { return key{strings.ToLower(r.Repo), r.N} }

// LatestRecords returns, for each pull request, the items of its latest
// review (each review repeats the ones still open, as in ADR-031), in the
// order the pull requests first appear. The records of one review share
// their Time. States, when not empty, keeps the pull requests whose state
// is in it: the state of their latest record, an Ended one included
// (ADR-20261201T182203Z-e385771a).
func LatestRecords(recs []Record, states ...string) []Record {
	review := map[key]time.Time{} // the latest review's
	stateAt := map[key]Record{}   // the latest record, an Ended one too
	var order []key
	for _, r := range recs {
		k := keyOf(r)
		last, seen := stateAt[k]
		if !seen {
			order = append(order, k)
		}
		if !seen || !r.Time.Before(last.Time) {
			stateAt[k] = r
		}
		if t, ok := review[k]; !r.Ended && (!ok || r.Time.After(t)) {
			review[k] = r.Time
		}
	}
	var out []Record
	for _, k := range order {
		if len(states) > 0 && !slices.Contains(states, stateAt[k].State) {
			continue
		}
		t, ok := review[k]
		if !ok {
			continue
		}
		for _, r := range recs {
			if keyOf(r) == k && !r.Ended && r.Time.Equal(t) && r.Item != "" {
				r.State = stateAt[k].State
				out = append(out, r)
			}
		}
	}
	return out
}

// PullState is what the records say of one pull request of a repository.
type PullState struct {
	N int
	// State is the state of its latest record.
	State string
	// Last is the time of its latest record: an Ended record goes after it.
	Last time.Time
}

// Pulls returns the pull requests of repo whose latest review listed
// items, with their state as the records say.
func Pulls(recs []Record, repo string) []PullState {
	repo = strings.ToLower(repo)
	last := map[int]Record{}
	items := map[int]time.Time{}
	reviewed := map[int]time.Time{}
	var order []int
	for _, r := range recs {
		if strings.ToLower(r.Repo) != repo {
			continue
		}
		l, seen := last[r.N]
		if !seen {
			order = append(order, r.N)
		}
		if !seen || !r.Time.Before(l.Time) {
			last[r.N] = r
		}
		if !r.Ended {
			if t, ok := reviewed[r.N]; !ok || r.Time.After(t) {
				reviewed[r.N] = r.Time
			}
			if r.Item != "" {
				if t, ok := items[r.N]; !ok || r.Time.After(t) {
					items[r.N] = r.Time
				}
			}
		}
	}
	var out []PullState
	for _, n := range order {
		if t, ok := items[n]; !ok || !t.Equal(reviewed[n]) {
			continue // its latest review listed nothing
		}
		out = append(out, PullState{N: n, State: last[n].State, Last: last[n].Time})
	}
	return out
}

// Append adds recs to the file at path, creating it (and its directory)
// when missing. Each record is one line, and all of recs go out in one
// write to a file opened for appending, so processes that write at once
// do not interleave within a line.
func Append(path string, recs []Record) error {
	if len(recs) == 0 {
		return nil
	}
	var buf bytes.Buffer
	for _, r := range recs {
		b, err := json.Marshal(r)
		if err != nil {
			return err
		}
		buf.Write(b)
		buf.WriteByte('\n')
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(buf.Bytes()); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// ReadRecords reads the file at path in order. A missing file holds
// nothing. A line that is not a record is skipped and counted in bad (a
// write cut short by a crash).
func ReadRecords(path string) (recs []Record, bad int, err error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		if len(bytes.TrimSpace(sc.Bytes())) == 0 {
			continue
		}
		var r Record
		if json.Unmarshal(sc.Bytes(), &r) != nil {
			bad++
			continue
		}
		recs = append(recs, r)
	}
	return recs, bad, sc.Err()
}
