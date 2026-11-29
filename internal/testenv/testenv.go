// Package testenv tells tests what the environment they run in allows. It is
// for tests only and imports no other cage package.
package testenv

import (
	"net"
	"os"
	"sync"
	"testing"
)

// RequirePortsEnv, when set to 1, makes NeedsPorts fail instead of skip. CI
// sets it so that tests that need a port never skip there unnoticed.
const RequirePortsEnv = "CAGE_REQUIRE_PORTS"

var (
	// listen is replaceable so the tests can run without binding.
	listen = func() error {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return err
		}
		return l.Close()
	}

	once    sync.Once
	listenE error
)

// NeedsPorts is called at the start of a test that opens a port on 127.0.0.1,
// directly or through a helper. Where binding is refused (as in the agent's
// sandbox), the test is skipped, or failed when CAGE_REQUIRE_PORTS=1.
func NeedsPorts(t testing.TB) {
	t.Helper()
	once.Do(func() { listenE = listen() })
	if listenE == nil {
		return
	}
	if os.Getenv(RequirePortsEnv) == "1" {
		t.Fatalf("cannot listen on 127.0.0.1 (%s=1): %v", RequirePortsEnv, listenE)
	}
	t.Skipf("cannot listen on 127.0.0.1 (%v); set %s=1 to fail instead of skip", listenE, RequirePortsEnv)
}
