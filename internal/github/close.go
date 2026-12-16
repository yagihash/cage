package github

import (
	"context"
	"net/http"
	"strconv"
)

// ClosePull closes pull request n of repo, then comments on it with
// comment (an empty one, none). Closed first: a close that fails leaves no
// comment behind, so trying again does not say it twice.
func (g *Client) ClosePull(ctx context.Context, repo string, n int, comment string) error {
	num := strconv.Itoa(n)
	if err := g.Do(ctx, repo, http.MethodPatch, "/repos/"+repo+"/pulls/"+num, map[string]string{"state": "closed"}, nil); err != nil {
		return err
	}
	if comment == "" {
		return nil
	}
	return g.Do(ctx, repo, http.MethodPost, "/repos/"+repo+"/issues/"+num+"/comments", map[string]string{"body": comment}, nil)
}
