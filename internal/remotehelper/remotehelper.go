// Package remotehelper is git-remote-cage: git calls it for pushes, and it
// replays the pushed commits through the GitHub API so that GitHub signs them
// (ADR-008, ADR-013). It is a part: it must not import harness packages (ADR-015).
package remotehelper

import (
	"fmt"
	"io"
)

// Name is the executable name git looks up for "cage::" URLs.
const Name = "git-remote-cage"

// Main runs the remote helper with the arguments git passes (remote name and URL).
func Main(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fmt.Fprintf(stderr, "%s: not implemented yet (Phase 4)\n", Name)
	return 1
}
