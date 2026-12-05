package cli

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"syscall"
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
// It is best effort: a file it cannot open or rotate is tried again later,
// and never stops the writer.
type rotatingLog struct {
	mu     sync.Mutex
	path   string
	max    int64
	keep   int
	f      *os.File
	size   int64
	closed bool
	// retryAt is the size at which a rotation that failed is tried again,
	// so that a rename that keeps failing is not tried on every write.
	retryAt int64
	// header, when set, is written at the start of each file a rotation
	// makes: a reader of the newest files still finds the run there.
	header func() []byte
}

// setHeader sets what each new file after a rotation starts with.
func (r *rotatingLog) setHeader(h func() []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.header = h
}

// openUpLog opens dir's up.log to append to it. The log it returns is
// usable even with an error: it tries to open the file again on each write.
func openUpLog(dir string) (*rotatingLog, error) {
	r := &rotatingLog{path: filepath.Join(dir, upLogName), max: upLogMax, keep: upLogKeep}
	return r, r.open()
}

func (r *rotatingLog) open() error {
	// Not a FIFO, a directory or a link: an open of a FIFO would block.
	if fi, err := os.Lstat(r.path); err == nil && !fi.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", r.path)
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	f, err := os.OpenFile(r.path, os.O_WRONLY|os.O_CREATE|os.O_APPEND|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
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
	if r.closed {
		return 0, errors.New("the log is closed")
	}
	if r.f == nil {
		if err := r.open(); err != nil {
			return 0, err
		}
	}
	if r.size > 0 && r.size+int64(len(p)) > r.max && r.size >= r.retryAt {
		if err := r.rotate(); err != nil {
			// Keep logging to whatever up.log is now, say so in it once, and
			// try again only after another max bytes.
			if r.f == nil {
				if r.open() != nil {
					return 0, err
				}
			}
			r.retryAt = r.size + r.max
			newLogger(r.f).Warn("cannot rotate the log; trying again later", "component", "up", "path", r.path, "err", err)
		}
	}
	n, err := r.f.Write(p)
	r.size += int64(n)
	return n, err
}

// rotate moves up.log.N to up.log.N+1 (dropping the oldest), up.log to
// up.log.1, and opens a new up.log.
func (r *rotatingLog) rotate() error {
	// The file is let go whatever Close says: a closed file is never written.
	closeErr := r.f.Close()
	r.f = nil
	if closeErr != nil {
		return closeErr
	}
	for i := r.keep - 1; i >= 1; i-- {
		err := os.Rename(fmt.Sprintf("%s.%d", r.path, i), fmt.Sprintf("%s.%d", r.path, i+1))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	if err := os.Rename(r.path, r.path+".1"); err != nil {
		return err
	}
	r.retryAt = 0
	if err := r.open(); err != nil {
		return err
	}
	if r.header != nil {
		n, _ := r.f.Write(r.header())
		r.size += int64(n)
	}
	return nil
}

func (r *rotatingLog) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closed = true
	if r.f == nil {
		return nil
	}
	err := r.f.Close()
	r.f = nil
	return err
}
