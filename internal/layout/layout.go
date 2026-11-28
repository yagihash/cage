// Package layout decides where a project's runtime data lives. Runtime data
// stays out of git (ADR-010) and is split into what agents must not see and
// what they use (ADR-012).
package layout

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// Layout is the runtime data directory of one project.
type Layout struct {
	Base string
}

// Root returns $XDG_DATA_HOME/cage, or ~/.local/share/cage when
// XDG_DATA_HOME is not set. It holds what the whole machine shares (keys/)
// and each project's runtime data (projects/<project>/).
func Root() (string, error) {
	data := os.Getenv("XDG_DATA_HOME")
	if data == "" || !filepath.IsAbs(data) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		data = filepath.Join(home, ".local", "share")
	}
	return filepath.Join(data, "cage"), nil
}

// Keys returns the directory of the machine's Secure Enclave key blobs. It is
// hidden from agents (ADR-004).
func Keys() (string, error) {
	root, err := Root()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, "keys"), nil
}

// For returns the layout of project under Root()/projects.
func For(project string) (Layout, error) {
	root, err := Root()
	if err != nil {
		return Layout{}, err
	}
	return Layout{Base: filepath.Join(root, "projects", project)}, nil
}

// Hidden from agents.
func (l Layout) CA() string    { return filepath.Join(l.Base, "ca") }
func (l Layout) Logs() string  { return filepath.Join(l.Base, "logs") }
func (l Layout) State() string { return filepath.Join(l.Base, "state") }

// Used by agents: their git config and hooks, toolchains and caches.
func (l Layout) Agent() string { return filepath.Join(l.Base, "agent") }

// Clones and worktrees of the target repositories.
func (l Layout) Repos() string     { return filepath.Join(l.Base, "repos") }
func (l Layout) Worktrees() string { return filepath.Join(l.Base, "worktrees") }

func (l Layout) dirs() []string {
	return []string{l.Base, l.CA(), l.Logs(), l.State(), l.Agent(), l.Repos(), l.Worktrees()}
}

// Ensure creates the directories, readable only by the user. It refuses an
// existing directory that others can read or write, rather than loosening or
// silently tightening what someone set up.
func (l Layout) Ensure() error {
	var errs []error
	for _, d := range l.dirs() {
		errs = append(errs, EnsurePrivateDir(d))
	}
	return errors.Join(errs...)
}

// EnsurePrivateDir creates dir and its parents with mode 0700, and refuses an
// existing dir that is not a directory or that others can read or write.
func EnsurePrivateDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	fi, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s is not a directory", dir)
	}
	if perm := fi.Mode().Perm(); perm&0o077 != 0 {
		return fmt.Errorf("%s has mode %v; it must be accessible only by its owner (chmod 700)", dir, fs.FileMode(perm))
	}
	return nil
}
