package cli

import (
	"context"
	"slices"
	"strings"
	"testing"
)

func TestGHEvents(t *testing.T) {
	var calls [][]string
	env := Env{
		GH: func(_ context.Context, args ...string) ([]byte, error) {
			calls = append(calls, args)
			if args[2] == "create" {
				return []byte("sub_1\n"), nil
			}
			return nil, nil
		},
		GHStream: func(_ context.Context, line func(string), args ...string) error {
			calls = append(calls, args)
			line("{}")
			line("{}")
			return nil
		},
	}
	g := ghEvents{env: env}
	ctx := context.Background()
	id, err := g.Subscribe(ctx, "o/r", 7)
	if err != nil || id != "sub_1" {
		t.Fatalf("Subscribe = %q, %v", id, err)
	}
	if c := calls[0]; !slices.Contains(c, "https://github.com/o/r/pull/7") || !strings.Contains(strings.Join(c, " "), "head.changed.v1") {
		t.Errorf("create args = %v", c)
	}
	n := 0
	if err := g.Listen(ctx, id, func() { n++ }); err != nil || n != 2 {
		t.Fatalf("Listen: %d events, %v", n, err)
	}
	if c := calls[1]; !slices.Equal(c, []string{"event", "listen", "--subscription", "sub_1", "--follow"}) {
		t.Errorf("listen args = %v", c)
	}
	if err := g.Unsubscribe(ctx, id); err != nil || !slices.Equal(calls[2], []string{"event", "subscription", "delete", "sub_1"}) {
		t.Errorf("delete: %v %v", calls[2], err)
	}
}

func TestGHEventsBadID(t *testing.T) {
	g := ghEvents{env: Env{GH: func(context.Context, ...string) ([]byte, error) { return []byte("oops there\n"), nil }}}
	if _, err := g.Subscribe(context.Background(), "o/r", 1); err == nil {
		t.Fatal("an ID with spaces must be refused")
	}
}
