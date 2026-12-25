// Package usage keeps what each agent's run used of the Claude account:
// its tokens and its cost, one record a run, in a file (JSON lines) of the
// project's state directory. The runs' own outputs do not last (a task's
// streams go with the task), so the record is taken when a run ends.
package usage

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"slices"
	"time"
	"unicode"
)

// File is the name of the usage file in a project's state directory.
const File = "usage.jsonl"

// Path is the usage file of the state directory dir.
func Path(dir string) string { return filepath.Join(dir, File) }

// Tokens are a run's tokens, as claude counts them.
type Tokens struct {
	Input         int64 `json:"input_tokens"`
	CacheCreation int64 `json:"cache_creation_input_tokens"`
	CacheRead     int64 `json:"cache_read_input_tokens"`
	Output        int64 `json:"output_tokens"`
}

func (t *Tokens) add(o Tokens) {
	t.Input += o.Input
	t.CacheCreation += o.CacheCreation
	t.CacheRead += o.CacheRead
	t.Output += o.Output
}

func (t Tokens) valid() bool {
	return t.Input >= 0 && t.CacheCreation >= 0 && t.CacheRead >= 0 && t.Output >= 0
}

// Record is one run of an agent.
type Record struct {
	Time time.Time `json:"time"`
	// Role is developer, reviewer or planner. Records of an older cage may
	// also have report: the progress report, which cage no longer makes.
	Role string `json:"role"`
	// Task is the developer's task; for the reviewer, the task whose pull
	// request it reviewed, if the pull request is a task's.
	Task string `json:"task,omitempty"`
	// Repo and PR are the pull request the reviewer reviewed.
	Repo string `json:"repo,omitempty"`
	PR   int    `json:"pr,omitempty"`
	// Models are the models the run used, sorted.
	Models []string `json:"models,omitempty"`
	Tokens
	CostUSD float64 `json:"total_cost_usd"`
	Turns   int     `json:"num_turns"`
	// Compactions is how many times claude compacted the session in the run.
	// Nil when it was not told: a record of an older cage, or a run whose
	// output is its result alone (the reviewer's and the planner's).
	Compactions *int `json:"compactions,omitempty"`
}

// maxModels and maxModelName bound what a result may name.
const (
	maxModels    = 16
	maxModelName = 128
)

// modelUse is what one model used, as a result's modelUsage counts it.
type modelUse struct {
	Input         int64   `json:"inputTokens"`
	CacheCreation int64   `json:"cacheCreationInputTokens"`
	CacheRead     int64   `json:"cacheReadInputTokens"`
	Output        int64   `json:"outputTokens"`
	CostUSD       float64 `json:"costUSD"`
}

// result is claude's result event: the last event of --output-format
// stream-json, and the whole of --output-format json.
type result struct {
	Type    string  `json:"type"`
	CostUSD float64 `json:"total_cost_usd"`
	Turns   int     `json:"num_turns"`
	Usage   Tokens  `json:"usage"`
	// ModelUsage and CostUSD are the session's: a resumed session's
	// result counts its earlier runs too. SinceLast is this run's.
	ModelUsage map[string]modelUse `json:"modelUsage"`
	SinceLast  map[string]modelUse `json:"model_usage_since_last_result"`
}

