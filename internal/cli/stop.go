package cli

import "context"

type stopNowKey struct{}

// WithStopNow gives ctx the channel that is closed at the second stop
// signal: what waited for its children at the first stops them now
// (ADR-20261201T173357Z-a7929535).
func WithStopNow(ctx context.Context, now <-chan struct{}) context.Context {
	return context.WithValue(ctx, stopNowKey{}, now)
}

// stopNow is ctx's channel of WithStopNow; nil (never closed) without one.
func stopNow(ctx context.Context) <-chan struct{} {
	now, _ := ctx.Value(stopNowKey{}).(<-chan struct{})
	return now
}
