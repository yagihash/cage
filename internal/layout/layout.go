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
	"syscall"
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

// EnsurePrivateDir creates dir and its parents with mode 0700, then checks
// it with CheckPrivateDir.
func EnsurePrivateDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return CheckPrivateDir(dir)
}

// CheckPrivateDir refuses dir unless it is a directory that the user owns and
// that others cannot read or write. It creates nothing.
func CheckPrivateDir(dir string) error {
	fi, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s is not a directory", dir)
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Getuid() {
		return fmt.Errorf("%s is owned by uid %d, not by you", dir, st.Uid)
	}
	if perm := fi.Mode().Perm(); perm&0o077 != 0 {
		return fmt.Errorf("%s has mode %v; it must be accessible only by its owner (chmod 700)", dir, fs.FileMode(perm))
	}
	return nil
}

// CheckRoot refuses Root() when the user does not own it or others can
// write to it: another user could then swap keys/ or projects/ for their own.
// A missing Root() passes; it is created with mode 0700.
func CheckRoot() error {
	root, err := Root()
	if err != nil {
		return err
	}
	fi, err := os.Stat(root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Getuid() {
		return fmt.Errorf("%s is owned by uid %d, not by you", root, st.Uid)
	}
	if perm := fi.Mode().Perm(); perm&0o022 != 0 {
		return fmt.Errorf("%s has mode %v; others must not be able to write to it (chmod go-w)", root, fs.FileMode(perm))
	}
	return nil
}

// CheckNotInOldPlace refuses to start project when its runtime data is still
// in Root()/<project>, where it lived before projects/ (ADR-021). Starting
// would silently begin with empty directories and a new CA.
func CheckNotInOldPlace(project string) error {
	root, err := Root()
	if err != nil {
		return err
	}
	old := filepath.Join(root, project)
	// Root()/projects is the parent of every project in the new layout: a
	// project named ca, state or repos there looks the same as old data of
	// a project named projects, so that one name goes unchecked. Root()/keys
	// never holds ca, state or repos in the new layout, so it is checked.
	if project == "projects" {
		return nil
	}
	for _, sub := range []string{"ca", "state", "repos"} {
		if fi, err := os.Stat(filepath.Join(old, sub)); err == nil && fi.IsDir() {
			l, err := For(project)
			if err != nil {
				return err
			}
			return fmt.Errorf("the runtime data of %s is in %s, the old place; move it with: mkdir -p %s && mv %s %s",
				project, old, filepath.Dir(l.Base), old, l.Base)
		}
	}
	return nil
}
