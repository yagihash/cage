package proxy

import (
	"bytes"
	"compress/gzip"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// limits remembers the rate limits the proxy has said are used up, so that
// it says each once: by role, host, resource and kind, until when it holds.
type limits struct {
	mu    sync.Mutex
	until map[string]time.Time
	now   func() time.Time // time.Now when nil
}

// limitPeek is how much of a refusal's body is read to find a secondary
// rate limit that GitHub says only in the body.
const limitPeek = 2048

// limitHold is how long a limit is taken to hold when GitHub does not say.
const limitHold = time.Minute

// noteRateLimit logs a warning when GitHub answers that a role's rate limit
// is used up: the agent only sees a 403 or a 429, and to the user its task
// just looks slow. It is said once a limit until it resets, however many
// requests GitHub refuses until then. Other hosts' answers are left alone.
func (s *Server) noteRateLimit(resp *http.Response) {
	if resp.StatusCode != http.StatusForbidden && resp.StatusCode != http.StatusTooManyRequests || resp.Request == nil {
		return
	}
	host := resp.Request.URL.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.TrimSuffix(host, ".")
	if !isGitHubHost(host) {
		return
	}
	h := resp.Header
	now := time.Now
	if s.limits.now != nil {
		now = s.limits.now
	}
	at := now()
	kind, until := "", time.Time{}
	switch {
	case h.Get("X-RateLimit-Remaining") == "0":
		kind, until = "rate limit", at.Add(limitHold)
		if sec, err := strconv.ParseInt(h.Get("X-RateLimit-Reset"), 10, 64); err == nil {
			until = time.Unix(sec, 0)
		}
	case h.Get("Retry-After") != "" || resp.StatusCode == http.StatusTooManyRequests || saysRateLimit(resp):
		kind, until = "secondary rate limit", at.Add(limitHold)
		ra := h.Get("Retry-After")
		if sec, err := strconv.Atoi(ra); err == nil {
			until = at.Add(time.Duration(sec) * time.Second)
		} else if t, err := http.ParseTime(ra); err == nil {
			until = t
		}
	default:
		return
	}
	role := RoleFrom(resp.Request.Context())
	resource := h.Get("X-RateLimit-Resource")
	key := strings.Join([]string{role, host, resource, kind}, "\x00")
	s.limits.mu.Lock()
	if prev, ok := s.limits.until[key]; ok && at.Before(prev) {
		s.limits.mu.Unlock()
		return
	}
	if s.limits.until == nil {
		s.limits.until = map[string]time.Time{}
	}
	s.limits.until[key] = until
	s.limits.mu.Unlock()
	args := []any{"role", role, "host", host, "status", resp.StatusCode}
	if resource != "" {
		args = append(args, "resource", resource)
	}
	if l := h.Get("X-RateLimit-Limit"); l != "" {
		args = append(args, "limit", l)
	}
	args = append(args, "until", until.Local().Format("2006-01-02 15:04:05"))
	s.log().Warn("GitHub's "+kind+" is used up: the agents' requests to it fail until then", args...)
}

// saysRateLimit reports whether the start of the body says it is a rate
// limit. What it reads is put back, so that the client gets the whole body.
func saysRateLimit(resp *http.Response) bool {
	if resp.Body == nil || resp.Body == http.NoBody {
		return false
	}
	head, err := io.ReadAll(io.LimitReader(resp.Body, limitPeek))
	resp.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(head), resp.Body), resp.Body}
	if err != nil {
		return false
	}
	// The body is as upstream sent it: gzip when the client asked for it,
	// as gh and git do. Its start is enough to read the start of the text
	// (the error of a stream cut short is expected).
	if strings.EqualFold(strings.TrimSpace(resp.Header.Get("Content-Encoding")), "gzip") {
		zr, err := gzip.NewReader(bytes.NewReader(head))
		if err != nil {
			return false
		}
		head, _ = io.ReadAll(io.LimitReader(zr, limitPeek))
	}
	return bytes.Contains(bytes.ToLower(head), []byte("rate limit"))
}
