// Command cage is the harness and its parts. Installed as git-remote-cage
// (a symlink), it acts as the git remote helper.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/yagihash/cage/internal/cli"
)

func main() {
	// The first stop signal cancels the context: cage stops, and waits for
	// what it runs to end. The second stops that too, now
	// (ADR-20261201T173357Z-a7929535).
	ctx, cancel := context.WithCancel(context.Background())
	now := make(chan struct{})
	sigs := make(chan os.Signal, 2)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sigs
		cancel()
		<-sigs
		close(now)
	}()
	code := cli.Main(cli.WithStopNow(ctx, now), os.Args, cli.DefaultEnv())
	signal.Stop(sigs)
	cancel()
	os.Exit(code)
}
