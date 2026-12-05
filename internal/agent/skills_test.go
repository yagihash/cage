package agent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func writeSkill(t *testing.T, dir, name, body string) {
	t.Helper()
	d := filepath.Join(dir, name)
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d, "SKILL.md"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestPluginFilesGiveTheDefaultAndTheProjectsSkills(t *testing.T) {
	dir := t.TempDir()
	writeSkill(t, dir, "extra", "---\nname: extra\n---\nhi\n")
	files, err := pluginFiles([]string{"pr"}, dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{".claude-plugin/plugin.json", "skills/pr/SKILL.md", "skills/extra/SKILL.md"} {
		if _, ok := files[filepath.FromSlash(p)]; !ok {
			t.Errorf("no %s in %v", p, keys(files))
		}
	}
	// The project's skill of the same name takes the default's place.
	writeSkill(t, dir, "pr", "mine\n")
	files, err = pluginFiles([]string{"pr"}, dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(files[filepath.Join("skills", "pr", "SKILL.md")]); got != "mine\n" {
		t.Errorf("pr skill = %q, want the project's", got)
	}
}

func TestPluginFilesWithNoSkillsIsNoPlugin(t *testing.T) {
	for _, dir := range []string{"", filepath.Join(t.TempDir(), "missing")} {
		files, err := pluginFiles(nil, dir)
		if err != nil || files != nil {
			t.Errorf("dir %q: %v, %v; want none", dir, keys(files), err)
		}
	}
}

func TestPluginFilesRefuse(t *testing.T) {
	bad := func(name string, setup func(dir string), defaults ...string) {
		t.Helper()
		dir := t.TempDir()
		setup(dir)
		if _, err := pluginFiles(defaults, dir); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	bad("a name that is no skill's", func(dir string) { writeSkill(t, dir, "Bad_Name", "x") })
	bad("a skill without SKILL.md", func(dir string) { os.MkdirAll(filepath.Join(dir, "empty"), 0o755) })
	bad("a link out of a skill", func(dir string) {
		writeSkill(t, dir, "s", "x")
		os.Symlink("/etc/hosts", filepath.Join(dir, "s", "link.md"))
	})
	bad("a file too large", func(dir string) {
		writeSkill(t, dir, "s", strings.Repeat("x", maxSkillFile+1))
	})
	bad("a default skill cage does not ship", func(string) {}, "nope")
	bad("a default skill with a bad name", func(string) {}, "../x")
}

func TestPlanPassesThePluginDirAndWriteMakesIt(t *testing.T) {
	skills := t.TempDir()
	writeSkill(t, skills, "extra", "---\nname: extra\n---\nhi\n")
	c, p := setup(t, "proxy: proxy.yaml\nworktree: work\nskills: "+skills+"\ndefault_skills: [pr]\n")
	l, err := Plan(c, p, "dev", "/private/tmp/cage.1", nil)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.Index(l.Args, "--plugin-dir")
	if i < 0 || l.Args[i+1] != filepath.Join(l.Dir, pluginDir) {
		t.Fatalf("args = %v; want --plugin-dir %s", l.Args, filepath.Join(l.Dir, pluginDir))
	}
	if err := Write(l); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"skills/pr/SKILL.md", "skills/extra/SKILL.md", ".claude-plugin/plugin.json"} {
		if _, err := os.Stat(filepath.Join(l.Dir, pluginDir, filepath.FromSlash(p))); err != nil {
			t.Error(err)
		}
	}
	// A skill taken away is gone at the next write.
	os.RemoveAll(filepath.Join(skills, "extra"))
	l, err = Plan(c, p, "dev", "/private/tmp/cage.1", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := Write(l); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(l.Dir, pluginDir, "skills", "extra", "SKILL.md")); err == nil {
		t.Error("a skill the project took away is still in the plugin")
	}
}

func TestPlanWithoutSkillsPassesNoPlugin(t *testing.T) {
	c, p := setup(t, "proxy: proxy.yaml\nworktree: work\n")
	l, err := Plan(c, p, "dev", "/private/tmp/cage.1", nil)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(l.Args, "--plugin-dir") || l.Plugin != nil {
		t.Errorf("args = %v, plugin = %v; want none", l.Args, keys(l.Plugin))
	}
}

func keys(m map[string][]byte) []string {
	var ks []string
	for k := range m {
		ks = append(ks, k)
	}
	slices.Sort(ks)
	return ks
}

func TestPluginFilesSkipDotFilesAndPlainFiles(t *testing.T) {
	dir := t.TempDir()
	writeSkill(t, dir, "s", "x")
	os.WriteFile(filepath.Join(dir, ".DS_Store"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(dir, "README.md"), []byte("x"), 0o644)
	files, err := pluginFiles(nil, dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := files[filepath.Join("skills", "s", "SKILL.md")]; !ok || len(files) != 2 {
		t.Errorf("files = %v", keys(files))
	}
}

func TestPluginFilesAreBounded(t *testing.T) {
	dir := t.TempDir()
	writeSkill(t, dir, "s", "x")
	for i := 0; i < maxSkillFiles; i++ {
		os.WriteFile(filepath.Join(dir, "s", "f"+strconv.Itoa(i)), []byte("x"), 0o644)
	}
	if _, err := pluginFiles(nil, dir); err == nil {
		t.Error("too many files accepted")
	}
}

func TestLoadConfigRefusesABadSkillsDir(t *testing.T) {
	skills := t.TempDir()
	writeSkill(t, skills, "Bad", "x")
	dir := t.TempDir()
	path := filepath.Join(dir, "agent.yaml")
	os.WriteFile(path, []byte("proxy: proxy.yaml\nworktree: work\nskills: "+skills+"\n"), 0o600)
	if _, err := LoadConfig(path); err == nil {
		t.Error("a skills directory with a bad name was accepted")
	}
}

func TestThePluginIsReadableAndNotWritable(t *testing.T) {
	c, p := setup(t, "proxy: proxy.yaml\nworktree: work\ndefault_skills: [pr]\n")
	l, err := Plan(c, p, "dev", "/private/tmp/cage.1", nil)
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		Sandbox struct {
			Filesystem struct{ AllowRead, AllowWrite []string }
		}
	}
	if err := json.Unmarshal(l.Settings, &s); err != nil {
		t.Fatal(err)
	}
	plugin := filepath.Join(l.Dir, pluginDir)
	if !slices.Contains(s.Sandbox.Filesystem.AllowRead, plugin) || slices.Contains(s.Sandbox.Filesystem.AllowWrite, plugin) {
		t.Errorf("allowRead %v, allowWrite %v; want the plugin in the first only", s.Sandbox.Filesystem.AllowRead, s.Sandbox.Filesystem.AllowWrite)
	}
}
