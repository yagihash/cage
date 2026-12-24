package proxy

import (
	"fmt"
	"net"
	"net/netip"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// notGlobal is every block of IANA's Special-Purpose Address Registries
// (IPv4 and IPv6) whose "Globally Reachable" is False, besides what netip
// classifies itself (loopback, link-local, private, multicast,
// unspecified), and a few deprecated blocks that are no destination on the
// internet either. Blocks that embed an IPv4 address are checked by that
// address (embeddedIPv4); 2001::/23 is below (ietfProtocol). ORCHIDv2 is
// kept although IANA calls it reachable: it names hosts, it does not route.
var notGlobal = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),       // "this network"
	netip.MustParsePrefix("100.64.0.0/10"),   // shared address space (carrier-grade NAT, Tailscale)
	netip.MustParsePrefix("192.0.0.0/24"),    // IETF protocol assignments
	netip.MustParsePrefix("192.0.2.0/24"),    // documentation (TEST-NET-1)
	netip.MustParsePrefix("192.88.99.0/24"),  // 6to4 relay anycast (deprecated)
	netip.MustParsePrefix("198.18.0.0/15"),   // benchmarking
	netip.MustParsePrefix("198.51.100.0/24"), // documentation (TEST-NET-2)
	netip.MustParsePrefix("203.0.113.0/24"),  // documentation (TEST-NET-3)
	netip.MustParsePrefix("240.0.0.0/4"),     // reserved, and 255.255.255.255
	netip.MustParsePrefix("64:ff9b:1::/48"),  // local-use IPv4/IPv6 translation
	netip.MustParsePrefix("100::/64"),        // discard-only
	netip.MustParsePrefix("100:0:0:1::/64"),  // dummy prefix
	netip.MustParsePrefix("2001:2::/48"),     // benchmarking
	netip.MustParsePrefix("2001:10::/28"),    // ORCHID (deprecated)
	netip.MustParsePrefix("2001:20::/28"),    // ORCHIDv2
	netip.MustParsePrefix("2001:db8::/32"),   // documentation
	netip.MustParsePrefix("3fff::/20"),       // documentation
	netip.MustParsePrefix("5f00::/16"),       // segment routing (SRv6) SIDs
	netip.MustParsePrefix("fec0::/10"),       // site-local (deprecated)
}

// IETF protocol assignments: not globally reachable, but for these blocks
// (Teredo is judged by the IPv4 it carries).
var (
	ietfProtocol = netip.MustParsePrefix("2001::/23")
	ietfGlobal   = []netip.Prefix{
		netip.MustParsePrefix("2001::/32"),       // Teredo
		netip.MustParsePrefix("2001:1::1/128"),   // Port Control Protocol anycast
		netip.MustParsePrefix("2001:1::2/128"),   // TURN anycast
		netip.MustParsePrefix("2001:1::3/128"),   // DNS-SD service registration anycast
		netip.MustParsePrefix("2001:3::/32"),     // AMT
		netip.MustParsePrefix("2001:4:112::/48"), // AS112-v6
		netip.MustParsePrefix("2001:30::/28"),    // drone remote ID (DRIP DETs)
	}
)

// Blocks that carry an IPv4 address inside an IPv6 one.
var (
	nat64     = netip.MustParsePrefix("64:ff9b::/96")    // well-known NAT64 prefix: the last 32 bits
	sixToFour = netip.MustParsePrefix("2002::/16")       // 6to4: bits 16-47
	teredo    = netip.MustParsePrefix("2001::/32")       // Teredo: the server in bits 32-63, the client inverted in the last 32
	compat    = netip.MustParsePrefix("::/96")           // IPv4-compatible (deprecated): the last 32 bits
	siit      = netip.MustParsePrefix("::ffff:0:0:0/96") // SIIT (IPv4-translated): the last 32 bits
)

