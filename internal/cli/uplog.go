package cli

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
)

// upLogName is the log cage up keeps in the project's logs directory:
// what it prints, its standard output and error alike, in the order they
// come.
const upLogName = "up.log"

// The log is rotated by cage itself (macOS has no logrotate): past
// upLogMax bytes it becomes up.log.1, the older ones move up, and only
// upLogKeep of them are kept.
const (
	upLogMax  = 10 << 20
	upLogKeep = 5
)

// rotatingLog appends to a file and rotates it by size. It is safe for
// writes from several goroutines; one write never splits across files.
type rotatingLog struct {
	mu   sync.Mutex
	path string
	max  int64
	keep int
	f    *os.File
	size int64
}

// openUpLog opens dir's up.log to append to it.
func openUpLog(dir string) (*rotatingLog, error) {
	r := &rotatingLog{path: filepath.Join(dir, upLogName), max: upLogMax, keep: upLogKeep}
	if err := r.open(); err != nil {
		return nil, err
	}
	return r, nil
}

func (r *rotatingLog) open() error {
	f, err := os.OpenFile(r.path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return err
	}
	if !fi.Mode().IsRegular() {
		f.Close()
		return fmt.Errorf("%s is not a regular file", r.path)
	}
	r.f, r.size = f, fi.Size()
	return nil
}

func (r *rotatingLog) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.f == nil {
		return 0, errors.New("the log is closed")
	}
	if r.size > 0 && r.size+int64(len(p)) > r.max {
		if err := r.rotate(); err != nil {
			// Keep logging to whatever up.log is now, rather than to nothing.
			if r.f == nil && r.open() != nil {
				return 0, err
			}
		}
	}
	n, err := r.f.Write(p)
	r.size += int64(n)
	return n, err
}

// rotate moves up.log.N to up.log.N+1 (dropping the oldest), up.log to
// up.log.1, and opens a new up.log.
func (r *rotatingLog) rotate() error {
	if err := r.f.Close(); err != nil {
		return err
	}
	r.f = nil
	for i := r.keep - 1; i >= 1; i-- {
		err := os.Rename(fmt.Sprintf("%s.%d", r.path, i), fmt.Sprintf("%s.%d", r.path, i+1))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	if err := os.Rename(r.path, r.path+".1"); err != nil {
		return err
	}
	return r.open()
}

func (r *rotatingLog) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.f == nil {
		return nil
	}
	err := r.f.Close()
	r.f = nil
	return err
}
