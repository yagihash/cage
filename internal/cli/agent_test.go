package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yagihash/cage/internal/agent"
)

func agentFixture(t *testing.T, claude string) string {
	t.Helper()
	old := agent.TempRoot
	agent.TempRoot = t.TempDir()
	t.Cleanup(func() { agent.TempRoot = old })
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "work"), 0o755)
	os.WriteFile(filepath.Join(dir, "proxy.yaml"), []byte("ca_dir: ca\nroles:\n  dev: {listen: 127.0.0.1:18091}\n"), 0o600)
	os.WriteFile(filepath.Join(dir, "agent.yaml"), []byte("proxy: proxy.yaml\nworktree: work\nclaude: "+claude+"\n"), 0o600)
	return dir
}

func TestAgentRunDryRun(t *testing.T) {
	dir := agentFixture(t, "/nonexistent/claude")
	env, out, errb := testEnv(dir)
	if code := Main(context.Background(), []string{"cage", "agent", "run", "--role", "dev", "--dry-run", "--", "-p", "it's"}, env); code != 0 {
		t.Fatalf("code %d, stderr %q", code, errb.String())
	}
	got := out.String()
	for _, want := range []string{"env -i", "HTTPS_PROXY=http://127.0.0.1:18091", "/nonexistent/claude", "--strict-mcp-config", `'it'\''s'`, "settings: "} {
		if !strings.Contains(got, want) {
			t.Errorf("dry run lacks %q:\n%s", want, got)
		}
	}
	real, _ := filepath.EvalSymlinks(dir)
	if _, err := os.Stat(filepath.Join(real, "agent", "dev", "settings.json")); err != nil {
		t.Errorf("settings not written: %v", err)
	}
}

// The "--" that keeps a message from being read as an option of claude is
// passed on: cage takes only the first one for itself.
func TestAgentRunKeepsTheSecondDoubleDash(t *testing.T) {
	dir := agentFixture(t, "/nonexistent/claude")
	env, out, errb := testEnv(dir)
	if code := Main(context.Background(), []string{"cage", "agent", "run", "--role", "dev", "--dry-run", "--", "-p", "--", "--settings={}"}, env); code != 0 {
		t.Fatalf("code %d, stderr %q", code, errb.String())
	}
	if got := out.String(); !strings.Contains(got, "-p -- '--settings={}'") && !strings.Contains(got, "-p -- --settings={}") {
		t.Errorf("the message is not after \"--\":\n%s", got)
	}
}

// --model takes the place of the configuration file's model: claude is given
// one --model.
func TestAgentRunModel(t *testing.T) {
	dir := agentFixture(t, "/nonexistent/claude")
	f, err := os.OpenFile(filepath.Join(dir, "agent.yaml"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString("model: sonnet\n")
	f.Close()
	run := func(args ...string) (string, string, int) {
		env, out, errb := testEnv(dir)
		code := Main(context.Background(), append([]string{"cage", "agent", "run", "--role", "dev", "--dry-run"}, args...), env)
		return out.String(), errb.String(), code
	}
	for want, args := range map[string][]string{"sonnet": nil, "fable": {"--model", "fable"}} {
		if out, e, code := run(args...); code != 0 || strings.Count(out, "--model ") != 1 || !strings.Contains(out, "--model "+want) {
			t.Errorf("%q: want one --model %s: %d %q\n%s", args, want, code, e, out)
		}
	}
	if _, e, code := run("--model", "--settings={}"); code == 0 || !strings.Contains(e, "--model") {
		t.Errorf("an option as the model: %d %q", code, e)
	}
}

func TestAgentRunPassesTheExitCode(t *testing.T) {
	fake := filepath.Join(t.TempDir(), "claude")
	os.WriteFile(fake, []byte("#!/bin/sh\nexit 7\n"), 0o755)
	dir := agentFixture(t, fake)
	env, _, errb := testEnv(dir)
	if code := Main(context.Background(), []string{"cage", "agent", "run", "--role", "dev"}, env); code != 7 {
		t.Errorf("code %d, stderr %q", code, errb.String())
	}
	env, _, errb = testEnv(dir)
	if code := Main(context.Background(), []string{"cage", "agent", "run", "--role", "nope"}, env); code != 1 || !strings.Contains(errb.String(), "no role") {
		t.Errorf("unknown role: code %d, stderr %q", code, errb.String())
	}
}
