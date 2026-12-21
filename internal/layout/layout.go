// Package layout decides where a project's runtime data lives. Runtime data
// stays out of git and is split into what agents must not see and
// what they use.
package layout

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"

	"github.com/yagihash/cage/internal/notice"
	"github.com/yagihash/cage/internal/usage"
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
// hidden from agents.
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

// FollowUps is the file (JSON lines) where cage review appends the
// reviewer's follow-ups. It is under State(), so hidden from agents.
func (l Layout) FollowUps() string { return filepath.Join(l.State(), "follow-ups.jsonl") }

// Notices is the file (JSON lines) where cage dispatch, gate and review append what the
// operator is to be told. It is under State(), so hidden from agents.
func (l Layout) Notices() string { return filepath.Join(l.State(), notice.File) }

// Usage is the file (JSON lines) where each agent's run appends the tokens
// and the cost it used. It is under State(), so hidden from agents.
func (l Layout) Usage() string { return usage.Path(l.State()) }

// Used by agents: their git config and hooks, toolchains and caches.
func (l Layout) Agent() string { return filepath.Join(l.Base, "agent") }

// The target repositories' base clones, and each task's working clone
// (git clone --shared from the base), under Worktrees.
func (l Layout) Repos() string     { return filepath.Join(l.Base, "repos") }
func (l Layout) Worktrees() string { return filepath.Join(l.Base, "worktrees") }

func (l Layout) dirs() []string {
	// The parent (Root()/projects) first: another user who could write to
	// it could swap the project's directory for their own.
	return []string{filepath.Dir(l.Base), l.Base, l.CA(), l.Logs(), l.State(), l.Agent(), l.Repos(), l.Worktrees()}
}

// Ensure creates the directories, readable only by the user. It refuses an
// existing directory that others can read or write, rather than loosening or
// silently tightening what someone set up.
func (l Layout) Ensure() error {
	// Stop at the first directory refused: nothing is made inside a
	// directory that is not safe, and the parents come first in dirs().
	for _, d := range l.dirs() {
		if err := EnsurePrivateDir(d); err != nil {
			return err
		}
	}
	return nil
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
