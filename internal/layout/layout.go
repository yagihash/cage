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

// For returns the layout of project under $XDG_DATA_HOME/cage, or
// ~/.local/share/cage when XDG_DATA_HOME is not set.
func For(project string) (Layout, error) {
	data := os.Getenv("XDG_DATA_HOME")
	if data == "" || !filepath.IsAbs(data) {
		home, err := os.UserHomeDir()
		if err != nil {
			return Layout{}, err
		}
		data = filepath.Join(home, ".local", "share")
	}
	return Layout{Base: filepath.Join(data, "cage", project)}, nil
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
		if err := os.MkdirAll(d, 0o700); err != nil {
			errs = append(errs, err)
			continue
		}
		fi, err := os.Stat(d)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if !fi.IsDir() {
			errs = append(errs, fmt.Errorf("%s is not a directory", d))
			continue
		}
		if perm := fi.Mode().Perm(); perm&0o077 != 0 {
			errs = append(errs, fmt.Errorf("%s has mode %v; it must be accessible only by its owner (chmod 700)", d, fs.FileMode(perm)))
		}
	}
	return errors.Join(errs...)
}
