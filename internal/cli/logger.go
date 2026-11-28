package cli

import (
	"io"
	"log/slog"
	"regexp"

	"github.com/m-mizutani/masq"
)

// credentialPattern matches well-known credential formats. A log value that
// contains one is redacted whole: diagnostic logs need no secret to be useful.
// The access log, which must keep the rest of a body, redacts on its own.
var credentialPattern = regexp.MustCompile(`gh[pousr]_[A-Za-z0-9]{30,}|github_pat_[A-Za-z0-9_]{20,}|sk-ant-[A-Za-z0-9_-]{20,}|ya29\.[A-Za-z0-9_-]{20,}|AKIA[0-9A-Z]{16}|eyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.|-----BEGIN [A-Z ]*PRIVATE KEY-----|(?i)\b(bearer|token|basic)\s+[A-Za-z0-9._~+/=-]{16,}`)

// newLogger returns the diagnostic logger of cage: text on w, with masq
// redacting credentials (by format, and fields tagged `masq:"secret"`).
func newLogger(w io.Writer) *slog.Logger {
	return slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{
		ReplaceAttr: masq.New(
			masq.WithRegex(credentialPattern),
			masq.WithTag("secret"),
		),
	}))
}
