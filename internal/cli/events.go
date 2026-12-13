package cli

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
)

// eventTypes are the changes of a pull request that a round reads.
var eventTypes = []string{
	"com.github.pull_request.review.submitted.v1",
	"com.github.pull_request.state.changed.v1",
	"com.github.pull_request.head.changed.v1",
	"com.github.pull_request.merge_conflict.v1",
	"com.github.pull_request.check_suite.status.changed.v1",
}

// ghEvents is dispatch.EventSource with gh's event commands: GitHub opens
// its event subscriptions (a preview) to the GitHub CLI's own requests only,
// and the user's gh login is what makes them. It runs in dispatch, outside
// the sandbox: no agent gets the token. gh reconnects a stream that breaks by
// itself.
type ghEvents struct{ env Env }

func (g ghEvents) Subscribe(ctx context.Context, repo string, n int) (string, error) {
	out, err := g.env.gh(ctx, "event", "subscription", "create",
		"--resource", fmt.Sprintf("https://github.com/%s/pull/%d", repo, n),
		"--event", strings.Join(eventTypes, ","))
	if err != nil {
		return "", err
	}
	id := strings.TrimSpace(string(out))
	if id == "" || strings.ContainsAny(id, " \t\r\n") {
		return "", errors.New("gh event subscription create did not print an ID")
	}
	return id, nil
}

func (g ghEvents) Listen(ctx context.Context, id string, fn func()) error {
	args := []string{"event", "listen", "--subscription", id, "--follow"}
	if g.env.GHStream != nil {
		return g.env.GHStream(ctx, func(string) { fn() }, args...)
	}
	cmd := ghCommand(ctx, args...)
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	var errb limitedBuffer
	errb.max = 4 << 10
	cmd.Stderr = &errb
	// When ctx is done the child gets an interrupt, then is killed.
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Start(); err != nil {
		return err
	}
	sc := bufio.NewScanner(out)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() { // one CloudEvent a line: only that one came is used
		if len(bytes.TrimSpace(sc.Bytes())) > 0 {
			fn()
		}
	}
	if err := sc.Err(); err != nil {
		// Nothing reads the pipe any more: gh would block on it.
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return fmt.Errorf("gh event listen: %w", err)
	}
	err = cmd.Wait()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		if msg := strings.TrimSpace(errb.String()); msg != "" {
			return fmt.Errorf("gh event listen: %s", printable(msg))
		}
		return err
	}
	return nil
}

func (g ghEvents) Unsubscribe(ctx context.Context, id string) error {
	_, err := g.env.gh(ctx, "event", "subscription", "delete", id)
	return err
}
