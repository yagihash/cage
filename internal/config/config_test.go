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

// The smallest valid cages.yaml and the head of a valid cage.yaml.
const (
	validRoot = "version: 1\ngithub:\n  issuer: https://example.github.io/cages\n  user: alice\n  apps: {developer: a-dev, reviewer: a-review, gate: a-gate}\n"
	agents    = "developer: {port: 18201}\nreviewer: {port: 18202}\n"
)

func TestLoad(t *testing.T) {
	dir := writeWorkspace(t, validRoot, "name: rivus\nrepositories:\n  - yagihash/rivus\n  - yagihash/rivus-action\n"+agents)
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
		{"no cages.yaml", "", "name: rivus\nrepositories: [yagihash/rivus]\n" + agents, "not directly under a cages repository"},
		{"unknown root field", validRoot + "extra: true\n", "name: rivus\nrepositories: [yagihash/rivus]\n" + agents, "extra"},
		{"wrong version", strings.Replace(validRoot, "version: 1", "version: 2", 1), "name: rivus\nrepositories: [yagihash/rivus]\n" + agents, "version must be 1"},
		{"unknown project field", validRoot, "name: rivus\nrepositories: [yagihash/rivus]\nrepos: []\n" + agents, "repos"},
		{"missing name", validRoot, "repositories: [yagihash/rivus]\n" + agents, "name is required"},
		{"bad name", validRoot, "name: Rivus\nrepositories: [yagihash/rivus]\n" + agents, "lowercase"},
		{"name differs from directory", validRoot, "name: other\nrepositories: [yagihash/rivus]\n" + agents, "must equal the directory name"},
		{"no repositories", validRoot, "name: rivus\n" + agents, "at least one repository"},
		{"bad repository", validRoot, "name: rivus\nrepositories: [rivus]\n" + agents, "must be owner/name"},
		{"no issuer", "version: 1\ngithub: {user: alice, apps: {developer: a, reviewer: b, gate: c}}\n", "name: rivus\nrepositories: [yagihash/rivus]\n" + agents, "github.issuer"},
		{"bot user", strings.Replace(validRoot, "user: alice", "user: alice[bot]", 1), "name: rivus\nrepositories: [yagihash/rivus]\n" + agents, "github.user"},
		{"no gate app", strings.Replace(validRoot, ", gate: a-gate", "", 1), "name: rivus\nrepositories: [yagihash/rivus]\n" + agents, "github.apps.gate"},
		{"no ports", validRoot, "name: rivus\nrepositories: [yagihash/rivus]\n", "developer.port"},
		{"same ports", validRoot, "name: rivus\nrepositories: [yagihash/rivus]\ndeveloper: {port: 18201}\nreviewer: {port: 18201}\n", "must differ"},
		{"negative parallel", validRoot, "name: rivus\nrepositories: [yagihash/rivus]\ndeveloper: {port: 18201, parallel: -1}\nreviewer: {port: 18202}\n", "developer.parallel"},
		{"owner starts with a hyphen", validRoot, "name: rivus\nrepositories: [-acme/rivus]\n" + agents, "must be owner/name"},
		{"reviewer parallel 0", validRoot, "name: rivus\nrepositories: [yagihash/rivus]\ndeveloper: {port: 18201}\nreviewer: {port: 18202, parallel: 0}\n", "reviewer.parallel 0 must be 1"},
		{"duplicate repository", validRoot, "name: rivus\nrepositories: [yagihash/rivus, yagihash/rivus]\n" + agents, "more than once"},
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