// embeddedIPv4 returns the IPv4 addresses addr carries, if it is in a block
// that embeds them. Such an address reaches the IPv4 one where a translator
// or relay exists (NAT64 on a phone's tethering, for one).
func embeddedIPv4(addr netip.Addr) []netip.Addr {
	if !addr.Is6() || addr.Is4In6() {
		return nil
	}
	b := addr.As16()
	v4 := func(i int) netip.Addr { return netip.AddrFrom4([4]byte{b[i], b[i+1], b[i+2], b[i+3]}) }
	switch {
	case nat64.Contains(addr), siit.Contains(addr):
		return []netip.Addr{v4(12)}
	case compat.Contains(addr):
		if addr == netip.IPv6Unspecified() || addr == netip.IPv6Loopback() {
			return nil
		}
		return []netip.Addr{v4(12)}
	case sixToFour.Contains(addr):
		return []netip.Addr{v4(2)}
	case teredo.Contains(addr):
		client := netip.AddrFrom4([4]byte{^b[12], ^b[13], ^b[14], ^b[15]})
		return []netip.Addr{v4(4), client}
	}
	return nil
}

// isInternal reports whether addr is not a public destination on the
// internet: special-purpose, carrying such an IPv4 address, or this Mac's
// own or on one of its links.
func isInternal(addr netip.Addr) bool {
	addr = addr.Unmap()
	// A zone names one of this Mac's links, so the address is meant for
	// that link, whatever its bits say. No prefix below contains an
	// address with a zone ("::%en0" is not even unspecified), so without
	// this every check would let it through.
	if addr.Zone() != "" {
		return true
	}
	if addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() ||
		addr.IsInterfaceLocalMulticast() || addr.IsMulticast() || addr.IsUnspecified() {
		return true
	}
	for _, p := range notGlobal {
		if p.Contains(addr) {
			return true
		}
	}
	if ietfProtocol.Contains(addr) && !slices.ContainsFunc(ietfGlobal, func(p netip.Prefix) bool { return p.Contains(addr) }) {
		return true
	}
	for _, v4 := range embeddedIPv4(addr) {
		if isInternal(v4) {
			return true
		}
	}
	return local.Load().contains(addr)
}

// localNets is this Mac's own addresses and the prefixes of its links: a
// global address there (a NAS, a printer, a router's page, a service of
// this Mac listening on all addresses) is inside, whatever its kind. They
// change with the network, so they are read again after a short while. If
// they cannot be read, the last ones read are kept and read again at the
// next dial; if they have never been read, every address is inside.
type localNets struct {
	mu      sync.Mutex
	read    time.Time
	ok      bool // nets were read at least once
	nets    []netip.Prefix
	addrs   func() ([]net.Addr, error)
	refresh time.Duration
}

var local atomic.Pointer[localNets]

func init() { local.Store(&localNets{addrs: net.InterfaceAddrs, refresh: 2 * time.Second}) }

// Prefixes shorter than these are not taken as links: an interface with a
// wide one (some VPNs) must not make the internet internal.
const (
	minLinkBits4 = 16
	minLinkBits6 = 48
)

func (l *localNets) contains(addr netip.Addr) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.ok || time.Since(l.read) > l.refresh {
		if as, err := l.addrs(); err == nil {
			var nets []netip.Prefix
			for _, a := range as {
				ipn, ok := a.(*net.IPNet)
				if !ok {
					continue
				}
				ip, ok := netip.AddrFromSlice(ipn.IP)
				if !ok {
					continue
				}
				ip = ip.Unmap()
				ones, _ := ipn.Mask.Size()
				nets = append(nets, netip.PrefixFrom(ip, ip.BitLen())) // the address itself
				if (ip.Is4() && ones >= minLinkBits4) || (ip.Is6() && ones >= minLinkBits6) {
					nets = append(nets, netip.PrefixFrom(ip, ones).Masked())
				}
			}
			l.nets, l.ok, l.read = nets, true, time.Now()
		} else if !l.ok {
			return true // fail closed: nothing is known about this Mac's links
		}
	}
	for _, p := range l.nets {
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
