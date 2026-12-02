package agent

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// restoreModes makes the directories under root writable again, so that
// t.TempDir can remove them when RemoveAll fails.
func restoreModes(t *testing.T, root string) {
	t.Cleanup(func() {
		filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
			if err == nil && d.IsDir() {
				os.Chmod(p, 0o755)
			}
			return nil
		})
	})
}

func skipAsRoot(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root removes read-only directories anyway")
	}
}

func TestRemoveAllRemovesReadOnlyDirectories(t *testing.T) {
	skipAsRoot(t)
	root := filepath.Join(t.TempDir(), "task")
	restoreModes(t, root)
	dir := filepath.Join(root, "go", "pkg", "mod", "x@v1")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), nil, 0o444); err != nil {
		t.Fatal(err)
	}
	// Like Go's module cache: read-only files in read-only directories.
	for _, d := range []string{dir, filepath.Dir(dir)} {
		if err := os.Chmod(d, 0o555); err != nil {
			t.Fatal(err)
		}
	}
	if err := RemoveAll(root); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(root); !os.IsNotExist(err) {
		t.Fatalf("%s is still there: %v", root, err)
	}
}

func TestRemoveAllRemovesUnreadableDirectories(t *testing.T) {
	skipAsRoot(t)
	if runtime.GOOS == "linux" {
		t.Skip("Linux's fchmodat cannot refuse a link, so an unreadable directory stays")
	}
	root := filepath.Join(t.TempDir(), "task")
	restoreModes(t, root)
	dir := filepath.Join(root, "a")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "f"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0); err != nil {
		t.Fatal(err)
	}
	if err := RemoveAll(root); err != nil {
		t.Fatal(err)
	}
}

func TestRemoveAllFollowsNoLink(t *testing.T) {
	skipAsRoot(t)
	tmp := t.TempDir()
	outside := filepath.Join(tmp, "outside")
	if err := os.MkdirAll(filepath.Join(outside, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	restoreModes(t, outside)
	if err := os.Chmod(filepath.Join(outside, "sub"), 0o555); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(tmp, "task")
	restoreModes(t, root)
	ro := filepath.Join(root, "ro")
	if err := os.MkdirAll(ro, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ro, "f"), nil, 0o444); err != nil {
		t.Fatal(err)
	}
	// A link to a directory, and one partway down a path: through
	// root/up/sub, a walk by path would reach outside/sub.
	if err := os.Symlink(filepath.Join(outside, "sub"), filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "up")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(ro, 0o555); err != nil {
		t.Fatal(err)
	}
	if err := RemoveAll(root); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(root); !os.IsNotExist(err) {
		t.Fatalf("%s is still there: %v", root, err)
	}
	fi, err := os.Stat(filepath.Join(outside, "sub"))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o555 {
		t.Errorf("the link's target became %v", fi.Mode().Perm())
	}
}
