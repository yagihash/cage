package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yagihash/cage/internal/quota"
)

// fakeProbeClaude is a claude that writes its arguments to args and a stream
// with a rate_limit_event, or fails.
func fakeProbeClaude(t *testing.T, body string) (exe, args string) {
	t.Helper()
	dir := t.TempDir()
	args = filepath.Join(dir, "args")
	exe = filepath.Join(dir, "claude")
	script := "#!/bin/sh\necho \"$@\" > " + args + "\necho \"$CLAUDE_CODE_DISABLE_AUTO_MEMORY $PWD\" >> " + args + "\n" + body + "\n"
	if err := os.WriteFile(exe, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return exe, args
}

// The probe asks for the least: no tools, the smallest model, no settings
// or session, no auto memory, from a directory of its own; its stream is
// what quota reads.
func TestTheProbeAsksForTheLeastAndKeepsItsStream(t *testing.T) {
	exe, args := fakeProbeClaude(t, `echo '{"type":"rate_limit_event","written_at":"2026-12-12T00:00:00Z","rate_limit_info":{"status":"allowed","resetsAt":1797224400,"rateLimitType":"seven_day","unifiedWindows":{"seven_day":{"utilization":0.05,"resetsAt":1797224400,"status":"allowed"}}}}'`)
	dir := t.TempDir()
	if err := runProbe(context.Background(), exe, dir, nil); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(args)
	for _, want := range []string{"-p", "--output-format stream-json", "--tools  ", "--model haiku", "--no-session-persistence", "--setting-sources", "--strict-mcp-config", "\n1 "} {
		if !strings.Contains(string(got), want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
	ws, err := quota.Reports(filepath.Join(dir, quota.ProbeFile))
	if err != nil || ws[quota.SevenDay].Utilization != 0.05 || !ws[quota.SevenDay].ResetsAt.Equal(time.Unix(1797224400, 0)) {
		t.Errorf("stream read as %+v, %v", ws, err)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, ".*")); len(left) != 0 {
		t.Errorf("left %v", left)
	}
}

// A probe that fails leaves what the last one wrote.
func TestAFailedProbeKeepsTheLastStream(t *testing.T) {
	exe, _ := fakeProbeClaude(t, "echo 'half'; exit 1")
	dir := t.TempDir()
	last := filepath.Join(dir, quota.ProbeFile)
	if err := os.WriteFile(last, []byte("last\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runProbe(context.Background(), exe, dir, nil); err == nil {
		t.Fatal("a failed claude is not an error")
	}
	if b, _ := os.ReadFile(last); string(b) != "last\n" {
		t.Errorf("the stream is %q", b)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, ".*")); len(left) != 0 {
		t.Errorf("left %v", left)
	}
}
