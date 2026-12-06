package cli

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/term"
	"golang.org/x/sys/unix"

	"github.com/yagihash/cage/internal/config"
	"github.com/yagihash/cage/internal/layout"
	"github.com/yagihash/cage/internal/tui"
)

// runWatch shows the project's screen beside a cage up, which may run
// elsewhere (the operator's): from the project's files only, writing
// nothing (ADR-076). Closing it does nothing to cage
// up.
func runWatch(ctx context.Context, env Env, args []string) error {
	if err := parseAll(newFlagSet(env, "watch", "cage watch", "usage: cage watch"), args); err != nil {
		return err
	}
	// Keys are read from stdin: a screen on stdout alone could not be left.
	if !terminal(env.Stdin) || !terminal(env.Stdout) {
		return errors.New("cage watch needs a terminal on its stdin and stdout")
	}
	dir, err := env.Getwd()
	if err != nil {
		return err
	}
	w, err := config.Load(dir)
	if err != nil {
		return err
	}
	l, err := layout.For(w.Project.Name)
	if err != nil {
		return err
	}
	ld := tui.NewLoader(l.State(), filepath.Join(l.Logs(), upLogName), upLogKeep)
	defer ld.Close()
	m := tui.NewModel(func(sel string) tui.Snapshot { return ld.Load(ctx, sel) }, time.Second, nil)
	_, err = tea.NewProgram(m, tea.WithContext(ctx), tea.WithInput(env.Stdin), tea.WithOutput(env.Stdout)).Run()
	if errors.Is(err, tea.ErrInterrupted) || ctx.Err() != nil && errors.Is(err, tea.ErrProgramKilled) {
		return nil // stopped by a signal, as asked
	}
	return err
}

// showScreen shows the screen on the terminal (in, tty) while cage up
// runs, and returns what takes it away; ended is told when the screen
// ends on its own, failing. It lives on while cage up stops, and
// shows that. Ctrl-C, which the screen reads as a key, stops cage up as
// the signal does (ADR-067, ADR-20261206T025531Z-ffc89eca): the first
// pauses the developers that run at the end of their current tool, and
// waits for them; the second stops them now.
func showScreen(in io.Reader, tty io.Writer, stateDir, upLog string, ended func(error)) func() {
	ld := tui.NewLoader(stateDir, upLog, upLogKeep)
	// Not cage up's context: the screen shows its stop. Canceled, it ends
	// the screen also before it has started, and the loads with it.
	ctx, cancel := context.WithCancel(context.Background())
	m := tui.NewModel(func(sel string) tui.Snapshot { return ld.Load(ctx, sel) }, time.Second, interruptSelf)
	// The signals are cage up's (main's); Bubble Tea's own would take the
	// screen away at the first.
	p := tea.NewProgram(m, tea.WithContext(ctx), tea.WithInput(in), tea.WithOutput(tty), tea.WithoutSignalHandler())
	done := make(chan struct{})
	go func() {
		defer close(done)
		if _, err := p.Run(); err != nil && ctx.Err() == nil {
			ended(err)
		}
	}()
	return func() {
		cancel()
		<-done
		ld.Close()
	}
}

// swapWriter writes to w, which set changes.
type swapWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (s *swapWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p)
}

func (s *swapWriter) set(w io.Writer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.w = w
}

// foregroundTerminal reports whether f is a terminal whose foreground is
// this process's group: not a job in the background.
func foregroundTerminal(f any) bool {
	file, ok := f.(*os.File)
	if !ok || !term.IsTerminal(file.Fd()) {
		return false
	}
	pg, err := unix.IoctlGetInt(int(file.Fd()), unix.TIOCGPGRP)
	return err == nil && pg == syscall.Getpgrp()
}

// interruptSelf sends this process SIGINT: Ctrl-C, read as a key.
func interruptSelf() { syscall.Kill(os.Getpid(), syscall.SIGINT) }

// terminal reports whether f is a terminal.
func terminal(f any) bool {
	file, ok := f.(*os.File)
	return ok && term.IsTerminal(file.Fd())
}
