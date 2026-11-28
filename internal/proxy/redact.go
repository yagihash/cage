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
// Its value is replaced; an authorization scheme such as "Bearer" is kept.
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
			if isSecretHeader(canon) {
				vs[i] = redactCredential(v)
			} else {
				vs[i] = r.String(v)
			}
		}
		out[canon] = vs
	}
	return out
}

// redactCredential keeps an authorization scheme ("Bearer", "token", "Basic") and drops the rest.
func redactCredential(v string) string {
	if scheme, _, ok := strings.Cut(v, " "); ok && scheme != "" && !strings.ContainsAny(scheme, "=;") {
		return scheme + " " + redacted
	}
	return redacted
}

// Query redacts a raw query string.
func (r *Redactor) Query(raw string) string {
	if raw == "" {
		return ""
	}
	q, err := url.ParseQuery(raw)
	if err != nil {
		return r.String(raw)
	}
	for name, values := range q {
		for i, v := range values {
			if slices.Contains(secretParams, strings.ToLower(name)) {
				values[i] = redacted
			} else {
				values[i] = r.String(v)
			}
		}
	}
	return strings.ReplaceAll(q.Encode(), url.QueryEscape(redacted), redacted)
}
