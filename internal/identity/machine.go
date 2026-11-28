package identity

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

var (
	uuidPattern   = regexp.MustCompile(`^[0-9A-F]{8}-[0-9A-F]{4}-[0-9A-F]{4}-[0-9A-F]{4}-[0-9A-F]{12}$`)
	ioregUUIDLine = regexp.MustCompile(`"IOPlatformUUID" = "([^"]*)"`)
)

// MachineSubject returns the sub claim for the machine with the hardware
// UUID uuid (IOPlatformUUID): it says which machine a token comes from
// (ADR-022). The UUID itself is not published: sub carries the SHA-256 of
// it under a fixed prefix, so that it matches no hash of the bare UUID that
// another program may publish.
func MachineSubject(uuid string) string {
	sum := sha256.Sum256([]byte("cage-machine:" + uuid))
	return "cage:machine:" + hex.EncodeToString(sum[:])
}

// MachineUUID reads the hardware UUID of this Mac (IOPlatformUUID) with
// ioreg, by its absolute path. It is not secret and not tied to the Secure
// Enclave: any process can read it.
func MachineUUID(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/sbin/ioreg", "-rd1", "-c", "IOPlatformExpertDevice")
	cmd.Env = []string{}
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("read the hardware UUID with ioreg: %w", err)
	}
	return parseIoregUUID(string(out))
}

func parseIoregUUID(out string) (string, error) {
	m := ioregUUIDLine.FindAllStringSubmatch(out, -1)
	if len(m) != 1 {
		return "", fmt.Errorf("ioreg printed %d IOPlatformUUID lines, want 1", len(m))
	}
	uuid := strings.ToUpper(m[0][1])
	if !uuidPattern.MatchString(uuid) {
		return "", fmt.Errorf("ioreg printed %q, which is not a UUID", m[0][1])
	}
	return uuid, nil
}
