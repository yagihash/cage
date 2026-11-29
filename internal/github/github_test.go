package github

import (
	"context"
	"net/http"

	"github.com/yagihash/cage/internal/gate"
)

const (
	repo = "o/r"
	head = "abc123"
)

func newClient(base string, hc *http.Client) *Client {
	return New(&gate.GitHub{Base: base, Token: func(context.Context, string) (string, error) { return "t", nil }, HTTPClient: hc})
}
