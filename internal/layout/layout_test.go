package layout

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestForUsesXDGDataHome(t *testing.T) {
	data := t.TempDir()
	t.Setenv("XDG_DATA_HOME", data)
	l, err := For("rivus")
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(data, "cage", "projects", "rivus"); l.Base != want {
		t.Errorf("Base = %s, want %s", l.Base, want)
	}
}

func TestForFallsBackToHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", "relative/path") // not absolute: ignored, as the XDG spec says
	l, err := For("rivus")
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(home, ".local", "share", "cage", "projects", "rivus"); l.Base != want {
		t.Errorf("Base = %s, want %s", l.Base, want)
	}
}

func TestEnsure(t *testing.T) {
	l := Layout{Base: filepath.Join(t.TempDir(), "cage", "rivus")}
	if err := l.Ensure(); err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	for _, d := range l.dirs() {
		fi, err := os.Stat(d)
		if err != nil {
			t.Fatal(err)
		}
		if perm := fi.Mode().Perm(); perm != 0o700 {
			t.Errorf("%s has mode %v, want 0700", d, perm)
		}
	}
	if err := l.Ensure(); err != nil {
		t.Errorf("second Ensure: %v", err)
	}
}

func TestEnsureRefusesLooseDirectory(t *testing.T) {
	l := Layout{Base: filepath.Join(t.TempDir(), "rivus")}
	if err := os.MkdirAll(l.Logs(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(l.Logs(), 0o755); err != nil {
		t.Fatal(err)
	}
	err := l.Ensure()
	if err == nil || !strings.Contains(err.Error(), "accessible only by its owner") {
		t.Errorf("Ensure error = %v, want a refusal of the loose directory", err)
	}
}

func TestKeysIsBesideTheProjects(t *testing.T) {
	data := t.TempDir()
	t.Setenv("XDG_DATA_HOME", data)
	keys, err := Keys()
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(data, "cage", "keys"); keys != want {
		t.Errorf("Keys() = %s, want %s", keys, want)
	}
	// A project named keys must not share the key directory.
	l, err := For("keys")
	if err != nil {
		t.Fatal(err)
	}
	if l.Base == keys || strings.HasPrefix(keys, l.Base+string(filepath.Separator)) {
		t.Errorf("project keys at %s overlaps the key directory %s", l.Base, keys)
	}
}

func TestEnsurePrivateDirRefusesAFile(t *testing.T) {
	f := filepath.Join(t.TempDir(), "keys")
	if err := os.WriteFile(f, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := EnsurePrivateDir(f); err == nil {
		t.Error("EnsurePrivateDir accepted a file")
	}
}

func TestCheckPrivateDirCreatesNothing(t *testing.T) {
	d := filepath.Join(t.TempDir(), "keys")
	if err := CheckPrivateDir(d); err == nil {
		t.Error("CheckPrivateDir accepted a missing directory")
	}
	if _, err := os.Stat(d); err == nil {
		t.Error("CheckPrivateDir created the directory")
	}
}

func TestCheckNotInOldPlace(t *testing.T) {
	data := t.TempDir()
	t.Setenv("XDG_DATA_HOME", data)
	if err := CheckNotInOldPlace("rivus"); err != nil {
		t.Errorf("no old data: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(data, "cage", "rivus", "ca"), 0o700); err != nil {
		t.Fatal(err)
	}
	err := CheckNotInOldPlace("rivus")
	if err == nil || !strings.Contains(err.Error(), filepath.Join(data, "cage", "projects", "rivus")) {
		t.Errorf("old data: error = %v, want how to move it", err)
	}
	// keys/ with only key blobs is not old project data; keys/ca is.
	if err := os.MkdirAll(filepath.Join(data, "cage", "keys"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := CheckNotInOldPlace("keys"); err != nil {
		t.Errorf("keys: %v", err)
	}
	if err := os.Mkdir(filepath.Join(data, "cage", "keys", "ca"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := CheckNotInOldPlace("keys"); err == nil {
		t.Error("old data of a project named keys was not found")
	}
}

func TestCheckNotInOldPlaceSkipsTheNewLayout(t *testing.T) {
	data := t.TempDir()
	t.Setenv("XDG_DATA_HOME", data)
	// A project named state lives in projects/state, which looks like old data of a project named projects.
	if err := os.MkdirAll(filepath.Join(data, "cage", "projects", "state"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := CheckNotInOldPlace("projects"); err != nil {
		t.Errorf("projects: %v", err)
	}
}

func TestCheckRoot(t *testing.T) {
	data := t.TempDir()
	t.Setenv("XDG_DATA_HOME", data)
	if err := CheckRoot(); err != nil {
		t.Errorf("missing root: %v", err)
	}
	root := filepath.Join(data, "cage")
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := CheckRoot(); err != nil {
		t.Errorf("0755 root: %v", err)
	}
	if err := os.Chmod(root, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := CheckRoot(); err == nil || !strings.Contains(err.Error(), "others must not be able to write") {
		t.Errorf("0777 root: error = %v", err)
	}
}
