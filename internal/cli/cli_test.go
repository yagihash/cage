package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yagihash/cage/internal/config"
	"github.com/yagihash/cage/internal/testenv"
)

func testEnv(dir string) (Env, *bytes.Buffer, *bytes.Buffer) {
	var out, errb bytes.Buffer
	return Env{
		Stdin:  strings.NewReader(""),
		Stdout: &out,
		Stderr: &errb,
		Getwd:  func() (string, error) { return dir, nil },
		MachineUUID: func(context.Context) (string, error) {
			return "8A13C779-4D2F-5C65-A1EF-3D1A5E8A34B4", nil
		},
	}, &out, &errb
}

func TestUnknownCommand(t *testing.T) {
	env, _, errb := testEnv(t.TempDir())
	if code := Main(context.Background(), []string{"cage", "nope"}, env); code != 2 {
		t.Errorf("exit code = %d, want 2", code)
	}
	if !strings.Contains(errb.String(), `unknown command "nope"`) {
		t.Errorf("stderr = %q", errb.String())
	}
}

func TestNoCommandShowsUsage(t *testing.T) {
	env, _, errb := testEnv(t.TempDir())
	if code := Main(context.Background(), []string{"cage"}, env); code != 2 {
		t.Errorf("exit code = %d, want 2", code)
	}
	if !strings.Contains(errb.String(), "usage: cage") {
		t.Errorf("stderr = %q", errb.String())
	}
}

func TestNotImplemented(t *testing.T) {
	env, _, errb := testEnv(t.TempDir())
	if code := Main(context.Background(), []string{"cage", "setup"}, env); code != 1 {
		t.Errorf("exit code = %d, want 1", code)
	}
	if !strings.Contains(errb.String(), "not implemented yet") {
		t.Errorf("stderr = %q", errb.String())
	}
}

// TestEveryCommandHasHelp keeps a new command from coming without a summary
// or a --help that shows it.
func TestEveryCommandHasHelp(t *testing.T) {
	for name, cmd := range commands {
		if strings.TrimSpace(cmd.summary) == "" {
			t.Errorf("%s has no summary", name)
		}
		for _, flagName := range []string{"--help", "-h"} {
			env, out, errb := testEnv(t.TempDir())
			code := Main(context.Background(), []string{"cage", name, flagName}, env)
			if code != 0 || out.Len() != 0 {
				t.Errorf("cage %s %s: code %d, stdout %q, stderr %q", name, flagName, code, out.String(), errb.String())
			}
			first, _, _ := strings.Cut(errb.String(), "\n")
			if !strings.HasPrefix(first, "cage "+name) || !strings.HasSuffix(first, ": "+cmd.summary) {
				t.Errorf("cage %s %s: first line %q, want the summary %q", name, flagName, first, cmd.summary)
			}
		}
	}
}

func TestHelpShowsTheUsageAndFlags(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want []string
	}{
		{[]string{"proxy", "--help"}, []string{"usage: cage proxy", "\nflags:\n", "  -config"}},
		{[]string{"agent", "run", "--help"}, []string{"[-- claude arguments]", "  -config", "  -role", "  -dry-run"}},
		{[]string{"agent", "--help"}, []string{"usage: cage agent run", "  -role"}},
		{[]string{"key", "show", "--help"}, []string{"usage: cage key create|show", "  -blob"}},
		// The flag package decides what asks for help, not cage.
		{[]string{"key", "--h"}, []string{"cage key create|show: ", "  -blob"}},
		{[]string{"token", "--role", "dev", "--help"}, []string{"cage token id|mint: ", "  -role"}},
		{[]string{"token", "--help"}, []string{"[--repo-id N --owner-id N]", "  -issuer", "(required) (mint only)", "(default: https://<aud>/token) (mint only)"}},
		{[]string{"token", "id", "--help"}, []string{"  -issuer", "  -repo"}},
		{[]string{"jwks", "export", "--help"}, []string{"usage: cage jwks export", "  -issuer", "  -out"}},
		{[]string{"version", "--help"}, []string{"usage: cage version"}},
	} {
		env, out, errb := testEnv(t.TempDir())
		if code := Main(context.Background(), append([]string{"cage"}, tc.args...), env); code != 0 || out.Len() != 0 {
			t.Errorf("%v: code %d, stdout %q", tc.args, code, out.String())
		}
		for _, w := range tc.want {
			if !strings.Contains(errb.String(), w) {
				t.Errorf("%v: %q missing from %q", tc.args, w, errb.String())
			}
		}
	}
	for _, args := range [][]string{{"token", "id", "--help"}, {"token", "mint", "--help"}} {
		env, _, errb := testEnv(t.TempDir())
		Main(context.Background(), append([]string{"cage"}, args...), env)
		if strings.Contains(errb.String(), "mint only") || (args[1] == "id" && strings.Contains(errb.String(), "  -policy")) {
			t.Errorf("%v: %q", args, errb.String())
		}
	}
}

