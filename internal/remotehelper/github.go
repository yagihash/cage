package remotehelper

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// apiBase is GitHub's REST API. A variable for tests only.
var apiBase = "https://api.github.com"

// errNotFastForward is GitHub refusing a branch update that is not a fast
// forward (without force).
var errNotFastForward = errors.New("non-fast-forward")

// api talks to GitHub's Git Data API for one repository. In cage's sandbox
// the request goes through cage's proxy, which puts in the role's token; the helper holds no token. Elsewhere GH_TOKEN is used.
type api struct {
	repo   string // owner/name
	client *http.Client
	token  string
	waited time.Duration // for the rate limit, in this push
	// again, when set, is called after a wait for the rate limit, before the
	// request is sent again: an error ends it.
	again func() error
}

func newAPI(repo string) *api {
	return &api{
		repo:   repo,
		client: &http.Client{Timeout: 2 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		token:  os.Getenv("GH_TOKEN"),
	}
}

// sleep waits for d, or until ctx ends. A variable for tests.
var sleep = func(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// maxRateWait bounds how long one push waits for GitHub's rate limit in
// all; past it, the push fails with when to try again.
const maxRateWait = 5 * time.Minute

// minRateWait is the shortest wait before a refused request is sent again:
// a clock ahead of GitHub's, or a reset about to come, would otherwise
// send it again at once. A variable for tests.
var minRateWait = 10 * time.Second

// encode is v as JSON with < > & as they are, which json.Marshal writes in
// six bytes each. What implements json.Marshaler has to use it too: the
// encoder around it does not undo the escape.
func encode(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	err := enc.Encode(v)
	return buf.Bytes(), err
}

// do sends one request. When GitHub refuses it for its rate limit (the
// request was not carried out), it waits as GitHub says and sends it
// again, longer each time, up to maxRateWait for the whole push: a push
// that fails would be tried again from the start, and spend more of the
// App's budget, which the other agents share.
func (a *api) do(ctx context.Context, method, path string, in, out any) (int, error) {
	var body []byte
	if in != nil {
		var err error
		if body, err = encode(in); err != nil {
			return 0, err
		}
	}
	var last time.Duration
	for retried := false; ; {
		code, wait, err := a.once(ctx, method, path, body, out)
		if code/100 == 5 && !retried && method == http.MethodPost && (path == "/git/blobs" || path == "/git/trees") {
			// A blob or a tree is the same whenever it is made: send it
			// once more, rather than fail the push and have it start over.
			retried = true
			if err := sleep(ctx, minRateWait); err != nil {
				return code, err
			}
			continue
		}
		if wait == 0 {
			return code, err
		}
		wait = max(wait, minRateWait, 2*last)
		if a.waited+wait > maxRateWait {
			return code, fmt.Errorf("%w; GitHub's rate limit is used up until %s: pushing again before then fails the same way", err, time.Now().Add(wait).Format("2006-01-02 15:04:05 MST"))
		}
		if err := sleep(ctx, wait); err != nil {
			return code, err
		}
		a.waited += wait
		last = wait
		if a.again != nil {
			if err := a.again(); err != nil {
				return code, err
			}
		}
	}
}

// once sends one request. A refusal for the rate limit comes back with how
// long to wait before sending it again.
func (a *api) once(ctx context.Context, method, path string, in []byte, out any) (int, time.Duration, error) {
	var body io.Reader
	if in != nil {
		body = bytes.NewReader(in)
	}
	req, err := http.NewRequestWithContext(ctx, method, apiBase+"/repos/"+a.repo+path, body)
	if err != nil {
		return 0, 0, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if a.token != "" {
		req.Header.Set("Authorization", "Bearer "+a.token)
	}
	resp, err := a.client.Do(req)
	if err != nil {
		return 0, 0, fmt.Errorf("%s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if err != nil {
			return resp.StatusCode, 0, err
		}
		var e struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(b, &e)
		return resp.StatusCode, rateWait(resp, e.Message), &apiError{code: resp.StatusCode, text: fmt.Sprintf("%s %s: %s: %s", method, path, resp.Status, oneLine(e.Message))}
	}
	if out != nil {
		// Decoded as it comes, with no bound: a new tree's answer lists
		// every entry at its root, which can be long.
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			return resp.StatusCode, 0, fmt.Errorf("%s %s: %w", method, path, err)
		}
	}
	return resp.StatusCode, 0, nil
}

// apiError is GitHub refusing a request.
type apiError struct {
	code int
	text string
}

func (e *apiError) Error() string { return e.text }

// rateWait is how long GitHub asks to wait when resp refuses a request for
// its rate limit, primary or secondary; 0 for any other refusal. GitHub
// says it with Retry-After (seconds or a date), or with the time the
// primary limit is reset; a limit that says neither is waited out for a
// minute, as GitHub's documentation asks. A 429 is always a rate limit.
func rateWait(resp *http.Response, message string) time.Duration {
	if resp.StatusCode != http.StatusForbidden && resp.StatusCode != http.StatusTooManyRequests {
		return 0
	}
	if ra := resp.Header.Get("Retry-After"); ra != "" {
		if s, err := strconv.Atoi(ra); err == nil && s >= 0 {
			return max(time.Duration(s)*time.Second, 1) // do raises it to minRateWait
		}
		if t, err := http.ParseTime(ra); err == nil {
			return max(time.Until(t), 1)
		}
	}
	if resp.Header.Get("X-Ratelimit-Remaining") == "0" {
		if r, err := strconv.ParseInt(resp.Header.Get("X-Ratelimit-Reset"), 10, 64); err == nil {
			return max(time.Until(time.Unix(r, 0))+time.Second, 1)
		}
	}
	if resp.StatusCode == http.StatusTooManyRequests || strings.Contains(strings.ToLower(message), "rate limit") {
		return time.Minute
	}
	return 0
}

type shaOnly struct {
	SHA string `json:"sha"`
}

func (a *api) createBlob(ctx context.Context, content []byte) (string, error) {
	var out shaOnly
	_, err := a.do(ctx, http.MethodPost, "/git/blobs", map[string]string{
		"content":  base64.StdEncoding.EncodeToString(content),
		"encoding": "base64",
	}, &out)
	return out.SHA, err
}

// treeEntry is an entry of a tree to create: a blob by its SHA, or by its
// Content, which GitHub writes as the blob; with neither, it removes the
// path.
type treeEntry struct {
	Path    string
	Mode    string
	Type    string
	SHA     *string
	Content *string
	want    *string // the SHA of Content's blob, as it is here
	size    int     // the length of Content in the request's JSON
}

// MarshalJSON writes sha or content: GitHub takes one of them, and a null
// sha removes the path.
func (e treeEntry) MarshalJSON() ([]byte, error) {
	m := map[string]any{"path": e.Path, "mode": e.Mode, "type": e.Type}
	if e.Content != nil {
		m["content"] = *e.Content
	} else {
		m["sha"] = e.SHA
	}
	return encode(m)
}

func (a *api) createTree(ctx context.Context, base string, entries []treeEntry) (string, error) {
	var out shaOnly
	_, err := a.do(ctx, http.MethodPost, "/git/trees", map[string]any{"base_tree": base, "tree": entries}, &out)
	return out.SHA, err
}

// createCommit makes a commit with no author or committer, so that GitHub
// makes it the App's and signs it.
func (a *api) createCommit(ctx context.Context, message, tree string, parents []string) (string, error) {
	var out shaOnly
	_, err := a.do(ctx, http.MethodPost, "/git/commits", map[string]any{"message": message, "tree": tree, "parents": parents}, &out)
	return out.SHA, err
}

func (a *api) createRef(ctx context.Context, ref, sha string) error {
	_, err := a.do(ctx, http.MethodPost, "/git/refs", map[string]string{"ref": ref, "sha": sha}, nil)
	return err
}

func (a *api) updateRef(ctx context.Context, ref, sha string, force bool) error {
	code, err := a.do(ctx, http.MethodPatch, "/git/"+escapeRef(ref), map[string]any{"sha": sha, "force": force}, nil)
	if code == http.StatusUnprocessableEntity && !force && err != nil && strings.Contains(strings.ToLower(err.Error()), "fast forward") {
		return errNotFastForward
	}
	return err
}

func (a *api) deleteRef(ctx context.Context, ref string) error {
	_, err := a.do(ctx, http.MethodDelete, "/git/"+escapeRef(ref), nil, nil)
	return err
}

// escapeRef escapes each part of refs/heads/a/b for a URL path.
func escapeRef(ref string) string {
	parts := strings.Split(ref, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return strings.Join(parts, "/")
}

func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 200 {
		s = s[:200] + "..."
	}
	return s
}
