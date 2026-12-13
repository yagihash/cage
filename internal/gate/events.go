package gate

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// EventTypes are the kinds of change of a pull request that GitHub's event
// subscriptions (a preview) tell of, which are the ones a round reads.
var EventTypes = []string{
	"com.github.pull_request.review.submitted.v1",
	"com.github.pull_request.state.changed.v1",
	"com.github.pull_request.head.changed.v1",
	"com.github.pull_request.merge_conflict.v1",
	"com.github.pull_request.check_suite.status.changed.v1",
}

// Subscription is a subscription to the changes of one pull request. GitHub
// ends it at ExpiresAt (24 hours after it is made).
type Subscription struct {
	ID        string    `json:"id"`
	EventsURL string    `json:"events_url"`
	ExpiresAt time.Time `json:"expires_at"`
}

// Event is one change GitHub told of. It is only a sign that something
// changed: what changed is read from GitHub again, as it always is.
type Event struct {
	Type   string
	APIURL string
}

// SubscribeError is GitHub's refusal of a subscription (the account's limit
// on them, or the preview not being open to the token).
type SubscribeError struct {
	Status int
	Body   string
}

func (e *SubscribeError) Error() string {
	return fmt.Sprintf("event subscription refused: %d: %s", e.Status, e.Body)
}

const eventsAccept = "application/vnd.github.merge-info-preview+json, application/vnd.github.nebula-preview"

func (g *GitHub) eventRequest(ctx context.Context, repo, method, rawURL, accept string, body io.Reader) (*http.Request, error) {
	tok, err := g.Token(ctx, repo)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Accept", accept)
	req.Header.Set("User-Agent", "cage")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return req, nil
}

// eventClient sends a request without following a redirect (the token would
// go with it). timeout 0 is for the stream, which stays open.
func (g *GitHub) eventClient(timeout time.Duration) *http.Client {
	c := *http.DefaultClient
	if g.HTTPClient != nil {
		c = *g.HTTPClient
	}
	c.Timeout = timeout
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &c
}

// Subscribe subscribes to the changes of pull request n of repo. The same
// pull request gives the same subscription again.
func (g *GitHub) Subscribe(ctx context.Context, repo string, n int) (Subscription, error) {
	var s Subscription
	b, _ := json.Marshal(map[string]any{
		"resource_url": fmt.Sprintf("https://github.com/%s/pull/%d", repo, n),
		"event_types":  EventTypes,
	})
	req, err := g.eventRequest(ctx, repo, http.MethodPost, strings.TrimSuffix(g.Base, "/")+"/event-subscriptions", eventsAccept, strings.NewReader(string(b)))
	if err != nil {
		return s, err
	}
	resp, err := g.eventClient(30 * time.Second).Do(req)
	if err != nil {
		return s, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return s, err
	}
	if resp.StatusCode/100 != 2 {
		return s, &SubscribeError{Status: resp.StatusCode, Body: clip(strings.TrimSpace(string(body)), 200)}
	}
	if err := json.Unmarshal(body, &s); err != nil {
		return s, fmt.Errorf("event subscription: %w", err)
	}
	// The stream is read with the token: it must be on the API's own host.
	u, uerr := url.Parse(s.EventsURL)
	b2, berr := url.Parse(g.Base)
	if uerr != nil || berr != nil || u.Host == "" || u.Host != b2.Host {
		return s, errors.New("event subscription: the events URL is not on the API's host")
	}
	return s, nil
}

// Unsubscribe ends a subscription. One that is gone already is not an error.
func (g *GitHub) Unsubscribe(ctx context.Context, repo, id string) error {
	req, err := g.eventRequest(ctx, repo, http.MethodDelete, strings.TrimSuffix(g.Base, "/")+"/event-subscriptions/"+url.PathEscape(id), eventsAccept, nil)
	if err != nil {
		return err
	}
	resp, err := g.eventClient(30 * time.Second).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode/100 != 2 && resp.StatusCode != http.StatusNotFound {
		return fmt.Errorf("event unsubscribe: %s", resp.Status)
	}
	return nil
}

// Stream reads the server-sent events of a subscription and calls fn for
// each, until the stream ends (nil at a clean end, ctx's error when ctx is
// done) or fails.
func (g *GitHub) Stream(ctx context.Context, repo, eventsURL string, fn func(Event)) error {
	req, err := g.eventRequest(ctx, repo, http.MethodGet, eventsURL, "text/event-stream", nil)
	if err != nil {
		return err
	}
	resp, err := g.eventClient(0).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<10))
		return &SubscribeError{Status: resp.StatusCode, Body: clip(strings.TrimSpace(string(b)), 200)}
	}
	r := bufio.NewReader(io.LimitReader(resp.Body, 1<<40))
	var data []string
	flush := func() {
		if len(data) == 0 {
			return
		}
		var ce struct {
			Type string `json:"type"`
			Data struct {
				APIURL string `json:"api_url"`
			} `json:"data"`
		}
		// An event that cannot be read is still a sign that something changed.
		_ = json.Unmarshal([]byte(strings.Join(data, "\n")), &ce)
		data = nil
		fn(Event{Type: ce.Type, APIURL: ce.Data.APIURL})
	}
	for {
		line, err := r.ReadString('\n')
		line = strings.TrimRight(line, "\r\n")
		switch {
		case line == "":
			flush()
		case strings.HasPrefix(line, "data:"):
			data = append(data, strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
		}
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if errors.Is(err, io.EOF) {
				flush()
				return nil
			}
			return err
		}
	}
}