func TestCommandsRefuseArguments(t *testing.T) {
	for _, args := range [][]string{{"version", "foo"}, {"setup", "x"}} {
		env, out, errb := testEnv(t.TempDir())
		code := Main(context.Background(), append([]string{"cage"}, args...), env)
		if code != 1 || out.Len() != 0 || !strings.Contains(errb.String(), "unexpected arguments: "+args[1]) {
			t.Errorf("%v: code %d, stdout %q, stderr %q", args, code, out.String(), errb.String())
		}
	}
}

func TestFlagsWithoutASubcommandShowTheUsage(t *testing.T) {
	for _, args := range [][]string{{"agent", "--role", "dev"}, {"key", "--blob", "b"}, {"token", "--role", "dev"}, {"jwks", "--issuer", "https://example.com"}} {
		env, out, errb := testEnv(t.TempDir())
		code := Main(context.Background(), append([]string{"cage"}, args...), env)
		if code != 1 || out.Len() != 0 || !strings.Contains(errb.String(), "usage: cage "+args[0]) {
			t.Errorf("%v: code %d, stdout %q, stderr %q", args, code, out.String(), errb.String())
		}
	}
}

func TestRunsAsRemoteHelperByName(t *testing.T) {
	env, _, errb := testEnv(t.TempDir())
	// A URL that is not GitHub's shows the helper, not cage's usage, answered.
	code := Main(context.Background(), []string{"/opt/homebrew/bin/git-remote-cage", "origin", "https://example.com/o/r"}, env)
	if code != 2 || !strings.Contains(errb.String(), "git-remote-cage: \"https://example.com/o/r\" is not a GitHub repository URL") {
		t.Errorf("code = %d, stderr = %q", code, errb.String())
	}
}

func TestUp(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	base := t.TempDir()
	if err := os.WriteFile(filepath.Join(base, config.RootFile), []byte(testRoot), 0o644); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(base, "rivus")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, config.ProjectFile), []byte(testProject), 0o644); err != nil {
		t.Fatal(err)
	}
	writeTestPrompts(t, dir)

	ctx, cancel := context.WithCancel(context.Background())
	env, out, errb := testEnv(dir)
	done := make(chan int)
	go func() { done <- Main(ctx, []string{"cage", "up"}, env) }()
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("exit code = %d, stderr = %q", code, errb.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cage up did not stop after the context was cancelled")
	}
	for _, want := range []string{"project rivus (yagihash/rivus)", "the parts' configuration in", "cage: stopped"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("stdout = %q, want it to contain %q", out.String(), want)
		}
	}
	if _, err := os.Stat(filepath.Join(os.Getenv("XDG_DATA_HOME"), "cage", "projects", "rivus", "state")); err != nil {
		t.Errorf("runtime data directory was not created: %v", err)
	}
}

func TestProxy(t *testing.T) {
	testenv.NeedsPorts(t)
	dir := t.TempDir()
	cfg := filepath.Join(dir, "proxy.yaml")
	if err := os.WriteFile(cfg, []byte("listen: 127.0.0.1:0\nca_dir: ./ca\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	env, _, errb := testEnv(dir)
	done := make(chan int)
	// No --config: the default proxy.yaml is looked up in env's working directory.
	go func() { done <- Main(ctx, []string{"cage", "proxy"}, env) }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(dir, "ca", "ca.pem")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the CA was not created; stderr = %q", errb.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("exit code = %d, stderr = %q", code, errb.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("cage proxy did not stop")
	}
	if s := errb.String(); !strings.Contains(s, "listen=127.0.0.1:") || strings.Contains(s, "listen=127.0.0.1:0 ") {
		t.Errorf("stderr = %q, want the bound address", s)
	}
}

func TestProxyNeedsConfig(t *testing.T) {
	env, _, errb := testEnv(t.TempDir())
	if code := Main(context.Background(), []string{"cage", "proxy", "--config", filepath.Join(t.TempDir(), "none.yaml")}, env); code != 1 {
		t.Errorf("exit code = %d, want 1", code)
	}
	if !strings.Contains(errb.String(), "none.yaml") {
		t.Errorf("stderr = %q", errb.String())
	}
}

func TestUpOutsideAProject(t *testing.T) {
	env, _, errb := testEnv(t.TempDir())
	if code := Main(context.Background(), []string{"cage", "up"}, env); code != 1 {
		t.Errorf("exit code = %d, want 1", code)
	}
	if !strings.Contains(errb.String(), config.ProjectFile) {
		t.Errorf("stderr = %q", errb.String())
	}
}
