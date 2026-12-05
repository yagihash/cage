package agent

import (
	"bytes"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// defaultSkills are the skills cage ships: a role is given the ones its
// agent.yaml names (default_skills), and a skill of the project with the
// same name takes the place of one of these.
//
//go:embed skills
var defaultSkills embed.FS

// pluginDir is under Dir: the plugin that carries the role's skills. The
// agent cannot write there.
const pluginDir = "plugin"

// pluginName is the plugin's name, which prefixes its skills (cage:pr).
const pluginName = "cage"

var skillName = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

// maxSkillFile bounds one file of a skill: skills are prompts, not data.
const maxSkillFile = 256 << 10

// maxSkillFiles and maxSkillBytes bound all the files of the plugin: it is
// copied for every run.
const (
	maxSkillFiles = 200
	maxSkillBytes = 2 << 20
)

// pluginFiles collects the files of the role's plugin, as paths under the
// plugin directory: the skills named in defaults, then the project's
// skills in dir (a skill directory holding SKILL.md and what it refers
// to). dir may be empty or missing. Nothing but plain files and
// directories is taken: a skill is read by the agent as instructions, so a
// link out of its directory would be a way to put another file there.
func pluginFiles(defaults []string, dir string) (map[string][]byte, error) {
	skills := map[string]map[string][]byte{}
	for _, name := range defaults {
		if !skillName.MatchString(name) {
			return nil, fmt.Errorf("default_skills: %q must be lowercase letters, digits and hyphens", name)
		}
		files := map[string][]byte{}
		err := fs.WalkDir(defaultSkills, path.Join("skills", name), func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			b, err := defaultSkills.ReadFile(p)
			files[strings.TrimPrefix(p, path.Join("skills", name)+"/")] = b
			return err
		})
		if err != nil {
			return nil, fmt.Errorf("default_skills: no skill %q in cage", name)
		}
		skills[name] = files
	}
	if dir != "" {
		entries, err := os.ReadDir(dir)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), ".") || (!e.IsDir() && e.Type().IsRegular()) {
				continue // .DS_Store, .gitkeep, a README: not skills
			}
			if !skillName.MatchString(e.Name()) || !e.IsDir() {
				return nil, fmt.Errorf("%s: %q is not a skill directory (lowercase letters, digits and hyphens)", dir, e.Name())
			}
			files, err := readSkill(filepath.Join(dir, e.Name()))
			if err != nil {
				return nil, err
			}
			skills[e.Name()] = files // the project's takes the default's place
		}
	}
	if len(skills) == 0 {
		return nil, nil
	}
	out := map[string][]byte{
		filepath.Join(".claude-plugin", "plugin.json"): []byte(`{"name":"` + pluginName + `","description":"Skills of this cage project","version":"0.0.0"}` + "\n"),
	}
	for name, files := range skills {
		if _, ok := files["SKILL.md"]; !ok {
			return nil, fmt.Errorf("skill %q has no SKILL.md", name)
		}
		for rel, b := range files {
			out[filepath.Join("skills", name, filepath.FromSlash(rel))] = b
		}
	}
	n, total := 0, 0
	for _, b := range out {
		n++
		total += len(b)
	}
	if n > maxSkillFiles || total > maxSkillBytes {
		return nil, fmt.Errorf("the skills hold %d files and %d bytes; at most %d files and %d bytes", n, total, maxSkillFiles, maxSkillBytes)
	}
	return out, nil
}

// readSkill reads the files under one skill directory.
func readSkill(root string) (map[string][]byte, error) {
	files := map[string][]byte{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("%s is not a plain file", p)
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		if fi.Size() > maxSkillFile {
			return fmt.Errorf("%s is larger than %d bytes", p, maxSkillFile)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		files[filepath.ToSlash(rel)] = b
		return nil
	})
	return files, err
}

// writePlugin makes dir/plugin hold exactly files: a file that already
// has the content is left alone (a running agent may be reading the
// plugin), the others are written whole, and what an earlier run left that
// is not in files is removed.
func writePlugin(dir string, files map[string][]byte) error {
	root := filepath.Join(dir, pluginDir)
	if len(files) == 0 {
		return os.RemoveAll(root)
	}
	keep := map[string]bool{}
	for rel, b := range files {
		p := filepath.Join(root, rel)
		keep[p] = true
		if old, err := os.ReadFile(p); err == nil && bytes.Equal(old, b) {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			return err
		}
		if err := writeFile(p, b, 0o600); err != nil {
			return err
		}
	}
	var stale []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && !keep[p] {
			stale = append(stale, p)
		}
		return err
	})
	if err != nil {
		return err
	}
	sort.Strings(stale)
	for _, p := range stale {
		if err := os.Remove(p); err != nil {
			return err
		}
	}
	return nil
}
