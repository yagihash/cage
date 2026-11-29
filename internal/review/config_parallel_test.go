package review

import (
	"os"
	"path/filepath"
	"testing"
)

// ADR-036 decision 1: parallel is a setting; 1 when it is not given.
func TestParallelInTheConfig(t *testing.T) {
	p := filepath.Join(t.TempDir(), "review.yaml")
	good := "github: {repositories: [o/r], issuer: https://example.com/i}\nreviewer: r[bot]\nuser: u\nagent: a.yaml\nprompt: p.md\nlog_dir: logs\n"
	for body, want := range map[string]int{good: 1, good + "parallel: 0\n": 1, good + "parallel: 3\n": 3} {
		os.WriteFile(p, []byte(body), 0o600)
		c, err := LoadConfig(p)
		if err != nil || c.Parallel != want {
			t.Errorf("%q: parallel %d, err %v, want %d", body[len(good):], c.Parallel, err, want)
		}
	}
	os.WriteFile(p, []byte(good+"parallel: -1\n"), 0o600)
	if _, err := LoadConfig(p); err == nil {
		t.Error("a negative parallel was taken")
	}
}
