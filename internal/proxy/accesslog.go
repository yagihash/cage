package proxy

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Outcomes of an access log entry.
const (
	OutcomeOK      = "ok"      // relayed, whatever status upstream answered
	OutcomeRefused = "refused" // the proxy refused it
	OutcomeError   = "error"   // the proxy could not relay it, or the transfer did not finish
)

// Entry is one line of the access log (ADR-018). It holds only what is
// needed to tell where an agent went and what it did there. Queries,
// headers and bodies are never recorded: they can carry credentials, and no
// redaction catches every form of one.
type Entry struct {
	Time       time.Time `json:"ts"`
	ID         string    `json:"id"`
	Tunnel     string    `json:"tunnel,omitempty"`
	Kind       string    `json:"kind"` // "request", or "tunnel" for a CONNECT tunnel refused before any request
	Scheme     string    `json:"scheme,omitempty"`
	Host       string    `json:"host"`
	Method     string    `json:"method,omitempty"`
	Path       string    `json:"path,omitempty"` // with well-known credential formats redacted
	Status     int       `json:"status,omitempty"`
	ReqBytes   int64     `json:"req_bytes"`
	RespBytes  int64     `json:"resp_bytes"`
	DurationMS int64     `json:"duration_ms"`
	Outcome    string    `json:"outcome"`
	Reason     string    `json:"reason,omitempty"`
	// Incomplete is set when a body did not pass to its end: the client
	// closed it early, or upstream answered before reading it all.
	Incomplete bool `json:"incomplete,omitempty"`
	// WouldRefuse is set when the policy, in observe mode, let through a
	// request that enforce mode would refuse; PolicyReason says why.
	WouldRefuse  bool   `json:"would_refuse,omitempty"`
	PolicyReason string `json:"policy_reason,omitempty"`
}

// AccessLog appends entries to a JSON Lines file, one entry per line.
// A nil *AccessLog logs nothing.
type AccessLog struct {
	// Redactor redacts the path and the reason, the two fields that come from the request.
	Redactor *Redactor
	// OnError is called when writing an entry fails after it last worked, and
	// OnRecover when it works again: entries are lost in between.
	OnError   func(error)
	OnRecover func()

	mu      sync.Mutex
	f       *os.File
	failing bool
	closed  bool
	now     func() time.Time
}

// OpenAccessLog opens path for appending, creating it readable only by its
// owner. It refuses a file that others can read, a symbolic link, a file or
// directory another user owns, and a directory that others can write to or
// could swap: what agents did is not for other users to read or redirect.
func OpenAccessLog(path string) (*AccessLog, error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	dfi, err := os.Stat(dir)
	if err != nil {
		return nil, err
	}
	if err := ownedByMe(dfi); err != nil {
		return nil, fmt.Errorf("%s: %w", dir, err)
	}
	if dfi.Mode().Perm()&0o022 != 0 {
		return nil, fmt.Errorf("%s has mode %v; others must not be able to write to the access log's directory", dir, dfi.Mode().Perm())
	}
	if err := safeAncestors(dir); err != nil {
		return nil, err
	}
	f, err := openLogFile(path)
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
	if err := ownedByMe(fi); err != nil {
		f.Close()
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if fi.Mode().Perm()&0o077 != 0 {
		f.Close()
		return nil, fmt.Errorf("%s has mode %v; it must be accessible only by its owner", path, fs.FileMode(fi.Mode().Perm()))
	}
	return &AccessLog{Redactor: &Redactor{}, f: f, now: time.Now}, nil
}

// Close closes the file. Entries written afterwards are dropped.
func (l *AccessLog) Close() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.closed = true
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
	if l.closed {
		// A request that outlived shutdown: its entry is dropped, not reported as a failure.
		return nil
	}
	_, err = l.f.Write(b)
	// Report when writing starts failing and when it works again, not on every entry.
	switch {
	case err != nil && !l.failing:
		l.failing = true
		if l.OnError != nil {
			l.OnError(err)
		}
	case err == nil && l.failing:
		l.failing = false
		if l.OnRecover != nil {
			l.OnRecover()
		}
	}
	return err
}

func newID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
