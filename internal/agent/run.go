package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"github.com/yagihash/cage/internal/remotehelper"
)

// TempRoot is where agents' temp directories go. It must be short: Claude
// Code makes Unix sockets under CLAUDE_CODE_TMPDIR, and falls back to the
// shared /tmp/claude-<uid> when the path is too long for them.
var TempRoot = "/private/tmp" // a variable for tests

// NewTempDir makes a temp directory for one agent, readable by the user
// only.
func NewTempDir() (string, error) {
	return os.MkdirTemp(TempRoot, "cage.")
}

// Write writes the generated files of l, replacing what an earlier run
// left: the settings are made afresh every time.
func Write(l Launch) error {
	if l.DataDir != "" {
		// Someone else who could write there could swap agent/ for their own.
		if err := ensurePrivateDir(l.DataDir); err != nil {
			return fmt.Errorf("data_dir: %w", err)
		}
	}
	owner := filepath.Join(l.Dir, ownerFile)
	if b, err := os.ReadFile(owner); err == nil && string(b) != l.Owner {
		// Rewriting them would change a running agent's settings.
		return fmt.Errorf("%s holds the files of %s, not of %s: give each agent.yaml its own data_dir", l.Dir, b, l.Owner)
	}
	for _, d := range []string{filepath.Dir(l.Dir), l.Dir, filepath.Join(l.Dir, ghDir), filepath.Join(l.Dir, hooksDir), filepath.Join(l.Dir, binDir), filepath.Join(l.Dir, cacheDir), l.Cache} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
		// A directory itself, not a link to one: the sandbox lets the
		// agent write gh and its cache, and what it may write it may be
		// able to replace. A link there would be followed by the chmod
		// below, and the next sandbox would let the agent write where
		// the link leads.
		if fi, err := os.Lstat(d); err != nil {
			return err
		} else if !fi.IsDir() {
			return fmt.Errorf("%s is not a directory (%v): remove it", d, fi.Mode().Type())
		}
		if err := os.Chmod(d, 0o700); err != nil {
			return err
		}
	}
	for name, b := range map[string][]byte{settingsFile: l.Settings, gitConfigFile: l.GitConfig, ownerFile: []byte(l.Owner)} {
		if err := writeFile(filepath.Join(l.Dir, name), b, 0o600); err != nil {
			return err
		}
	}
	if err := writePlugin(l.Dir, l.Plugin); err != nil {
		return err
	}
	// Executable the moment it appears: a push in between would skip it.
	if err := writeFile(filepath.Join(l.Dir, hooksDir, "reference-transaction"), l.Hook, 0o700); err != nil {
		return err
	}
	if err := writeFile(filepath.Join(l.Dir, hooksDir, "pre-commit"), []byte(preCommitHook), 0o700); err != nil {
		return err
	}
	if err := replaceSymlink(l.Cage, filepath.Join(l.Dir, binDir, remotehelper.Name)); err != nil {
		return err
	}
	// cage itself, for cage task show and list, where the agent has them.
	link := filepath.Join(l.Dir, binDir, CageCommand)
	if l.TaskLookup {
		return replaceSymlink(l.Cage, link)
	}
	if err := os.Remove(link); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// CageCommand is the name of cage on the PATH of an agent with TaskLookup.
const CageCommand = "cage"

// ensurePrivateDir makes dir, or refuses it unless the user owns it and
// others can neither read nor write it (as layout.EnsurePrivateDir, which a
// part may not import).
func ensurePrivateDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	fi, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s is not a directory", dir)
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Getuid() {
		return fmt.Errorf("%s is owned by uid %d, not by you", dir, st.Uid)
	}
	if perm := fi.Mode().Perm(); perm&0o077 != 0 {
		return fmt.Errorf("%s has mode %v; it must be accessible only by its owner (chmod 700)", dir, perm)
	}
	return nil
}

// ownerFile names the agent.yaml the generated files belong to.
const ownerFile = "agent.yaml.path"

// replaceSymlink points link at target, replacing what is there at once.
func replaceSymlink(target, link string) error {
	tmp := link + ".new"
	os.Remove(tmp)
	if err := os.Symlink(target, tmp); err != nil {
		return err
	}
	return os.Rename(tmp, link)
}

