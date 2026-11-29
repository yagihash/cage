package review

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/yagihash/cage/internal/gate"
)

var tagprHold = []Hold{{Branch: "tagpr-*", UntilLabel: "release"}}

func TestHeld(t *testing.T) {
	for name, c := range map[string]struct {
		ref    string
		labels []string
		want   bool
	}{
		"matches, no label":    {"tagpr-from-v1.2.3", nil, true},
		"matches, other label": {"tagpr-from-v1.2.3", []string{"bugfix"}, true},
		"matches, the label":   {"tagpr-from-v1.2.3", []string{"bugfix", "release"}, false},
		"another branch":       {"cage/task", nil, false},
		"a slash is not *":     {"tagpr-a/b", nil, false},
	} {
		if got := Held(gate.PullRequest{HeadRef: c.ref, Labels: c.labels}, tagprHold); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
	if Held(gate.PullRequest{HeadRef: "tagpr-x"}, nil) {
		t.Error("held with no hold")
	}
}

// A held pull request is not reviewed until it has the label; the setting
// is asked at every round, as parallel is.
func TestHeldPullRequestWaitsForItsLabel(t *testing.T) {
	g := newGate()
	close(g.release)
	f := readyPulls(2)
	f.pulls[1] = gate.PullRequest{HeadSHA: "h", CIOK: true, HeadRef: "tagpr-from-v1"}
	w := &Watcher{GitHub: f, Repositories: []string{"o/r"}, Reviewer: reviewer, Log: quiet(),
		Hold: func() []Hold { return tagprHold }, Launch: g.launch, Attempts: 1}
	w.Round(context.Background())
	if got := <-g.started; got != "o/r#2@h" {
		t.Fatalf("started %s, want the pull request not held", got)
	}
	select {
	case got := <-g.started:
		t.Fatalf("started %s while held", got)
	default:
	}
	f.pulls[1] = gate.PullRequest{HeadSHA: "h", CIOK: true, HeadRef: "tagpr-from-v1", Labels: []string{"release"}}
	w.Round(context.Background())
	if got := <-g.started; got != "o/r#1@h" {
		t.Errorf("started %s after the label, want #1", got)
	}
}

func TestHoldInTheConfig(t *testing.T) {
	p := filepath.Join(t.TempDir(), "review.yaml")
	good := "github: {repositories: [o/r], issuer: https://example.com/i}\nreviewer: r[bot]\nuser: u\nagent: a.yaml\nprompt: p.md\nlog_dir: logs\n"
	os.WriteFile(p, []byte(good+"hold:\n  - branch: \"tagpr-*\"\n    until_label: release\n"), 0o600)
	c, err := LoadConfig(p)
	if err != nil || len(c.Hold) != 1 || c.Hold[0] != tagprHold[0] {
		t.Errorf("hold %v, err %v", c.Hold, err)
	}
	for _, bad := range []string{"  - branch: \"[\"\n    until_label: x\n", "  - branch: \"a\"\n", "  - until_label: x\n"} {
		os.WriteFile(p, []byte(good+"hold:\n"+bad), 0o600)
		if _, err := LoadConfig(p); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}
