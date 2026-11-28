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
	"strings"
	"time"
)

// apiBase is GitHub's REST API. A variable for tests only.
var apiBase = "https://api.github.com"

// errNotFastForward is GitHub refusing a branch update that is not a fast
// forward (without force).
var errNotFastForward = errors.New("non-fast-forward")

// api talks to GitHub's Git Data API for one repository. In cage's sandbox
// the request goes through cage's proxy, which puts in the role's token
// (ADR-025); the helper holds no token. Elsewhere GH_TOKEN is used.
type api struct {
	repo   string // owner/name
	client *http.Client
	token  string
}

func newAPI(repo string) *api {
	return &api{
		repo:   repo,
		client: &http.Client{Timeout: 2 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		token:  os.Getenv("GH_TOKEN"),
	}
}

func (a *api) do(ctx context.Context, method, path string, in, out any) (int, error) {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return 0, err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, apiBase+"/repos/"+a.repo+path, body)
	if err != nil {
		return 0, err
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
		return 0, fmt.Errorf("%s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return resp.StatusCode, err
	}
	if resp.StatusCode/100 != 2 {
		var e struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(b, &e)
		return resp.StatusCode, fmt.Errorf("%s %s: %s: %s", method, path, resp.Status, oneLine(e.Message))
	}
	if out != nil {
		if err := json.Unmarshal(b, out); err != nil {
			return resp.StatusCode, fmt.Errorf("%s %s: %w", method, path, err)
		}
	}
	return resp.StatusCode, nil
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

// treeEntry is an entry of a tree to create; a nil SHA removes the path.
type treeEntry struct {
	Path string  `json:"path"`
	Mode string  `json:"mode"`
	Type string  `json:"type"`
	SHA  *string `json:"sha"`
}

func (a *api) createTree(ctx context.Context, base string, entries []treeEntry) (string, error) {
	var out shaOnly
	_, err := a.do(ctx, http.MethodPost, "/git/trees", map[string]any{"base_tree": base, "tree": entries}, &out)
	return out.SHA, err
}

// createCommit makes a commit with no author or committer, so that GitHub
// makes it the App's and signs it (ADR-013).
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
