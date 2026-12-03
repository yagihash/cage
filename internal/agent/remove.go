package agent

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// RemoveAll removes path like os.RemoveAll, also when directories in it
// cannot be read or written: Go writes its module cache read-only (unless
// -modcacherw, which an agent's command can override), and a file cannot be
// removed from a directory without write permission. Like go clean
// -modcache, it then gives the owner full permission on the directories and
// tries again. What it removes may be an agent's, which is not trusted: it
// walks the tree through descriptors, each opened from its parent's without
// following a link, so a link put anywhere in the tree is never followed.
func RemoveAll(path string) error {
	err := os.RemoveAll(path)
	if err == nil || !errors.Is(err, fs.ErrPermission) {
		return err
	}
	parent, err := unix.Open(filepath.Dir(path), unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err == nil {
		makeWritableAt(parent, filepath.Base(path))
		unix.Close(parent)
	}
	return os.RemoveAll(path)
}

// makeWritableAt gives the owner full permission on the directory name in
// the directory parent, and on the directories below it. What fails is
// left: the second removal reports it.
func makeWritableAt(parent int, name string) {
	var st unix.Stat_t
	if unix.Fstatat(parent, name, &st, unix.AT_SYMLINK_NOFOLLOW) != nil || st.Mode&unix.S_IFMT != unix.S_IFDIR {
		return
	}
	if st.Mode&0o700 != 0o700 {
		chmodDirAt(parent, name, uint32(st.Mode&0o7777|0o700))
	}
	fd, err := unix.Openat(parent, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return
	}
	f := os.NewFile(uintptr(fd), name)
	defer f.Close()
	entries, _ := f.ReadDir(-1)
	for _, e := range entries {
		if e.IsDir() {
			makeWritableAt(fd, e.Name())
		}
	}
}

// chmodDirAt changes the mode of the directory name in parent without
// following a link. Where fchmodat cannot refuse a link (Linux), it changes
// the mode through a descriptor of the directory instead, which needs it to
// be readable; then the fstatat before has checked it is no link.
func chmodDirAt(parent int, name string, mode uint32) {
	err := unix.Fchmodat(parent, name, mode, unix.AT_SYMLINK_NOFOLLOW)
	if !errors.Is(err, unix.EOPNOTSUPP) && !errors.Is(err, unix.ENOTSUP) {
		return
	}
	fd, err := unix.Openat(parent, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return
	}
	unix.Fchmod(fd, mode)
	unix.Close(fd)
}
