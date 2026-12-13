package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
)

// MaxIssueBody is what GitHub keeps of an issue's body: 65536 characters.
// A longer body is refused here, so that the caller shortens it and is not
// told only that GitHub said no.
const MaxIssueBody = 65536

// Issue is an issue cage keeps up to date.
type Issue struct {
	Number int
	URL    string
	// Pinned says the issue is pinned to the repository's issues page.
	Pinned bool
}

// PinError is a pin that failed: the issue is written, and only the pin is
// not. Whether a token may pin is GitHub's to say (and differs by the
// token), so the caller reports it and goes on.
type PinError struct{ Err error }

func (e *PinError) Error() string { return "the issue was written but not pinned: " + e.Err.Error() }
func (e *PinError) Unwrap() error { return e.Err }

// PublishIssue makes the body of repo's open issue titled title, which author opened,
// and returns it. With no such issue, it opens one. The issue is found by
// its title and its author together, so that another person's issue of the
// same title is never written over; an issue that was closed is not
// reopened, and a new one is opened (the closed one is the user's way to
// start again). The pin is tried on the issue each time, as the user may
// have unpinned it; its failure comes back as a *PinError, with the Issue.
func (g *Client) PublishIssue(ctx context.Context, repo, author, title, body string) (Issue, error) {
	if len([]rune(body)) > MaxIssueBody {
		return Issue{}, fmt.Errorf("the body is %d characters; GitHub keeps %d", len([]rune(body)), MaxIssueBody)
	}
	var found []struct {
		Number int    `json:"number"`
		Title  string `json:"title"`
		URL    string `json:"html_url"`
		Body   string `json:"body"`
		NodeID string `json:"node_id"`
		PR     any    `json:"pull_request"`
	}
	q := url.Values{"state": {"open"}, "creator": {author}, "per_page": {strconv.Itoa(pageMax)}}
	if err := g.Do(ctx, repo, http.MethodGet, "/repos/"+repo+"/issues?"+q.Encode(), nil, &found); err != nil {
		return Issue{}, err
	}
	var is Issue
	var node string
	var have string
	var ok bool
	for _, f := range found {
		if f.PR == nil && f.Title == title {
			is, node, have, ok = Issue{Number: f.Number, URL: f.URL}, f.NodeID, f.Body, true
			break
		}
	}
	switch {
	case !ok:
		var made struct {
			Number int    `json:"number"`
			URL    string `json:"html_url"`
			NodeID string `json:"node_id"`
		}
		if err := g.Do(ctx, repo, http.MethodPost, "/repos/"+repo+"/issues", map[string]string{"title": title, "body": body}, &made); err != nil {
			return Issue{}, err
		}
		is, node = Issue{Number: made.Number, URL: made.URL}, made.NodeID
	case have != body:
		if err := g.Do(ctx, repo, http.MethodPatch, "/repos/"+repo+"/issues/"+strconv.Itoa(is.Number), map[string]string{"body": body}, nil); err != nil {
			return is, err
		}
	}
	if err := g.pinIssue(ctx, repo, node); err != nil {
		return is, &PinError{err}
	}
	is.Pinned = true
	return is, nil
}

// pinIssue pins the issue with the node ID (only GraphQL can). One already
// pinned is left as it is.
func (g *Client) pinIssue(ctx context.Context, repo, node string) error {
	var out struct {
		Data struct {
			Node struct {
				Pinned bool `json:"isPinned"`
			} `json:"node"`
		} `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	const read = `query($id: ID!) { node(id: $id) { ... on Issue { isPinned } } }`
	if err := g.Do(ctx, repo, http.MethodPost, "/graphql", map[string]any{"query": read, "variables": map[string]string{"id": node}}, &out); err != nil {
		return err
	}
	if len(out.Errors) > 0 {
		return errors.New(out.Errors[0].Message)
	}
	if out.Data.Node.Pinned {
		return nil
	}
	const pin = `mutation($id: ID!) { pinIssue(input: {issueId: $id}) { issue { id } } }`
	out.Errors = nil
	if err := g.Do(ctx, repo, http.MethodPost, "/graphql", map[string]any{"query": pin, "variables": map[string]string{"id": node}}, &out); err != nil {
		return err
	}
	if len(out.Errors) > 0 {
		return errors.New(out.Errors[0].Message)
	}
	return nil
}
