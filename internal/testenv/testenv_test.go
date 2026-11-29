package testenv

import (
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"testing"
)

// stub replaces the listen step and forgets the cached answer. It changes
// package-level state (listen, and the once-per-binary cache in NeedsPorts),
// so a test that calls it must not use t.Parallel(): it would race.
func stub(t *testing.T, err error) {
	t.Helper()
	oldListen := listen
	listen = func() error { return err }
	once, listenE = sync.Once{}, nil
	t.Cleanup(func() {
		listen = oldListen
		once, listenE = sync.Once{}, nil
	})
}

// run runs NeedsPorts in its own goroutine against a recording T, since
// Skip and Fatal end the goroutine.
type rec struct {
	testing.TB
	skipped, failed bool
	msg             string
}

func (r *rec) Helper() {}
func (r *rec) Skipf(f string, a ...any) {
	r.skipped = true
	r.msg = fmt.Sprintf(f, a...)
	runtime.Goexit()
}
func (r *rec) Fatalf(f string, a ...any) {
	r.failed = true
	r.msg = fmt.Sprintf(f, a...)
	runtime.Goexit()
}

func call(t *testing.T) *rec {
	r := &rec{TB: t}
	done := make(chan struct{})
	go func() {
		defer close(done)
		NeedsPorts(r)
	}()
	<-done
	return r
}

func TestNeedsPortsReturnsWhenListenWorks(t *testing.T) {
	stub(t, nil)
	t.Setenv(RequirePortsEnv, "1")
	if r := call(t); r.skipped || r.failed {
		t.Fatalf("skipped=%v failed=%v, want neither", r.skipped, r.failed)
	}
}

func TestNeedsPortsSkipsWhenListenFails(t *testing.T) {
	stub(t, errors.New("operation not permitted"))
	t.Setenv(RequirePortsEnv, "")
	r := call(t)
	if !r.skipped || r.failed {
		t.Fatalf("skipped=%v failed=%v, want a skip", r.skipped, r.failed)
	}
	if !strings.Contains(r.msg, RequirePortsEnv) {
		t.Fatalf("skip message %q does not name %s", r.msg, RequirePortsEnv)
	}
}

func TestNeedsPortsFailsWhenRequired(t *testing.T) {
	stub(t, errors.New("operation not permitted"))
	t.Setenv(RequirePortsEnv, "1")
	r := call(t)
	if !r.failed || r.skipped {
		t.Fatalf("skipped=%v failed=%v, want a failure", r.skipped, r.failed)
	}
}

func TestNeedsPortsAsksOnceAndRemembers(t *testing.T) {
	n := 0
	stub(t, nil)
	listen = func() error { n++; return errors.New("no") }
	t.Setenv(RequirePortsEnv, "")
	call(t)
	call(t)
	if n != 1 {
		t.Fatalf("listen called %d times, want 1", n)
	}
}
