package agent

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

// Homebrew's var has the data of the user's services, and /dev their
// terminals: Bash needs /dev, in the sandbox, and the Read tool does not.
func TestWhatOfTheSystemIsNotOpened(t *testing.T) {
	c, p := setup(t, "proxy: proxy.yaml\nworktree: work\n")
	l, err := Plan(c, p, "dev", "/private/tmp/cage.1", nil)
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		Sandbox struct {
			Filesystem struct{ AllowRead []string } `json:"filesystem"`
		} `json:"sandbox"`
		Permissions struct{ Allow []string } `json:"permissions"`
	}
	if err := json.Unmarshal(l.Settings, &s); err != nil {
		t.Fatal(err)
	}
	opens := func(p string) bool {
		return slices.ContainsFunc(s.Sandbox.Filesystem.AllowRead, func(a string) bool { return within(p, a) })
	}
	for _, p := range []string{"/dev/null", "/opt/homebrew/bin/git", "/opt/homebrew/Cellar/git/2/bin/git", "/opt/homebrew/etc/openssl@3/cert.pem", "/usr/bin/true"} {
		if !opens(p) {
			t.Errorf("the sandbox does not open %s", p)
		}
	}
	if opens("/opt/homebrew/var/postgresql@16") {
		t.Error("the sandbox opens Homebrew's var")
	}
	for _, r := range s.Permissions.Allow {
		if strings.HasPrefix(r, "Read(//dev/") || r == "Read(//opt/homebrew/**)" || strings.HasPrefix(r, "Read(//opt/homebrew/var") {
			t.Errorf("the Read tool has %s", r)
		}
	}
}
