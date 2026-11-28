package proxy

import (
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
)

const redacted = "[REDACTED]"

// A header whose lowercased name contains one of these carries a credential
// (Authorization, Cookie, X-Api-Key, Dd-Api-Key, X-Amz-Security-Token, ...).
// Matching parts of names, not a list of names, errs on the side of redacting.
var secretHeaderWords = []string{"auth", "token", "secret", "key", "cookie", "session", "password", "signature", "credential"}

func isSecretHeader(name string) bool {
	name = strings.ToLower(name)
	for _, w := range secretHeaderWords {
		if strings.Contains(name, w) {
			return true
		}
	}
	return false
}

// Authorization schemes kept in front of a redacted credential, so the log
// still tells which kind of credential was sent.
var authSchemes = []string{"basic", "bearer", "digest", "token", "negotiate", "ntlm", "oauth", "aws4-hmac-sha256", "hoba", "mutual", "vapid"}

// Well-known credential formats, redacted wherever they appear in a body, a query or a header.
var secretPatterns = []*regexp.Regexp{
	regexp.MustCompile(`gh[pousr]_[A-Za-z0-9]{30,}`),                                 // GitHub tokens
	regexp.MustCompile(`github_pat_[A-Za-z0-9_]{20,}`),                               // GitHub fine-grained PATs
	regexp.MustCompile(`sk-ant-[A-Za-z0-9_-]{20,}`),                                  // Anthropic API keys
	regexp.MustCompile(`ya29\.[A-Za-z0-9_-]{20,}`),                                   // Google OAuth access tokens
	regexp.MustCompile(`AKIA[0-9A-Z]{16}`),                                           // AWS access key IDs
	regexp.MustCompile(`eyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]+`), // JWTs
	regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z ]*PRIVATE KEY-----`),
}

// The starts of those formats. When a body is cut at the size limit, a
// credential that runs into the cut no longer matches its full pattern; from
// such a start to the end of the cut text is redacted instead.
var secretStarts = regexp.MustCompile(`(gh[pousr]_|github_pat_|sk-ant-|ya29\.|AKIA|eyJ)[A-Za-z0-9._-]*$|-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*$`)

// Query parameters whose values are credentials.
var secretParams = []string{"access_token", "token", "api_key", "apikey", "key", "client_secret", "password", "sig", "signature"}

// Redactor removes credentials from what goes into the access log. Besides
// the well-known formats, it removes exact values it is told about, such as
// the tokens the proxy injects.
type Redactor struct {
	mu     sync.RWMutex
	values []string
}

// AddSecret makes r redact value wherever it appears. Short values are
// ignored: redacting them would blank out unrelated text.
func (r *Redactor) AddSecret(value string) {
	if len(value) < 8 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !slices.Contains(r.values, value) {
		r.values = append(r.values, value)
	}
}

// String redacts s.
func (r *Redactor) String(s string) string {
	if r != nil {
		r.mu.RLock()
		for _, v := range r.values {
			s = strings.ReplaceAll(s, v, redacted)
		}
		r.mu.RUnlock()
	}
	for _, p := range secretPatterns {
		s = p.ReplaceAllString(s, redacted)
	}
	return s
}

// Truncated redacts s, the start of a longer text cut at a size limit. On top
// of String, it redacts a credential that the cut left without its end, and
// a registered secret of which only a prefix made it in.
func (r *Redactor) Truncated(s string) string {
	s = r.String(s)
	s = secretStarts.ReplaceAllString(s, redacted)
	if r != nil {
		r.mu.RLock()
		defer r.mu.RUnlock()
		for _, v := range r.values {
			for n := min(len(v)-1, len(s)); n >= 4; n-- {
				if strings.HasSuffix(s, v[:n]) {
					s = s[:len(s)-n] + redacted
					break
				}
			}
		}
	}
	return s
}

// Header returns a redacted copy of h.
func (r *Redactor) Header(h http.Header) map[string][]string {
	if len(h) == 0 {
		return nil
	}
	out := make(map[string][]string, len(h))
	for name, values := range h {
		canon := http.CanonicalHeaderKey(name)
		vs := make([]string, len(values))
		for i, v := range values {
			switch {
			case canon == "Authorization" || canon == "Proxy-Authorization":
				vs[i] = redactAuthorization(v)
			case isSecretHeader(canon):
				vs[i] = redacted
			default:
				vs[i] = r.String(v)
			}
		}
		out[canon] = vs
	}
	return out
}

// redactAuthorization keeps a known authorization scheme ("Bearer", "Basic", ...) and drops the rest.
func redactAuthorization(v string) string {
	if scheme, _, ok := strings.Cut(strings.TrimSpace(v), " "); ok && slices.Contains(authSchemes, strings.ToLower(scheme)) {
		return scheme + " " + redacted
	}
	return redacted
}

// Query redacts a raw query string. It splits the query itself rather than
// with url.ParseQuery, so that a malformed part cannot make it give up on
// redacting secret parameters, and it keeps the encoding of the rest as sent.
func (r *Redactor) Query(raw string) string {
	if raw == "" {
		return ""
	}
	parts := strings.Split(raw, "&")
	for i, part := range parts {
		name, value, hasValue := strings.Cut(part, "=")
		key := name
		if unescaped, err := url.QueryUnescape(name); err == nil {
			key = unescaped
		}
		switch {
		case slices.Contains(secretParams, strings.ToLower(key)):
			parts[i] = name + "=" + redacted
		case hasValue:
			parts[i] = r.String(name) + "=" + r.String(value)
		default:
			parts[i] = r.String(part)
		}
	}
	return strings.Join(parts, "&")
}
