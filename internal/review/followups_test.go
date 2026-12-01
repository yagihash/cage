package review

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestResultTextAndRecords(t *testing.T) {
	got, err := ResultText([]byte(`{"type":"result","is_error":false,"result":"ok\n<!-- cage:follow-ups -->\n- a\n- b\n"}`))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	recs := RecordsOf(got, Target{Repo: "o/r", N: 3, Head: "abc"}, "open", now)
	if len(recs) != 2 || recs[1] != (Record{Repo: "o/r", N: 3, Head: "abc", State: "open", Item: "b", Time: now}) {
		t.Errorf("records = %+v", recs)
	}
	for _, bad := range []string{"", "not json", `{"type":"result"}`} {
		if _, err := ResultText([]byte(bad)); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if recs := RecordsOf("no section", Target{}, "open", now); len(recs) != 0 {
		t.Errorf("no section gave %+v", recs)
	}
	if recs := RecordsOf("x\n<!-- cage:follow-ups -->\n(none)\n", Target{Repo: "o/r", N: 3}, "open", now); len(recs) != 1 || recs[0].Item != "" {
		t.Errorf("an empty section gave %+v", recs)
	}
}

func TestLatestRecordsTakesTheLatestReviewOfEachPullRequest(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	recs := []Record{
		{Repo: "o/r", N: 1, Item: "old", State: "open", Time: t0},
		{Repo: "o/r", N: 2, Item: "x", State: "merged", Time: t0},
		{Repo: "o/r", N: 1, Item: "a", State: "open", Time: t0.Add(time.Hour)},
		{Repo: "o/r", N: 1, Item: "b", State: "open", Time: t0.Add(time.Hour)},
		{Repo: "o/r", N: 2, Item: "", State: "merged", Time: t0.Add(time.Hour)}, // a review that lists none
	}
	var items []string
	for _, r := range LatestRecords(recs) {
		items = append(items, r.Item)
	}
	if strings.Join(items, ",") != "a,b" {
		t.Errorf("items = %v", items)
	}
	if got := LatestRecords(recs, "merged"); len(got) != 0 {
		t.Errorf("merged = %+v", got)
	}
}

func TestAppendKeepsEveryLineWhole(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", "f.jsonl")
	var wg sync.WaitGroup
	const writers, per = 8, 20
	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < per; i++ {
				long := strings.Repeat("x", 5000)
				if err := Append(path, []Record{{Repo: "o/r", N: w, Item: long, Time: time.Now()}, {Repo: "o/r", N: w, Item: long, Time: time.Now()}}); err != nil {
					t.Error(err)
				}
			}
		}()
	}
	wg.Wait()
	recs, bad, err := ReadRecords(path)
	if err != nil || bad != 0 || len(recs) != writers*per*2 {
		t.Errorf("%d records, %d bad, err %v", len(recs), bad, err)
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", fi.Mode().Perm())
	}
}

func TestReadRecordsOfAMissingFileAndABadLine(t *testing.T) {
	dir := t.TempDir()
	if recs, bad, err := ReadRecords(filepath.Join(dir, "none")); err != nil || recs != nil || bad != 0 {
		t.Errorf("missing: %v %d %v", recs, bad, err)
	}
	p := filepath.Join(dir, "f")
	os.WriteFile(p, []byte("{\"repo\":\"o/r\",\"item\":\"a\"}\n{cut\n"), 0o600)
	if recs, bad, err := ReadRecords(p); err != nil || len(recs) != 1 || bad != 1 {
		t.Errorf("%v %d %v", recs, bad, err)
	}
}

func TestLoadConfigDefaultsTheFollowUpsFileNextToTheLogs(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "review.yaml")
	base := "github: {repositories: [o/r], issuer: https://example.com/i}\nreviewer: r\nuser: u\nagent: a.yaml\nprompt: p.md\nlog_dir: logs\n"
	os.WriteFile(p, []byte(base), 0o600)
	c, err := LoadConfig(p)
	if err != nil || c.FollowUps != filepath.Join(dir, "state", "follow-ups.jsonl") {
		t.Errorf("%q %v", c.FollowUps, err)
	}
	os.WriteFile(p, []byte(base+"follow_ups: f.jsonl\n"), 0o600)
	if c, err = LoadConfig(p); err != nil || c.FollowUps != filepath.Join(dir, "f.jsonl") {
		t.Errorf("%q %v", c.FollowUps, err)
	}
}

// An Ended record gives the pull request's state; the items are the latest
// review's (ADR-20261201T182203Z-e385771a).
func TestLatestRecordsTakesTheEnd(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	recs := []Record{
		{Repo: "o/r", N: 1, State: "open", Item: "old", Time: t0},
		{Repo: "o/r", N: 1, State: "open", Item: "a", Time: t0.Add(time.Hour)},
		{Repo: "o/r", N: 1, State: "open", Item: "b", Time: t0.Add(time.Hour)},
		{Repo: "o/r", N: 1, State: "merged", Ended: true, Time: t0.Add(2 * time.Hour)},
		{Repo: "o/r", N: 2, State: "open", Item: "c", Time: t0},
	}
	closed := LatestRecords(recs, "merged", "closed")
	if len(closed) != 2 || closed[0].Item != "a" || closed[1].Item != "b" || closed[0].State != "merged" {
		t.Errorf("closed: %+v", closed)
	}
	open := LatestRecords(recs, "open")
	if len(open) != 1 || open[0].Item != "c" {
		t.Errorf("open: %+v", open)
	}
	ps := Pulls(append(recs,
		Record{Repo: "o/r", N: 3, State: "open", Time: t0}, // a review with no items
		Record{Repo: "O/R", N: 2, State: "merged", Ended: true, Time: t0.Add(time.Hour)},
	), "O/R")
	if len(ps) != 2 || ps[0].N != 1 || ps[0].State != "merged" || ps[1].N != 2 || ps[1].State != "merged" {
		t.Errorf("pulls: %+v", ps)
	}
	// An end written in another case is the same pull request's.
	if got := LatestRecords(append(recs, Record{Repo: "O/R", N: 2, State: "closed", Ended: true, Time: t0.Add(time.Hour)}), "closed"); len(got) != 1 || got[0].Item != "c" {
		t.Errorf("closed in another case: %+v", got)
	}
}
