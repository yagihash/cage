package proxy

import (
	"errors"
	"net"
	"net/netip"
	"testing"
	"time"
)

// withLocal makes isInternal see these interface addresses.
func withLocal(t *testing.T, addrs func() ([]net.Addr, error)) {
	old := local.Load()
	t.Cleanup(func() { local.Store(old) })
	local.Store(&localNets{refresh: time.Hour, addrs: addrs})
}

func noAddrs() ([]net.Addr, error) { return nil, nil }

func TestIsInternal(t *testing.T) {
	withLocal(t, noAddrs) // not this machine's own links
	internal := []string{
		"127.0.0.1", "127.1.2.3", "::1", "10.0.0.1", "172.16.0.1", "192.168.1.1",
		"169.254.169.254", "fe80::1", "fc00::1", "fd12::1", "100.64.0.1", "0.0.0.0", "::",
		"224.0.0.1", "ff02::1", "255.255.255.255", "198.18.0.1", "::ffff:127.0.0.1", "::ffff:10.0.0.1",
		// IPv4 inside IPv6
		"64:ff9b::7f00:1", "64:ff9b::a9fe:a9fe", "64:ff9b::c0a8:101", // NAT64
		"2002:7f00:1::1", "2002:c0a8:101::1", // 6to4
		"2001:0:4136:e378:8000:63bf:80ff:fffe", // Teredo, client 127.0.0.1 inverted
		"2001:0:7f00:1::1",                     // Teredo, server 127.0.0.1
		"::7f00:1", "::a9fe:a9fe",              // IPv4-compatible
		"::ffff:0:7f00:1", // SIIT
		// special-purpose
		"fec0::1", "100::1", "100:0:0:1::1", "2001:100::1", "2001:1::4", "2001:4::1", "2001:2::1", "2001:10::1", "2001:20::1", "2001:db8::1", "3fff::1", "5f00::1",
		"192.0.2.1", "198.51.100.1", "203.0.113.1", "192.88.99.1",
		"fd7a:115c:a1e0::1", "100.100.100.100", "fd00:ec2::254",
	}
	public := []string{"140.82.112.3", "8.8.8.8", "2606:4700::1111", "172.32.0.1", "100.128.0.1",
		"64:ff9b::808:808",                                      // NAT64 to 8.8.8.8: a translator's ordinary use
		"2002:808:808::1",                                       // 6to4 of 8.8.8.8
		"2001:0:4136:e378:8000:63bf:f7f7:f7f7",                  // Teredo, client 8.8.8.8
		"2001:1::1", "2001:3::1", "2001:4:112::1", "2001:30::1", // reachable IETF assignments
		"2001:200::1", // just past 2001::/23
	}
	// A zone takes an address out of every prefix, and "::%x" is not the
	// unspecified address either: with a zone, an address is internal
	// whatever it is (the kernel may still take it to this Mac or a link).
	for _, s := range []string{"::%x", "::1%lo0", "fe80::1%en0", "fd00::1%en0", "2606:4700::1111%en0", "64:ff9b::7f00:1%x", "2002:7f00:1::1%x", "fec0::1%x"} {
		if !isInternal(netip.MustParseAddr(s)) {
			t.Errorf("%s is not treated as internal", s)
		}
	}
	for _, s := range internal {
		if !isInternal(netip.MustParseAddr(s)) {
			t.Errorf("%s is not treated as internal", s)
		}
	}
	for _, s := range public {
		if isInternal(netip.MustParseAddr(s)) {
			t.Errorf("%s is treated as internal", s)
		}
	}
}

func TestDialControl(t *testing.T) {
	allow, err := parseAllowInternal([]string{"127.0.0.1:5432", "10.1.2.0/24"})
	if err != nil {
		t.Fatal(err)
	}
	control := dialControl(allow)
	for addr, wantAllowed := range map[string]bool{
		"127.0.0.1:5432":          true,
		"127.0.0.1:5433":          false,
		"[::ffff:127.0.0.1]:5432": true,
		"10.1.2.3:22":             true,
		"10.1.3.3:22":             false,
		"169.254.169.254:80":      false,
		"140.82.112.3:443":        true,
		// A zone does not take an address past the check.
		"[::%en0]:8080":             false,
		"[2606:4700::1111%en0]:443": false,
	} {
		err := control("tcp", addr, nil)
		var internal *internalTargetError
		switch {
		case wantAllowed && err != nil:
			t.Errorf("%s refused: %v", addr, err)
		case !wantAllowed && !errors.As(err, &internal):
			t.Errorf("%s not refused (err = %v)", addr, err)
		}
	}
}

func TestLocalNetsAreInternal(t *testing.T) {
	withLocal(t, func() ([]net.Addr, error) {
		return []net.Addr{
			&net.IPNet{IP: net.ParseIP("93.184.216.10"), Mask: net.CIDRMask(24, 32)},     // a public IPv4 on a link
			&net.IPNet{IP: net.ParseIP("2a01:4f8:1:2::10"), Mask: net.CIDRMask(64, 128)}, // a global IPv6 (GUA) link
			&net.IPNet{IP: net.ParseIP("198.19.5.5"), Mask: net.CIDRMask(1, 32)},         // a VPN's wide prefix
		}, nil
	})
	for addr, want := range map[string]bool{
		"93.184.216.10": true, "93.184.216.200": true, "93.184.217.1": false,
		"2a01:4f8:1:2::99": true, "2a01:4f8:1:3::1": false,
		"8.8.8.8": false, // the wide prefix is not taken as a link
	} {
		if got := isInternal(netip.MustParseAddr(addr)); got != want {
			t.Errorf("isInternal(%s) = %v, want %v", addr, got, want)
		}
	}
}

func TestLocalNetsFailClosed(t *testing.T) {
	fail := true
	l := &localNets{refresh: time.Hour, addrs: func() ([]net.Addr, error) {
		if fail {
			return nil, errors.New("routing socket")
		}
		return []net.Addr{&net.IPNet{IP: net.ParseIP("93.184.216.10"), Mask: net.CIDRMask(24, 32)}}, nil
	}}
	if !l.contains(netip.MustParseAddr("8.8.8.8")) {
		t.Error("with nothing ever read, an address is not taken as inside")
	}
	fail = false
	if l.contains(netip.MustParseAddr("8.8.8.8")) || !l.contains(netip.MustParseAddr("93.184.216.1")) {
		t.Error("the addresses were not read once they could be")
	}
	fail, l.refresh = true, 0
	if !l.contains(netip.MustParseAddr("93.184.216.1")) {
		t.Error("a failed read dropped the links read before")
	}
}
