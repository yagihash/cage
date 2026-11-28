package proxy

import (
	"regexp"
	"slices"
	"strings"
	"sync"
)

const redacted = "[REDACTED]"

// Well-known credential formats. The access log keeps no queries, headers
// or bodies (ADR-018); these are redacted from what it does keep that comes
// from a request, the path and the reason of a failure.
var secretPatterns = []*regexp.Regexp{
	regexp.MustCompile(`gh[pousr]_[A-Za-z0-9]{30,}`),                                 // GitHub tokens
	regexp.MustCompile(`github_pat_[A-Za-z0-9_]{20,}`),                               // GitHub fine-grained PATs
	regexp.MustCompile(`sk-ant-[A-Za-z0-9_-]{20,}`),                                  // Anthropic API keys
	regexp.MustCompile(`ya29\.[A-Za-z0-9_-]{20,}`),                                   // Google OAuth access tokens
	regexp.MustCompile(`AKIA[0-9A-Z]{16}`),                                           // AWS access key IDs
	regexp.MustCompile(`eyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]+`), // JWTs
}

// Redactor removes credentials from the strings the access log keeps.
// Besides the well-known formats, it removes exact values it is told about,
// such as the tokens the proxy injects.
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
