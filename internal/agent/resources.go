package agent

import (
	"fmt"
	"runtime"
)

// Resources is how much of the Mac an agent and all it starts may take
// (ADR-20261209T152357Z-350f81e0): macOS has no cgroups, so the agent runs under
// taskpolicy, whose QoS clamp and I/O policy every child inherits.
type Resources struct {
	// QoS is the clamp: utility (the default when empty), background or
	// maintenance, which macOS always runs after what the user works with;
	// off runs the agent as cage was started.
	QoS string `yaml:"qos,omitempty"`
	// IO is the disk I/O policy: throttle, or empty for the system's.
	IO string `yaml:"io,omitempty"`
}

// DefaultQoS is the clamp of an agent whose resources name none.
const DefaultQoS = "utility"

// taskpolicy is macOS's tool that runs a program under a policy.
const taskpolicy = "/usr/sbin/taskpolicy"

// Check says what in r is not one of the values it takes.
func (r Resources) Check() error {
	switch r.QoS {
	case "", "utility", "background", "maintenance", "off":
	default:
		return fmt.Errorf("resources.qos %q must be utility, background, maintenance or off", r.QoS)
	}
	switch r.IO {
	case "", "throttle":
	default:
		return fmt.Errorf("resources.io %q must be throttle or left out", r.IO)
	}
	return nil
}

// Clamp is the QoS clamp r puts on the agent: "" for none.
func (r Resources) Clamp() string {
	switch r.QoS {
	case "":
		return DefaultQoS
	case "off":
		return ""
	}
	return r.QoS
}

// command is the program and arguments that start exe with args under r.
// Off macOS, where there is no taskpolicy (the tests run on Linux in CI),
// it is exe as it is.
func (r Resources) command(goos, exe string, args []string) (string, []string) {
	var policy []string
	if c := r.Clamp(); c != "" {
		policy = append(policy, "-c", c)
	}
	if r.IO != "" {
		policy = append(policy, "-d", r.IO)
	}
	if goos != "darwin" || len(policy) == 0 {
		return exe, args
	}
	return taskpolicy, append(append(policy, exe), args...)
}

// Command is the program and arguments that start exe with args under r
// on the system cage runs on.
func (r Resources) Command(exe string, args []string) (string, []string) {
	return r.command(runtime.GOOS, exe, args)
}
