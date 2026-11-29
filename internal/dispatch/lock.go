package dispatch

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"github.com/yagihash/cage/internal/layout"
)

// LockFile is the dispatcher's lock in the state directory.
const LockFile = "dispatch.lock"

// ErrRunning means another dispatcher runs for the project.
var ErrRunning = errors.New("another cage dispatch is running")

// Lock is the dispatcher's lock: one dispatcher runs at a time, so that two
// never start a developer on the same task (ADR-037).
type Lock struct{ f *os.File }

// TakeLock takes the lock in stateDir until Release. It is the kernel's
// lock, so it ends with the process, and a crash leaves nothing to clean up.
func TakeLock(stateDir string) (*Lock, error) {
	if err := layout.EnsurePrivateDir(stateDir); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(stateDir, LockFile), os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("%s: %w", filepath.Join(stateDir, LockFile), ErrRunning)
		}
		return nil, err
	}
	return &Lock{f}, nil
}

// Release gives the lock up.
func (l *Lock) Release() error { return l.f.Close() }
