package cli

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/yagihash/cage/internal/state"
)

func cageRemind(t *testing.T, dir string, args ...string) (string, string, int) {
	t.Helper()
	env, out, errb := testEnv(dir)
	code := Main(context.Background(), append([]string{"cage", "remind"}, args...), env)
	return out.String(), errb.String(), code
}

func TestRemind(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	dir := writeProject(t)
	// Before there is a store, the list is empty, and makes none.
	if out, e, code := cageRemind(t, dir, "list", "--json"); code != 0 || strings.TrimSpace(out) != "[]" {
		t.Fatalf("no store: %d, %q, %q", code, out, e)
	}
	out, e, code := cageTask(t, dir, "", "add", "one")
	if code != 0 {
		t.Fatal(e)
	}
	task := strings.TrimSpace(out)

	out, e, code = cageRemind(t, dir, "add", "put the limit back", "--when-ended", task)
	if code != 0 || !strings.HasSuffix(out, "\twhen "+task+" has ended\tput the limit back\n") {
		t.Fatalf("--when-ended: %d, %q, %q", code, out, e)
	}
	number, _, _ := strings.Cut(out, "\t")
	before := time.Now()
	if _, e, code := cageRemind(t, dir, "add", "--at", "3h", "compare\u202e again"); code != 0 {
		t.Fatal(e)
	}
	out, _, _ = cageRemind(t, dir, "list")
	if strings.Count(out, "\n") != 2 || !strings.HasPrefix(out, number+"\t") || !strings.HasSuffix(out, "\tcompare? again\n") {
		t.Errorf("list: %q", out)
	}
	out, _, _ = cageRemind(t, dir, "list", "--json")
	var rs []state.Reminder
	if err := json.Unmarshal([]byte(out), &rs); err != nil || len(rs) != 2 || rs[0].Task != task || strings.Contains(out, "0001-01-01") {
		t.Fatalf("list --json: %v, %s", err, out)
	}
	if d := rs[1].At.Sub(before); d < 3*time.Hour-2*time.Second || d > 3*time.Hour+time.Minute {
		t.Errorf("--at 3h is in %s", d)
	}

	if out, e, code := cageRemind(t, dir, "drop", number); code != 0 || out != number+"\tdropped\n" {
		t.Errorf("drop: %d, %q, %q", code, out, e)
	}
	if out, _, _ := cageRemind(t, dir, "list"); strings.Count(out, "\n") != 1 {
		t.Errorf("after the drop: %q", out)
	}
	if _, e, code := cageTask(t, dir, "", "cancel", task); code != 0 {
		t.Fatal(e)
	}
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"drop", number}, "no such reminder"},
		{[]string{"drop", "x"}, "not the number"},
		{[]string{"add", "x"}, "one of --when-ended and --at"},
		{[]string{"add", "x", "--at", "3h", "--when-ended", task}, "one of --when-ended and --at"},
		{[]string{"add", "x", "--when-ended", ""}, "is empty"},
		{[]string{"add", "x", "--when-ended", task}, "ended already: it is cancelled"},
		{[]string{"add", "x", "--when-ended", "nope"}, "no such task"},
		{[]string{"add", "--at", "3h"}, "usage:"},
		{[]string{"add", "x", "--at", ""}, "give a time"},
	} {
		if _, e, code := cageRemind(t, dir, c.args...); code == 0 || !strings.Contains(e, c.want) {
			t.Errorf("%q: %d, %q, want %q", c.args, code, e, c.want)
		}
	}
}

func TestParseAt(t *testing.T) {
	old := time.Local
	time.Local = time.FixedZone("JST", 9*3600)
	t.Cleanup(func() { time.Local = old })
	now := time.Date(2026, 12, 27, 10, 0, 0, 0, time.Local)
	for v, want := range map[string]time.Time{
		"2026-12-28":           time.Date(2026, 12, 28, 0, 0, 0, 0, time.Local),
		"2026-12-27T02:00:00Z": time.Date(2026, 12, 27, 11, 0, 0, 0, time.Local),
		"3h":                   now.Add(3 * time.Hour),
		"2d":                   now.AddDate(0, 0, 2),
	} {
		if got, err := parseAt(v, now); err != nil || !got.Equal(want) {
			t.Errorf("%q: %v, %v; want %v", v, got, err, want)
		}
	}
	for v, want := range map[string]string{
		"2026-12-27":           "not after now", // the day has begun
		"2026-12-27T01:00:00Z": "not after now",
		"-1h":                  "not after now",
		"0d":                   "not after now",
		"soon":                 "give a time",
		"xd":                   "give a time",
		"999999d":              "give a time",
	} {
		if got, err := parseAt(v, now); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, %v; want %q", v, got, err, want)
		}
	}
}
