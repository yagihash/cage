//go:build unix

package proxy

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// ownedByMe refuses a file or directory that another user owns: they could
// read the log through it, or swap what it points at.
func ownedByMe(fi fs.FileInfo) error {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return nil
	}
	if uid := os.Getuid(); int(st.Uid) != uid {
		return fmt.Errorf("owned by uid %d, not by this user (uid %d)", st.Uid, uid)
	}
	return nil
}

// safeAncestors refuses a directory under which another user could swap
// what dir resolves to: an ancestor that others can write to without the
// sticky bit, or one owned by someone other than this user and root.
func safeAncestors(dir string) error {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	me := os.Getuid()
	for p := filepath.Dir(dir); ; p = filepath.Dir(p) {
		fi, err := os.Stat(p)
		if err != nil {
			return err
		}
		if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) != me && st.Uid != 0 {
			return fmt.Errorf("%s is owned by uid %d, who could replace the access log's directory", p, st.Uid)
		}
		if fi.Mode().Perm()&0o022 != 0 && fi.Mode()&fs.ModeSticky == 0 {
			return fmt.Errorf("%s has mode %v; others could replace the access log's directory", p, fi.Mode())
		}
		if p == filepath.Dir(p) {
			return nil
		}
	}
}

// openLogFile opens path for appending, owner-only. O_NOFOLLOW refuses a
// symbolic link at open, rather than in a separate check that could race.
func openLogFile(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if errors.Is(err, syscall.ELOOP) {
		return nil, fmt.Errorf("%s is a symbolic link", path)
	}
	return f, err
}
