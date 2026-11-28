package proxy

import (
	"errors"
	"net/netip"
	"testing"
)

func TestIsInternal(t *testing.T) {
	internal := []string{
		"127.0.0.1", "127.1.2.3", "::1", "10.0.0.1", "172.16.0.1", "192.168.1.1",
		"169.254.169.254", "fe80::1", "fc00::1", "fd12::1", "100.64.0.1", "0.0.0.0", "::",
		"224.0.0.1", "ff02::1", "255.255.255.255", "198.18.0.1", "::ffff:127.0.0.1", "::ffff:10.0.0.1",
	}
	public := []string{"140.82.112.3", "8.8.8.8", "2606:4700::1111", "172.32.0.1", "100.128.0.1"}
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