func writeFile(path string, b []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// Executable finds l.Claude: as given when it is a path, else in the PATH
// of whoever runs cage (the agent's own PATH is fixed and may not have it).
func Executable(l Launch) (string, error) {
	if strings.ContainsRune(l.Claude, '/') {
		return l.Claude, nil
	}
	p, err := exec.LookPath(l.Claude)
	if err != nil {
		return "", fmt.Errorf("find %s: %w (set claude in agent.yaml)", l.Claude, err)
	}
	return p, nil
}

// Run starts the agent in the foreground with l.Env as its whole
// environment, waits for it, and removes its temp directory. The agent runs
// in its own process group. SIGTERM and SIGHUP are passed on to
// the group, and cage still waits and cleans up; when the agent has not
// ended KillAfter after that, the group gets SIGKILL, so nothing depends on
// cage being killed to stop the agent. When stdin is a terminal, the group
// is its foreground, the terminal sends Ctrl-C and Ctrl-\ to the agent
// itself, and cage ignores them. When it is not, the group is in the
// background and the terminal's signals reach only cage, so they are passed
// on too. It returns the agent's exit code, 128+n when signal n ended it.
func Run(_ context.Context, l Launch, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	defer RemoveAll(l.TmpDir)
	exe, err := Executable(l)
	if err != nil {
		return 0, err
	}
	// Not CommandContext: cancelling would SIGKILL the agent, and the
	// context ends on Ctrl-C.
	// Under the resources' policy, which all the agent starts inherits:
	// its builds and tests must not take the Mac from the user.
	// taskpolicy would start a missing claude and fail with a message that
	// does not name it.
	if _, err := os.Stat(exe); err != nil {
		return 0, fmt.Errorf("claude: %w", err)
	}
	name, args := l.Resources.Command(exe, l.Args)
	cmd := exec.Command(name, args...)
	cmd.Env = l.Env
	cmd.Dir = l.Worktree
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, stderr
	// Its own process group, so what the agent leaves can be
	// stopped. On a terminal the group takes the foreground: Ctrl-C and
	// the keyboard belong to the agent, as before.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// A leftover that keeps the agent's output open must not keep Wait from
	// returning: the group is stopped after it.
	cmd.WaitDelay = 5 * time.Second
	tty, onTTY := stdin.(*os.File)
	if onTTY {
		if pgid, ok := foreground(tty); ok && pgid == syscall.Getpgrp() {
			cmd.SysProcAttr.Foreground, cmd.SysProcAttr.Ctty = true, int(tty.Fd())
		} else {
			onTTY = false
		}
	}
	sig := make(chan os.Signal, 4)
	signal.Notify(sig, os.Interrupt, syscall.SIGQUIT, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(sig)
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	done := make(chan struct{})
	killAfter := KillAfter
	go func() {
		var kill <-chan time.Time
		for {
			select {
			case s := <-sig:
				switch {
				case s == syscall.SIGTERM || s == syscall.SIGHUP:
					_ = syscall.Kill(-cmd.Process.Pid, s.(syscall.Signal))
					if kill == nil {
						t := time.NewTimer(killAfter)
						defer t.Stop()
						kill = t.C
					}
				case !onTTY: // the terminal's Ctrl-C and Ctrl-\ went to cage only
					_ = syscall.Kill(-cmd.Process.Pid, s.(syscall.Signal))
				}
			case <-kill:
				_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
				kill = nil
			case <-done:
				return
			}
		}
	}()
	err = cmd.Wait()
	close(done)
	if errors.Is(err, exec.ErrWaitDelay) { // a leftover held the output; it is stopped below
		err = nil
	}
	stopGroup(cmd.Process.Pid)
	if onTTY {
		takeBack(tty)
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if ws, ok := exit.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			fmt.Fprintf(stderr, "cage: the agent was ended by %v\n", ws.Signal())
			return 128 + int(ws.Signal()), nil
		}
		return exit.ExitCode(), nil
	}
	return 0, err
}

// KillAfter is how long the agent may take to end after SIGTERM or SIGHUP
// was passed on before its group gets SIGKILL. It is shorter than the time
// cage review waits before killing cage agent run. A variable for
// tests.
var KillAfter = 30 * time.Second

// GroupGrace is how long what the agent left may take to end after SIGTERM
// before it gets SIGKILL. A variable for tests.
var GroupGrace = 2 * time.Second

// stopGroup stops what is left of the process group pgid after its leader
// ended: SIGTERM, then SIGKILL for what is still there after GroupGrace.
// What left the group (setpgid, setsid) is not reached.
func stopGroup(pgid int) {
	if syscall.Kill(-pgid, syscall.SIGTERM) != nil { // nothing left
		return
	}
	deadline := time.Now().Add(GroupGrace)
	for time.Now().Before(deadline) {
		if syscall.Kill(-pgid, 0) != nil {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	_ = syscall.Kill(-pgid, syscall.SIGKILL)
}

// foreground returns the foreground process group of the terminal f, and
// whether f is a terminal. cage is the foreground when it is cage's own
// group: from the background (cage agent run &) the group must not be
// taken from the shell's job.
func foreground(f *os.File) (int, bool) {
	var pgid int32
	_, _, e := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), syscall.TIOCGPGRP, uintptr(unsafe.Pointer(&pgid)))
	return int(pgid), e == 0
}

// takeBack makes cage's own group the foreground of the terminal f again.
// From the background that raises SIGTTOU, which is ignored for the call.
func takeBack(f *os.File) {
	wasIgnored := signal.Ignored(syscall.SIGTTOU)
	signal.Ignore(syscall.SIGTTOU)
	if !wasIgnored {
		defer signal.Reset(syscall.SIGTTOU)
	}
	pgid := int32(syscall.Getpgrp())
	syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), syscall.TIOCSPGRP, uintptr(unsafe.Pointer(&pgid)))
}
