package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeWorkspace(t *testing.T, root, project string) string {
	t.Helper()
	base := t.TempDir()
	if root != "" {
		if err := os.WriteFile(filepath.Join(base, RootFile), []byte(root), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	dir := filepath.Join(base, "rivus")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ProjectFile), []byte(project), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestLoad(t *testing.T) {
	dir := writeWorkspace(t, "version: 1\n", "name: rivus\nrepositories:\n  - yagihash/rivus\n  - yagihash/rivus-action\n")
	w, err := Load(dir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if w.Project.Name != "rivus" || len(w.Project.Repositories) != 2 {
		t.Errorf("unexpected project: %+v", w.Project)
	}
	if w.RootDir != filepath.Dir(dir) || w.ProjectDir != dir {
		t.Errorf("unexpected dirs: root=%s project=%s", w.RootDir, w.ProjectDir)
	}
}

func TestLoadErrors(t *testing.T) {
	tests := []struct {
		name, root, project, want string
	}{
		{"no cages.yaml", "", "name: rivus\nrepositories: [yagihash/rivus]\n", "not directly under a cages repository"},
		{"unknown root field", "version: 1\nextra: true\n", "name: rivus\nrepositories: [yagihash/rivus]\n", "extra"},
		{"wrong version", "version: 2\n", "name: rivus\nrepositories: [yagihash/rivus]\n", "version must be 1"},
		{"unknown project field", "version: 1\n", "name: rivus\nrepositories: [yagihash/rivus]\nrepos: []\n", "repos"},
		{"missing name", "version: 1\n", "repositories: [yagihash/rivus]\n", "name is required"},
		{"bad name", "version: 1\n", "name: Rivus\nrepositories: [yagihash/rivus]\n", "lowercase"},
		{"name differs from directory", "version: 1\n", "name: other\nrepositories: [yagihash/rivus]\n", "must equal the directory name"},
		{"no repositories", "version: 1\n", "name: rivus\n", "at least one repository"},
		{"bad repository", "version: 1\n", "name: rivus\nrepositories: [rivus]\n", "must be owner/name"},
		{"duplicate repository", "version: 1\n", "name: rivus\nrepositories: [yagihash/rivus, yagihash/rivus]\n", "more than once"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Load(writeWorkspace(t, tt.root, tt.project))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("Load error = %v, want it to contain %q", err, tt.want)
			}
		})
	}
}

func TestLoadNotAProject(t *testing.T) {
	if _, err := Load(t.TempDir()); err == nil {
		t.Error("Load of a directory without cage.yaml succeeded")
	}
}
