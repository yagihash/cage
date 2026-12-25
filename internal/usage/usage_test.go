package usage

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func write(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "out.jsonl")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// A stream's last result is taken, and its tokens are modelUsage's summed:
// the usage field may hold only the last part of the run.
func TestFromOutputTakesTheLastResultOfAStream(t *testing.T) {
	stream := `{"type":"system","subtype":"init","model":"claude-sonnet-5-5"}
{"type":"assistant","message":{"content":[{"type":"text","text":"the word \"result\" in passing"}]}}
{"type":"result","total_cost_usd":0.1,"num_turns":1,"usage":{"input_tokens":1}}
{"type":"result","total_cost_usd":0.75,"num_turns":10,"usage":{"input_tokens":18,"cache_creation_input_tokens":11906,"cache_read_input_tokens":831338,"output_tokens":2739},` +
		`"modelUsage":{"claude-sonnet-5-5":{"inputTokens":76,"outputTokens":19288,"cacheReadInputTokens":2527074,"cacheCreationInputTokens":74691,"costUSD":0.7},` +
		`"claude-haiku-5-5":{"inputTokens":4,"outputTokens":12,"cacheReadInputTokens":6,"cacheCreationInputTokens":9,"costUSD":0.05}}}
`
	r, err := FromOutput(write(t, stream), Record{Role: "developer", Task: "00001-a"})
	if err != nil {
		t.Fatal(err)
	}
	want := Record{Role: "developer", Task: "00001-a", Models: []string{"claude-haiku-5-5", "claude-sonnet-5-5"},
		Tokens: Tokens{Input: 80, CacheCreation: 74700, CacheRead: 2527080, Output: 19300}, CostUSD: 0.75, Turns: 10, Compactions: new(int)}
	if !reflect.DeepEqual(r, want) {
		t.Errorf("got %+v\nwant %+v", r, want)
	}
}

// A resumed session's result counts its earlier runs in total_cost_usd and
// modelUsage: the run's own is model_usage_since_last_result.
func TestFromOutputTakesARunNotItsSession(t *testing.T) {
	out := `{"type":"result","total_cost_usd":0.745,"num_turns":10,"usage":{"input_tokens":18,"cache_read_input_tokens":831338},` +
		`"modelUsage":{"claude-sonnet-5-5":{"inputTokens":76,"cacheReadInputTokens":2527074,"costUSD":0.745}},` +
		`"model_usage_since_last_result":{"claude-sonnet-5-5":{"inputTokens":18,"cacheCreationInputTokens":11906,"cacheReadInputTokens":831338,"outputTokens":2739,"costUSD":0.158}}}`
	r, err := FromOutput(write(t, out), Record{Role: "developer"})
	if err != nil {
		t.Fatal(err)
	}
	if r.Tokens != (Tokens{18, 11906, 831338, 2739}) || r.CostUSD != 0.158 || r.Turns != 10 || len(r.Models) != 1 {
		t.Errorf("got %+v", r)
	}
	bad := `{"type":"result","model_usage_since_last_result":{"m":{"costUSD":-1}}}`
	if _, err := FromOutput(write(t, bad), Record{}); err == nil {
		t.Error("a negative cost of a model passed")
	}
}

// A stream tells each compaction with an event; the same words in a tool's
// output are not one. A result alone does not tell.
func TestFromOutputCountsCompactions(t *testing.T) {
	stream := `{"type":"system","subtype":"init"}
{"type":"system","subtype":"compact_boundary","compact_metadata":{"trigger":"auto","pre_tokens":121125}}
{"type":"user","message":{"content":"{\"type\":\"system\",\"subtype\":\"compact_boundary\"}"}}
{"type":"system","subtype":"compact_boundary"}
{"type":"result","num_turns":3}
`
	told, err := FromOutput(write(t, stream), Record{Role: "developer"})
	if err != nil {
		t.Fatal(err)
	}
	if told.Compactions == nil || *told.Compactions != 2 {
		t.Errorf("got %v, want 2", told.Compactions)
	}
	alone, err := FromOutput(write(t, `{"type":"result","num_turns":3}`), Record{Role: "reviewer"})
	if err != nil {
		t.Fatal(err)
	}
	if alone.Compactions != nil {
		t.Errorf("a result alone tells %d", *alone.Compactions)
	}
	if s := Total([]Record{told, alone}); s.Runs != 2 || s.Counted != 1 || s.Compactions != 2 {
		t.Errorf("sum %+v", s)
	}
}

