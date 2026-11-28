package proxy

import (
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"
	"unicode/utf8"
)

// DefaultMaxBodyBytes is how much of each request and response body is
// logged when the config does not say.
const DefaultMaxBodyBytes = 64 << 10

// Outcomes of an access log entry.
const (
	OutcomeOK      = "ok"      // relayed, whatever status upstream answered
	OutcomeRefused = "refused" // the proxy refused it
	OutcomeError   = "error"   // the proxy could not relay it
)

// Entry is one line of the access log (ADR-018).
type Entry struct {
	Time       time.Time `json:"ts"`
	ID         string    `json:"id"`
	Tunnel     string    `json:"tunnel,omitempty"`
	Kind       string    `json:"kind"` // "request", or "tunnel" for a CONNECT tunnel refused before any request
	Scheme     string    `json:"scheme,omitempty"`
	Host       string    `json:"host"`
	Method     string    `json:"method,omitempty"`
	Path       string    `json:"path,omitempty"`
	Query      string    `json:"query,omitempty"`
	Status     int       `json:"status,omitempty"`
	DurationMS int64     `json:"duration_ms"`
	Outcome    string    `json:"outcome"`
	Reason     string    `json:"reason,omitempty"`
	Request    *Message  `json:"request,omitempty"`
	Response   *Message  `json:"response,omitempty"`
}

// Message is the logged part of a request or a response.
type Message struct {
	Headers map[string][]string `json:"headers,omitempty"`
	// Body is at most max_body_bytes of the body: as text when it is UTF-8,
	// otherwise base64 with BodyEncoding "base64".
	Body         string `json:"body,omitempty"`
	BodyEncoding string `json:"body_encoding,omitempty"`
	// ContentEncoding is set when the body was compressed on the wire:
	// "gzip" bodies are logged decompressed, others as they were sent.
	ContentEncoding string `json:"content_encoding,omitempty"`
	BodyBytes       int64  `json:"body_bytes"`
	BodyTruncated   bool   `json:"body_truncated,omitempty"`
}

// AccessLog appends entries to a JSON Lines file, one entry per line.
// A nil *AccessLog logs nothing.
type AccessLog struct {
	Redactor     *Redactor
	maxBodyBytes int

	mu  sync.Mutex
	f   *os.File
	now func() time.Time
}

// OpenAccessLog opens path for appending, creating it readable only by its
// owner. It refuses a file that others can read, a symbolic link, and a
// directory that others can write to (where the file could be swapped): the
// log holds bodies, which may hold secrets that the redaction does not know.
func OpenAccessLog(path string, maxBodyBytes int) (*AccessLog, error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	dfi, err := os.Stat(dir)
	if err != nil {
		return nil, err
	}
	if dfi.Mode().Perm()&0o022 != 0 {
		return nil, fmt.Errorf("%s has mode %v; others must not be able to write to the access log's directory", dir, dfi.Mode().Perm())
	}
	if fi, err := os.Lstat(path); err == nil && fi.Mode()&fs.ModeSymlink != 0 {
		return nil, fmt.Errorf("%s is a symbolic link", path)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		f.Close()
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	if fi.Mode().Perm()&0o077 != 0 {
		f.Close()
		return nil, fmt.Errorf("%s has mode %v; it must be accessible only by its owner", path, fs.FileMode(fi.Mode().Perm()))
	}
	return &AccessLog{Redactor: &Redactor{}, maxBodyBytes: maxBodyBytes, f: f, now: time.Now}, nil
}

// Close closes the file.
func (l *AccessLog) Close() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.f.Close()
}

func (l *AccessLog) write(e *Entry) error {
	if l == nil {
		return nil
	}
	b, err := json.Marshal(e)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	l.mu.Lock()
	defer l.mu.Unlock()
	_, err = l.f.Write(b)
	return err
}

func newID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// bodyCapture keeps the first limit bytes written to it and counts the rest.
type bodyCapture struct {
	limit     int
	mu        sync.Mutex
	buf       bytes.Buffer
	total     int64
	truncated bool
}

func (c *bodyCapture) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.total += int64(len(p))
	if room := c.limit - c.buf.Len(); room > 0 {
		if len(p) > room {
			c.buf.Write(p[:room])
			c.truncated = true
		} else {
			c.buf.Write(p)
		}
	} else if len(p) > 0 {
		c.truncated = true
	}
	return len(p), nil
}

// trimPartialRune drops a UTF-8 sequence cut off at the end of b by truncation.
func trimPartialRune(b []byte) []byte {
	for i := 1; i < utf8.UTFMax && i <= len(b); i++ {
		if r := b[len(b)-i]; utf8.RuneStart(r) {
			if !utf8.FullRune(b[len(b)-i:]) {
				return b[:len(b)-i]
			}
			break
		}
	}
	return b
}

// message builds the logged form of headers and a captured body.
func (l *AccessLog) message(h http.Header, c *bodyCapture) *Message {
	m := &Message{Headers: l.Redactor.Header(h)}
	if c == nil {
		return m
	}
	c.mu.Lock()
	m.BodyBytes, m.BodyTruncated = c.total, c.truncated
	body := bytes.Clone(c.buf.Bytes())
	c.mu.Unlock()
	switch enc := h.Get("Content-Encoding"); enc {
	case "", "identity":
	case "gzip":
		m.ContentEncoding = enc
		// A truncated capture decompresses as far as it goes.
		if zr, err := gzip.NewReader(bytes.NewReader(body)); err == nil {
			plain, err := io.ReadAll(io.LimitReader(zr, int64(l.maxBodyBytes)+1))
			if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) {
				break
			}
			if len(plain) > l.maxBodyBytes {
				plain, m.BodyTruncated = plain[:l.maxBodyBytes], true
			}
			body = plain
		}
	default:
		m.ContentEncoding = enc
		m.Body, m.BodyEncoding = base64.StdEncoding.EncodeToString(body), "base64"
		return m
	}
	if len(body) == 0 {
		return m
	}
	if m.BodyTruncated {
		body = trimPartialRune(body)
	}
	if utf8.Valid(body) {
		m.Body = l.Redactor.String(string(body))
	} else {
		m.Body, m.BodyEncoding = base64.StdEncoding.EncodeToString(body), "base64"
	}
	return m
}
