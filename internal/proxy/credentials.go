package proxy

import (
	"context"
	"encoding/base64"
	"errors"
	"net"
	"net/http"
	"path"
	"strings"
)

// TokenFunc returns a GitHub App token for role on repository (owner/name,
// as listed in GitHub.Repositories). The proxy never shows it to anyone:
// it goes into the request upstream and nowhere else.
type TokenFunc func(ctx context.Context, role, repository string) (string, error)

// GitHub puts tokens into the requests of agents with a role. Agents get only dummy credentials; whatever they send is
// replaced, or removed where no token applies.
type GitHub struct {
	// Repositories are the project's repositories, as owner/name. Tokens go
	// only to these; the first is used for requests that name no repository
	// (GraphQL, /user, /search ...).
	Repositories []string
	// Token gets the token for a role and a repository.
	Token TokenFunc
	// Refused, when set, is told that GitHub answered 401 to a request
	// that carried token, the one Token gave for role and repository: it
	// is dead (expired or revoked), and must not be given again.
	Refused func(role, repository, token string)
}

// sentToken is the token addCredentials put into a request, kept in the
// request's context for the answer (noteRefusedToken).
type sentToken struct{ role, repository, token string }

func withSentToken(ctx context.Context) context.Context {
	return context.WithValue(ctx, sentTokenKey, &sentToken{})
}

// noteRefusedToken tells Refused of an answer of 401 to a request that
// carried one of cage's tokens.
func (g *GitHub) noteRefusedToken(resp *http.Response) {
	if g == nil || g.Refused == nil || resp.StatusCode != http.StatusUnauthorized || resp.Request == nil {
		return
	}
	if sent, _ := resp.Request.Context().Value(sentTokenKey).(*sentToken); sent != nil && sent.token != "" {
		g.Refused(sent.role, sent.repository, sent.token)
	}
}

var (
	// errNoToken is a failure to get a token; the request is not relayed.
	errNoToken = errors.New("no token")
)

// isGitHubHost reports whether host (lowercase, from a normalized target)
// is one that tokens go to.
func isGitHubHost(host string) bool {
	switch host {
	case "api.github.com", "uploads.github.com", "github.com":
		return true
	}
	return false
}

// refusal is why a request of role in a tunnel to target must not go
// upstream with its token, or "":
//
//   - TRACE: a server that answers it as RFC 9110 9.3.8 says sends the
//     request back, the token with it, to the agent;
//   - /installation/token, which revokes the token the request carries: the
//     one every agent of the role has. It is refused with any method, as
//     GitHub may read the method from a header, and however the path is
//     spelled, as GitHub may clean it.
func (g *GitHub) refusal(r *http.Request, target, role string) string {
	host, port, err := net.SplitHostPort(target)
	if g == nil || role == "" || err != nil || port != "443" || !isGitHubHost(host) {
		return ""
	}
	if r.Method == http.MethodTrace {
		return "TRACE would send the token back"
	}
	if host != "github.com" && strings.EqualFold(path.Clean(r.URL.Path), "/installation/token") {
		return "it would revoke the role's token"
	}
	return ""
}

// addCredentials sets the Authorization header of r, a request decrypted in
// a tunnel to target (host:port, so always https), for role. It changes
// nothing for a listener without a role or when there is no GitHub, and
// for hosts other than GitHub's. For GitHub's hosts it removes what the
// agent sent and puts in a token when the request is for one of the
// project's repositories.
func (g *GitHub) addCredentials(r *http.Request, target, role string) error {
	if g == nil || role == "" {
		return nil
	}
	// target is the one string that decides both where the request goes
	// (the reverse proxy dials it and writes the Host header from it) and
	// whether it gets a token. Nothing the agent writes inside the tunnel
	// (Host, an absolute URL, the path) changes either; the tunnel handler
	// has already refused a Host that names another host.
	host, port, err := net.SplitHostPort(target)
	if err != nil {
		return nil
	}
	// Tokens go only to GitHub's hosts written exactly: "api.github.com."
	// and port 0443 reach GitHub too, but get none (one spelling, so that no
	// check can read it differently). Such requests still lose the agent's
	// own credentials.
	if port != "443" || !isGitHubHost(host) {
		if isGitHubHost(strings.TrimSuffix(host, ".")) {
			r.Header.Del("Authorization")
		}
		return nil
	}
	var repo string
	var basic bool
	// The agent's own (dummy) credentials never go to GitHub.
	r.Header.Del("Authorization")
	// The path as it goes upstream, escapes and all: a repository name
	// that only looks right once decoded is none of the project's. Other
	// tricks in the path can at most pick another of the project's tokens,
	// and each token works only on its own repository.
	path := r.URL.EscapedPath()
	switch host {
	case "api.github.com", "uploads.github.com":
		name, named := apiRepository(path)
		if named {
			repo = g.known(name)
		} else if len(g.Repositories) > 0 {
			repo = g.Repositories[0]
		}
	case "github.com":
		// git over HTTPS only; github.com's pages get nothing.
		name, isGit := gitRepository(path)
		if !isGit {
			return nil
		}
		repo, basic = g.known(name), true
	}
	if repo == "" {
		return nil // not one of the project's: relayed without credentials
	}
	tok, err := g.Token(r.Context(), role, repo)
	if err != nil {
		return errors.Join(errNoToken, err)
	}
	if sent, _ := r.Context().Value(sentTokenKey).(*sentToken); sent != nil {
		*sent = sentToken{role, repo, tok}
	}
	if basic {
		r.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte("x-access-token:"+tok)))
	} else {
		r.Header.Set("Authorization", "Bearer "+tok)
	}
	return nil
}

// known returns the project's repository with this name (GitHub's names
// ignore case), or "".
func (g *GitHub) known(name string) string {
	if name == "" {
		return ""
	}
	for _, r := range g.Repositories {
		if strings.EqualFold(r, name) {
			return r
		}
	}
	return ""
}

// apiRepository returns owner/name from a REST path /repos/{owner}/{repo}/...,
// and whether the path is under /repos/ at all: such a path whose owner or
// name is not well formed names a repository, but none of the project's.
func apiRepository(path string) (string, bool) {
	rest, ok := strings.CutPrefix(path, "/repos/")
	if !ok {
		return "", false
	}
	parts := strings.SplitN(rest, "/", 3)
	if len(parts) < 2 || !validSegment(parts[0]) || !validSegment(parts[1]) {
		return "", true
	}
	return parts[0] + "/" + parts[1], true
}

// gitRepository returns owner/name from a git smart HTTP path on github.com
// (/{owner}/{repo}[.git]/info/refs, git-upload-pack, git-receive-pack, and
// info/lfs), and whether the path is git's at all.
func gitRepository(path string) (string, bool) {
	parts := strings.SplitN(strings.TrimPrefix(path, "/"), "/", 3)
	if len(parts) < 3 {
		return "", false
	}
	switch {
	case parts[2] == "info/refs", parts[2] == "git-upload-pack", parts[2] == "git-receive-pack", strings.HasPrefix(parts[2], "info/lfs/"):
	default:
		return "", false
	}
	name := strings.TrimSuffix(parts[1], ".git")
	if !validSegment(parts[0]) || !validSegment(name) {
		return "", true
	}
	return parts[0] + "/" + name, true
}

// validSegment is an owner or a repository name in the characters GitHub
// allows; anything else names no repository of the project.
func validSegment(s string) bool {
	if s == "" || s == "." || s == ".." {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.') {
			return false
		}
	}
	return true
}
