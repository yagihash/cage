package dispatch

import (
	"errors"
	"path/filepath"
	"testing"
)

// ADR-037 (1): one dispatcher runs at a time.
func TestOnlyOneDispatcherHoldsTheLock(t *testing.T) {
	state := filepath.Join(t.TempDir(), "state")
	l, err := TakeLock(state)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := TakeLock(state); !errors.Is(err, ErrRunning) {
		t.Errorf("a second lock: %v, want ErrRunning", err)
	}
	if err := l.Release(); err != nil {
		t.Fatal(err)
	}
	l2, err := TakeLock(state)
	if err != nil {
		t.Fatalf("the lock was not given back: %v", err)
	}
	l2.Release()
}
