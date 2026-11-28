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
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := cli.Main(ctx, os.Args, cli.DefaultEnv())
	stop()
	os.Exit(code)
}
