package proxy

import (
	"fmt"
	"net/netip"
	"syscall"
)

// Internal addresses besides those netip classifies itself (loopback,
// link-local, private, multicast, unspecified).
var extraInternal = []netip.Prefix{
	netip.MustParsePrefix("100.64.0.0/10"), // carrier-grade NAT, also used by Tailscale
	netip.MustParsePrefix("192.0.0.0/24"),  // IETF protocol assignments
	netip.MustParsePrefix("198.18.0.0/15"), // benchmarking
	netip.MustParsePrefix("0.0.0.0/8"),     // "this network"
	netip.MustParsePrefix("240.0.0.0/4"),   // reserved, and 255.255.255.255
	netip.MustParsePrefix("64:ff9b:1::/48"),
}

// isInternal reports whether addr is not a public destination on the internet.
func isInternal(addr netip.Addr) bool {
	addr = addr.Unmap()
	if addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() ||
		addr.IsInterfaceLocalMulticast() || addr.IsMulticast() || addr.IsUnspecified() {
		return true
	}
	for _, p := range extraInternal {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

// internalTargetError is returned when the proxy refuses to connect to an internal address.
type internalTargetError struct{ addr netip.AddrPort }

func (e *internalTargetError) Error() string {
	return fmt.Sprintf("%s is an internal address and not in allow_internal", e.addr)
}

// dialControl refuses connections to internal addresses that allow does not list.
// It runs after name resolution, on the address actually dialed, so a name
// that resolves to an internal address is refused too.
func dialControl(allow internalAllowlist) func(network, address string, _ syscall.RawConn) error {
	return func(network, address string, _ syscall.RawConn) error {
		ap, err := netip.ParseAddrPort(address)
		if err != nil {
			return fmt.Errorf("unexpected dial address %q: %w", address, err)
		}
		ap = netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port())
		if isInternal(ap.Addr()) && !allow.allows(ap) {
			return &internalTargetError{addr: ap}
		}
		return nil
	}
}
