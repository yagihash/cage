// Command cage is the harness and its parts. Installed as git-remote-cage
// (a symlink), it acts as the git remote helper.
package main

import (
	"context"
	"os"
	"os/signal"
	"sync"
	"syscall"

	"github.com/yagihash/cage/internal/cli"
)

func main() {
	// The first stop signal cancels the context: cage stops, and waits for
	// what it runs to end. The second stops that too, now; so does a
	// SIGHUP (the terminal went away: nobody is there to wait)
	// (ADR-20261201T173357Z-a7929535).
	ctx, cancel := context.WithCancel(context.Background())
	now := make(chan struct{})
	var once sync.Once
	sigs := make(chan os.Signal, 4)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	go func() {
		stopping := false
		for s := range sigs {
			if stopping || s == syscall.SIGHUP {
				once.Do(func() { close(now) })
			}
			stopping = true
			cancel()
		}
	}()
	code := cli.Main(cli.WithStopNow(ctx, now), os.Args, cli.DefaultEnv())
	signal.Stop(sigs)
	cancel()
	os.Exit(code)
}
