package identity

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"runtime"
	"strings"
	"testing"
)

func TestParseIoregUUID(t *testing.T) {
	out := `+-o J614sAP  <class IOPlatformExpertDevice, id 0x100000213, registered, matched, active, busy 0 (0 ms), retain 34>
    {
      "IOPlatformSerialNumber" = "X"
      "IOPlatformUUID" = "8a13c779-4d2f-5c65-a1ef-3d1a5e8a34b4"
    }
`
	got, err := parseIoregUUID(out)
	if err != nil || got != "8A13C779-4D2F-5C65-A1EF-3D1A5E8A34B4" {
		t.Errorf("parseIoregUUID = %q, %v", got, err)
	}
	for name, bad := range map[string]string{
		"none":     `{ "IOPlatformSerialNumber" = "X" }`,
		"two":      `"IOPlatformUUID" = "8A13C779-4D2F-5C65-A1EF-3D1A5E8A34B4" "IOPlatformUUID" = "8A13C779-4D2F-5C65-A1EF-3D1A5E8A34B5"`,
		"not uuid": `"IOPlatformUUID" = "8A13C779"`,
	} {
		if _, err := parseIoregUUID(bad); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestMachineUUIDOnThisMac(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("ioreg exists only on macOS")
	}
	uuid, err := MachineUUID(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !uuidPattern.MatchString(uuid) {
		t.Errorf("MachineUUID = %q", uuid)
	}
}

func TestMachineSubject(t *testing.T) {
	sub := MachineSubject("8A13C779-4D2F-5C65-A1EF-3D1A5E8A34B4")
	sum := sha256.Sum256([]byte("cage-machine:8A13C779-4D2F-5C65-A1EF-3D1A5E8A34B4"))
	if want := "cage:machine:" + hex.EncodeToString(sum[:]); sub != want {
		t.Errorf("MachineSubject = %s, want %s", sub, want)
	}
	if strings.Contains(sub, "8A13C779") {
		t.Error("sub carries the UUID")
	}
}