// --output-format json is the result alone; without modelUsage its usage stands.
func TestFromOutputReadsJSONOutput(t *testing.T) {
	out := `{"type":"result","result":"done","total_cost_usd":0.43,"num_turns":9,"usage":{"input_tokens":18,"cache_creation_input_tokens":35375,"cache_read_input_tokens":335903,"output_tokens":4343}}`
	r, err := FromOutput(write(t, out), Record{Role: "reviewer"})
	if err != nil {
		t.Fatal(err)
	}
	if r.Tokens != (Tokens{18, 35375, 335903, 4343}) || r.CostUSD != 0.43 || r.Turns != 9 || r.Models != nil {
		t.Errorf("got %+v", r)
	}
}

func TestFromOutputRefusesWhatIsNoRun(t *testing.T) {
	for name, out := range map[string]string{
		"no result":     `{"type":"assistant"}` + "\n",
		"negative cost": `{"type":"result","total_cost_usd":-1}`,
		"negative turn": `{"type":"result","num_turns":-1}`,
		"negative use":  `{"type":"result","usage":{"output_tokens":-5}}`,
		"bad model":     `{"type":"result","modelUsage":{"x\u001b[2J":{"inputTokens":1}}}`,
		"bad model use": `{"type":"result","modelUsage":{"m":{"inputTokens":-1}}}`,
		"long model":    `{"type":"result","modelUsage":{"` + strings.Repeat("m", 200) + `":{}}}`,
		"wrong type":    `{"type":"result","total_cost_usd":"1"}`,
	} {
		if _, err := FromOutput(write(t, out), Record{Role: "developer"}); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	if _, err := FromOutput(filepath.Join(t.TempDir(), "missing"), Record{}); err == nil {
		t.Error("a missing output: no error")
	}
}

// Keep appends one line a run; runs that end at once each keep theirs,
// whole. Read skips a broken line and the runs before since.
func TestKeepAppendsAndReadReads(t *testing.T) {
	dir := t.TempDir()
	out := write(t, `{"type":"result","total_cost_usd":0.5,"num_turns":2,"usage":{"output_tokens":7}}`)
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Go(func() {
			if err := Keep(dir, out, Record{Role: "developer", Task: "t"}, now.Add(time.Duration(i)*time.Hour)); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	f, _ := os.OpenFile(Path(dir), os.O_WRONLY|os.O_APPEND, 0)
	f.WriteString(`{"time":"2026-12-22T00:00:00Z","role":"dev` + "\n")
	f.Close()
	if fi, err := os.Stat(Path(dir)); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("the file: %v, %v", fi, err)
	}
	recs, bad, err := Read(Path(dir), now.Add(10*time.Hour))
	if err != nil || bad != 1 || len(recs) != 10 {
		t.Fatalf("read %d records, %d bad, err %v", len(recs), bad, err)
	}
	if r := recs[0]; r.Role != "developer" || r.Task != "t" || r.Output != 7 || r.CostUSD != 0.5 || r.Turns != 2 || r.Time.Before(now.Add(10*time.Hour)) {
		t.Errorf("record %+v", r)
	}
	if recs, bad, err := Read(filepath.Join(dir, "none"), time.Time{}); recs != nil || bad != 0 || err != nil {
		t.Errorf("a missing file: %v %d %v", recs, bad, err)
	}
}

func TestByAndTotal(t *testing.T) {
	recs := []Record{
		{Role: "developer", Task: "a", Tokens: Tokens{Output: 1}, CostUSD: 1},
		{Role: "reviewer", Task: "b", Tokens: Tokens{Output: 2}, CostUSD: 3},
		{Role: "developer", Task: "a", Tokens: Tokens{Output: 4}, CostUSD: 1},
		{Role: "planner", CostUSD: 0.5},
	}
	got := By(recs, func(r Record) string { return r.Task })
	want := []Sum{{Key: "b", Runs: 1, Tokens: Tokens{Output: 2}, CostUSD: 3}, {Key: "a", Runs: 2, Tokens: Tokens{Output: 5}, CostUSD: 2}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("by task %+v", got)
	}
	if s := Total(recs); s.Runs != 4 || s.Output != 7 || s.CostUSD != 5.5 {
		t.Errorf("total %+v", s)
	}
}
