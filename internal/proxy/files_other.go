//go:build !unix

package proxy

import (
	"fmt"
	"io/fs"
	"os"
)

// cage runs on macOS (ADR-004); elsewhere, file ownership is not checked.
func ownedByMe(fs.FileInfo) error { return nil }

func safeAncestors(string) error { return nil }

func openLogFile(path string) (*os.File, error) {
	if fi, err := os.Lstat(path); err == nil && fi.Mode()&fs.ModeSymlink != 0 {
		return nil, fmt.Errorf("%s is a symbolic link", path)
	}
	return os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
}
