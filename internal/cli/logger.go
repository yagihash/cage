package cli

import (
	"bytes"
	"io"
	"log/slog"
	"regexp"
	"strings"
	"sync"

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

// lineLog is an io.Writer that logs each line written to it as one record
// of log, the line as the message: an agent's stderr, which is free text,
// read as cage's logs are. A line longer than maxLogLine is logged in
// parts; what is left without a newline is logged by Close.
type lineLog struct {
	mu  sync.Mutex
	log *slog.Logger
	buf []byte
}

const maxLogLine = 16 << 10

func newLineLog(log *slog.Logger) *lineLog { return &lineLog{log: log} }

func (l *lineLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.buf = append(l.buf, p...)
	// Walk the lines with an offset, and move what is left once.
	off := 0
	for {
		rest := l.buf[off:]
		i := bytes.IndexByte(rest, '\n')
		switch {
		case i >= 0 && i <= maxLogLine:
			l.emit(rest[:i])
			off += i + 1
		case len(rest) >= maxLogLine:
			// A line too long: cut it at its last space before the limit, so
			// that a credential, which has none, stays in one record and is
			// redacted there.
			cut := bytes.LastIndexAny(rest[:maxLogLine], " \t")
			if cut <= 0 {
				cut = maxLogLine
			}
			l.emit(rest[:cut])
			off += cut
		default:
			l.buf = append(l.buf[:0], rest...)
			return len(p), nil
		}
	}
}

func (l *lineLog) emit(line []byte) {
	l.log.Info(strings.TrimSuffix(string(line), "\r"))
}

// Close logs what is left of a last line without a newline.
func (l *lineLog) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.buf) > 0 {
		l.emit(l.buf)
		l.buf = nil
	}
	return nil
}
