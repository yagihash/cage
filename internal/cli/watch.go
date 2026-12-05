package cli

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/term"

	"github.com/yagihash/cage/internal/config"
	"github.com/yagihash/cage/internal/layout"
	"github.com/yagihash/cage/internal/tui"
)

// runWatch shows the project's screen beside a cage up, which may run
// elsewhere (the operator's): from the project's files only, writing
// nothing (ADR-20261205T051926Z-05a1ad1b). Closing it does nothing to cage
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
// runs, and returns what takes it away; its own failure is logged to log. It lives on while cage up stops, and
// shows that. Ctrl-C, which the screen reads as a key, stops cage up as
// the signal does (ADR-067): the first waits for the developers that run,
// the second stops them now.
func showScreen(in io.Reader, tty, log io.Writer, stateDir, upLog string) func() {
	ld := tui.NewLoader(stateDir, upLog, upLogKeep)
	ctx := context.Background() // not cage up's: the screen shows its stop
	m := tui.NewModel(func(sel string) tui.Snapshot { return ld.Load(ctx, sel) }, time.Second, interruptSelf)
	// The signals are cage up's (main's); Bubble Tea's own would take the
	// screen away at the first.
	p := tea.NewProgram(m, tea.WithInput(in), tea.WithOutput(tty), tea.WithoutSignalHandler())
	done := make(chan struct{})
	go func() {
		defer close(done)
		if _, err := p.Run(); err != nil {
			newLogger(log).Warn("the screen ended", "component", "up", "err", err)
		}
	}()
	return func() {
		p.Quit()
		<-done
		ld.Close()
	}
}

// interruptSelf sends this process SIGINT: Ctrl-C, read as a key.
func interruptSelf() { syscall.Kill(os.Getpid(), syscall.SIGINT) }

// terminal reports whether f is a terminal.
func terminal(f any) bool {
	file, ok := f.(*os.File)
	return ok && term.IsTerminal(file.Fd())
}
