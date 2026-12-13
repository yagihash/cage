package cli

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/yagihash/cage/internal/agent"
	"github.com/yagihash/cage/internal/quota"
)

// probeTimeout bounds one probe: it asks for one short answer.
const probeTimeout = 2 * time.Minute

// usageProbe runs claude once, with the least it can be given, and keeps
// its stream as quota.ProbeFile in dir: its rate_limit_event says how the Claude
// account's windows stand now, which no developer says while the agents are
// held (dispatch.KindUsageProbe).
//
// It runs the claude of the developer's agent.yaml with the developer's
// login (the real HOME) and the settings that keep it from reading more
// than cage gives it, but not in the sandbox, nor through the proxy. The
// sandbox and the proxy bound what an agent does with tools and the
// network; the probe has no tools (--tools ""), reads no project, no
// settings and no MCP server, is given a fixed input, and does not write
// its session. Its one request goes to Anthropic, as the proxy would
// forward it, and the proxy would only have to be up, and have a role for
// it, for a check that has nothing to confine. The model is the smallest:
// the windows are the account's, and say the same whatever model asks.
func usageProbe(agentYAML string) func(context.Context, string) error {
	return func(ctx context.Context, dir string) error {
		c, err := agent.LoadConfig(agentYAML)
		if err != nil {
			return err
		}
		claude := c.Claude
		if claude == "" {
			claude = "claude"
		}
		exe, err := agent.Executable(agent.Launch{Claude: claude})
		if err != nil {
			return err
		}
		return runProbe(ctx, exe, dir, c.Path)
	}
}

// runProbe runs the claude at exe as the probe, and renames its stream to
// quota.ProbeFile in dir only when it ended well and said something: a probe that
// failed leaves what the last one wrote.
func runProbe(ctx context.Context, exe, dir string, path []string) error {
	work, err := os.MkdirTemp("", "cage-usage-probe-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	// Not named *.jsonl until it is whole: a round reads what matches.
	out, err := os.CreateTemp(dir, "."+quota.ProbeFile+".*")
	if err != nil {
		return err
	}
	defer os.Remove(out.Name())
	defer out.Close()

	u, err := user.Current()
	if err != nil {
		return err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	env := []string{
		"HOME=" + home, "USER=" + u.Username, "LOGNAME=" + u.Username,
		"PATH=" + strings.Join(append(slices.Clone(path), filepath.SplitList(os.Getenv("PATH"))...), ":"),
		"CLAUDE_CODE_TMPDIR=" + work,
		// As the agents': no auto memory, from the settings and the env.
		"CLAUDE_CODE_DISABLE_AUTO_MEMORY=1",
	}
	for _, k := range []string{"TERM", "LANG", "COLORTERM"} {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe,
		"-p", ".", "--output-format", "stream-json", "--verbose",
		"--tools", "", "--model", "haiku", "--no-session-persistence",
		"--settings", `{"autoMemoryEnabled":false}`, "--setting-sources", "", "--strict-mcp-config")
	cmd.Dir = work
	cmd.Env = env
	cmd.Stdout = out
	// The end of what it said of itself, for the log of a failure.
	var stderr tailBuffer
	cmd.Stderr = &stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	cmd.WaitDelay = 5 * time.Second
	err = cmd.Run()
	if cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	if err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return fmt.Errorf("claude: %w: %s", err, msg)
		}
		return fmt.Errorf("claude: %w", err)
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Rename(out.Name(), filepath.Join(dir, quota.ProbeFile))
}

// tailBuffer keeps the last 2 KiB written to it.
type tailBuffer struct{ b []byte }

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.b = append(t.b, p...)
	if len(t.b) > 2048 {
		t.b = t.b[len(t.b)-2048:]
	}
	return len(p), nil
}

func (t *tailBuffer) String() string { return string(t.b) }
