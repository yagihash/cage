package agent

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestResourcesCommand(t *testing.T) {
	for name, c := range map[string]struct {
		r    Resources
		goos string
		want []string
	}{
		"utility by default":    {Resources{}, "darwin", []string{taskpolicy, "-c", "utility", "claude", "-p"}},
		"background, throttled": {Resources{QoS: "background", IO: "throttle"}, "darwin", []string{taskpolicy, "-c", "background", "-d", "throttle", "claude", "-p"}},
		"off":                   {Resources{QoS: "off"}, "darwin", []string{"claude", "-p"}},
		"off, throttled":        {Resources{QoS: "off", IO: "throttle"}, "darwin", []string{taskpolicy, "-d", "throttle", "claude", "-p"}},
		"not on macOS":          {Resources{}, "linux", []string{"claude", "-p"}},
	} {
		t.Run(name, func(t *testing.T) {
			exe, args := c.r.command(c.goos, "claude", []string{"-p"})
			if got := append([]string{exe}, args...); !slices.Equal(got, c.want) {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
}

func TestResourcesCheck(t *testing.T) {
	for _, r := range []Resources{{}, {QoS: "utility"}, {QoS: "background"}, {QoS: "maintenance"}, {QoS: "off", IO: "throttle"}} {
		if err := r.Check(); err != nil {
			t.Errorf("%+v: %v", r, err)
		}
	}
	for _, r := range []Resources{{QoS: "user-interactive"}, {QoS: "Utility"}, {IO: "passive"}} {
		if err := r.Check(); err == nil {
			t.Errorf("%+v passed", r)
		}
	}
}

// The clamp reaches what the agent starts, and what that starts: ps shows
// the scheduling priority it gives (31 without a clamp, 20 under utility,
// 4 under background).
func TestRunClampsTheAgentAndItsChildren(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("taskpolicy is macOS's")
	}
	dir := t.TempDir()
	claude := filepath.Join(dir, "claude")
	out := filepath.Join(dir, "pri")
	script := "#!/bin/sh\n{ ps -o pri= -p $$; sh -c 'ps -o pri= -p $$'; } > " + out + "\n"
	if err := os.WriteFile(claude, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	base, err := exec.Command("sh", "-c", "ps -o pri= -p $$").Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		r    Resources
		want string
	}{{Resources{}, "20"}, {Resources{QoS: "background"}, "4"}, {Resources{QoS: "off"}, strings.TrimSpace(string(base))}} {
		l := Launch{Claude: claude, Env: []string{"PATH=/usr/bin:/bin"}, Worktree: dir, TmpDir: t.TempDir(), Resources: c.r}
		if code, err := Run(t.Context(), l, nil, os.Stdout, os.Stderr); err != nil || code != 0 {
			t.Fatalf("%+v: code %d, %v", c.r, code, err)
		}
		b, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Fields(string(b)); len(got) != 2 || got[0] != c.want || got[1] != c.want {
			t.Errorf("%+v: the agent and its child run at %q, want %s", c.r, got, c.want)
		}
	}
}

// A claude that is not there is named, not left to taskpolicy's message.
func TestRunNamesAMissingClaude(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "claud")
	l := Launch{Claude: missing, Worktree: t.TempDir(), TmpDir: t.TempDir()}
	if _, err := Run(t.Context(), l, nil, os.Stdout, os.Stderr); err == nil || !strings.Contains(err.Error(), missing) {
		t.Errorf("err %v, want one naming %s", err, missing)
	}
}