// FromOutput reads claude's output at path (stream-json or json) and
// returns what its last result event says of the run: r with Models,
// Tokens, CostUSD and Turns set. They are the run's own, not its session's:
// a resumed session's total_cost_usd and modelUsage hold its earlier runs
// as well, so model_usage_since_last_result, summed over the models, is
// taken when the result has it; else modelUsage (a run that started its
// session: the reviewer's and the planner's), else usage and
// total_cost_usd. Compactions is counted from the events of a stream.
func FromOutput(path string, r Record) (Record, error) {
	f, err := os.Open(path)
	if err != nil {
		return r, err
	}
	defer f.Close()
	var last []byte
	compactions, stream := 0, false
	br := bufio.NewReader(f)
	for {
		line, err := br.ReadBytes('\n')
		if bytes.Contains(line, []byte(`"result"`)) {
			var t struct {
				Type string `json:"type"`
			}
			if json.Unmarshal(line, &t) == nil && t.Type == "result" {
				last = line
			}
		}
		if bytes.Contains(line, []byte(`"system"`)) {
			var t struct {
				Type    string `json:"type"`
				Subtype string `json:"subtype"`
			}
			if json.Unmarshal(line, &t) == nil && t.Type == "system" {
				stream = true
				if t.Subtype == "compact_boundary" {
					compactions++
				}
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return r, err
		}
	}
	if last == nil {
		return r, fmt.Errorf("%s has no result", path)
	}
	var res result
	if err := json.Unmarshal(last, &res); err != nil {
		return r, fmt.Errorf("the result in %s: %w", path, err)
	}
	if !validCost(res.CostUSD) || res.Turns < 0 || !res.Usage.valid() {
		return r, fmt.Errorf("the result in %s has a negative or impossible count", path)
	}
	r.Models, r.Tokens, r.CostUSD, r.Turns = nil, res.Usage, res.CostUSD, res.Turns
	r.Compactions = nil
	if stream {
		r.Compactions = &compactions
	}
	models := res.SinceLast
	if models == nil {
		models = res.ModelUsage
	}
	if len(models) > maxModels {
		return r, fmt.Errorf("the result in %s names %d models", path, len(models))
	}
	if len(models) > 0 {
		r.Tokens, r.CostUSD = Tokens{}, 0
	}
	for name, m := range models {
		t := Tokens{Input: m.Input, CacheCreation: m.CacheCreation, CacheRead: m.CacheRead, Output: m.Output}
		if !t.valid() || !validCost(m.CostUSD) || name == "" || len(name) > maxModelName || !printable(name) {
			return r, fmt.Errorf("the result in %s has a bad model entry", path)
		}
		r.Tokens.add(t)
		r.CostUSD += m.CostUSD
		r.Models = append(r.Models, name)
	}
	slices.Sort(r.Models)
	return r, nil
}

func validCost(c float64) bool { return !math.IsNaN(c) && !math.IsInf(c, 0) && c >= 0 }

func printable(s string) bool {
	for _, c := range s {
		if !unicode.IsPrint(c) {
			return false
		}
	}
	return true
}

// Keep takes the record of the run whose output is at out (FromOutput),
// stamps it with now, and appends it to the usage file of the state
// directory dir.
func Keep(dir, out string, r Record, now time.Time) error {
	r, err := FromOutput(out, r)
	if err != nil {
		return err
	}
	r.Time = now.UTC()
	return Append(Path(dir), r)
}

// Append adds r to the file at path as one line, creating the file when
// missing. The line goes out in one write to a file opened for appending,
// so processes that write at once do not interleave within a line.
func Append(path string, r Record) error {
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(append(b, '\n')); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// Read reads the records of the file at path made at or after since, in
// order. A missing file holds none. A line that is not a record is skipped
// and counted in bad (a write cut short by a crash).
func Read(path string, since time.Time) (recs []Record, bad int, err error) {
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
		if json.Unmarshal(sc.Bytes(), &r) != nil || r.Role == "" {
			bad++
			continue
		}
		if r.Time.Before(since) {
			continue
		}
		recs = append(recs, r)
	}
	return recs, bad, sc.Err()
}

// Sum is the total of some runs.
type Sum struct {
	Key  string
	Runs int
	Tokens
	CostUSD float64
	// Compactions is the sum over the Counted runs, those whose record has it.
	Compactions int
	Counted     int
}

func (s *Sum) add(r Record) {
	if r.Compactions != nil {
		s.Compactions += *r.Compactions
		s.Counted++
	}
	s.Runs++
	s.Tokens.add(r.Tokens)
	s.CostUSD += r.CostUSD
}

// Total is the total of recs.
func Total(recs []Record) Sum {
	var s Sum
	for _, r := range recs {
		s.add(r)
	}
	return s
}

// By sums recs by key (a record whose key is empty is left out), the
// costliest first.
func By(recs []Record, key func(Record) string) []Sum {
	at := map[string]int{}
	var out []Sum
	for _, r := range recs {
		k := key(r)
		if k == "" {
			continue
		}
		i, ok := at[k]
		if !ok {
			i = len(out)
			at[k] = i
			out = append(out, Sum{Key: k})
		}
		out[i].add(r)
	}
	slices.SortStableFunc(out, func(a, b Sum) int {
		switch {
		case a.CostUSD > b.CostUSD:
			return -1
		case a.CostUSD < b.CostUSD:
			return 1
		}
		return 0
	})
	return out
}
