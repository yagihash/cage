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

func TestEnsureRefusesALooseProjectsDirectory(t *testing.T) {
	data := t.TempDir()
	t.Setenv("XDG_DATA_HOME", data)
	l, err := For("rivus")
	if err != nil {
		t.Fatal(err)
	}
	projects := filepath.Dir(l.Base)
	if err := os.MkdirAll(projects, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(projects, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := l.Ensure(); err == nil || !strings.Contains(err.Error(), projects) {
		t.Errorf("Ensure error = %v, want a refusal of %s", err, projects)
	}
	if _, err := os.Stat(l.Base); err == nil {
		t.Errorf("Ensure made %s inside the refused directory", l.Base)
	}
}

func TestFollowUpsIsUnderState(t *testing.T) {
	l := Layout{Base: "/b"}
	if got := l.FollowUps(); got != filepath.Join(l.State(), "follow-ups.jsonl") {
		t.Errorf("FollowUps = %q", got)
	}
}

func TestNoticesIsUnderState(t *testing.T) {
	l := Layout{Base: "/b"}
	if got := l.Notices(); got != filepath.Join(l.State(), "notices.jsonl") {
		t.Errorf("Notices = %q", got)
	}
}
