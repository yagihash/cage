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
	if err := os.WriteFile(filepath.Join(base, config.RootFile), []byte("version: 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(base, "rivus")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, config.ProjectFile), []byte("name: rivus\nrepositories: [yagihash/rivus]\n"), 0o644); err != nil {
		t.Fatal(err)
	}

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
	for _, want := range []string{"project rivus (yagihash/rivus)", "cage: stopped"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("stdout = %q, want it to contain %q", out.String(), want)
		}
	}
	if _, err := os.Stat(filepath.Join(os.Getenv("XDG_DATA_HOME"), "cage", "projects", "rivus", "state")); err != nil {
		t.Errorf("runtime data directory was not created: %v", err)
	}
}

func TestProxy(t *testing.T) {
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
