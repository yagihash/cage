// Package config reads the harness configuration: cages.yaml at the root of a
// cages repository, and cage.yaml in each project directory under it.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"

	"github.com/goccy/go-yaml"
)

const (
	// RootFile marks the root of a cages repository.
	RootFile = "cages.yaml"
	// ProjectFile holds the configuration of one project.
	ProjectFile = "cage.yaml"
)

// Root is the content of cages.yaml.
type Root struct {
	Version int `yaml:"version"`
}

// Project is the content of cage.yaml.
type Project struct {
	// Name identifies the project. It must equal the name of the project
	// directory, and it names the project's runtime data directory.
	Name string `yaml:"name"`
	// Repositories are the GitHub repositories the project works on, as owner/name.
	Repositories []string `yaml:"repositories"`
}

// Workspace is a project directory inside a cages repository.
type Workspace struct {
	RootDir    string
	ProjectDir string
	Root       Root
	Project    Project
}

var (
	namePattern = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	repoPattern = regexp.MustCompile(`^[A-Za-z0-9-]+/[A-Za-z0-9._-]+$`)
)

// Load reads the project in dir and the cages repository that contains it.
// dir must be a project directory: it holds cage.yaml, and its parent holds cages.yaml.
func Load(dir string) (*Workspace, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	var p Project
	if err := decodeFile(filepath.Join(dir, ProjectFile), &p); err != nil {
		return nil, err
	}
	rootDir := filepath.Dir(dir)
	var r Root
	if err := decodeFile(filepath.Join(rootDir, RootFile), &r); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%s is not directly under a cages repository: %s not found in %s", dir, RootFile, rootDir)
		}
		return nil, err
	}
	w := &Workspace{RootDir: rootDir, ProjectDir: dir, Root: r, Project: p}
	if err := w.validate(); err != nil {
		return nil, err
	}
	return w, nil
}

func (w *Workspace) validate() error {
	var errs []error
	if w.Root.Version != 1 {
		errs = append(errs, fmt.Errorf("%s: version must be 1, got %d", RootFile, w.Root.Version))
	}
	p := w.Project
	switch {
	case p.Name == "":
		errs = append(errs, fmt.Errorf("%s: name is required", ProjectFile))
	case !namePattern.MatchString(p.Name):
		errs = append(errs, fmt.Errorf("%s: name %q must be lowercase letters, digits and single hyphens", ProjectFile, p.Name))
	case p.Name != filepath.Base(w.ProjectDir):
		errs = append(errs, fmt.Errorf("%s: name %q must equal the directory name %q", ProjectFile, p.Name, filepath.Base(w.ProjectDir)))
	}
	if len(p.Repositories) == 0 {
		errs = append(errs, fmt.Errorf("%s: repositories must list at least one repository", ProjectFile))
	}
	seen := map[string]bool{}
	for _, r := range p.Repositories {
		if !repoPattern.MatchString(r) {
			errs = append(errs, fmt.Errorf("%s: repository %q must be owner/name", ProjectFile, r))
		}
		if seen[r] {
			errs = append(errs, fmt.Errorf("%s: repository %q is listed more than once", ProjectFile, r))
		}
		seen[r] = true
	}
	return errors.Join(errs...)
}

// decodeFile decodes a YAML file into v and rejects fields that v does not have.
func decodeFile(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := yaml.NewDecoder(bytes.NewReader(b), yaml.DisallowUnknownField()).Decode(v); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}
