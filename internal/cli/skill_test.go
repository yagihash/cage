package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeSkill(t *testing.T, front string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "SKILL.md")
	if err := os.WriteFile(p, []byte(front+"# body\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func installed(ref string) string {
	return "---\nname: cage-ops-setup\ndescription: d\nmetadata:\n    github-path: skills/cage-ops-setup\n    github-ref: " + ref + "\n    github-repo: https://github.com/yagihash/cage\n---\n"
}

func TestSkillCheck(t *testing.T) {
	old := Version
	t.Cleanup(func() { Version = old })
	for _, c := range []struct {
		name, cage, front string
		code              int
		want              string
	}{
		{"same", "0.3.0", installed("refs/tags/v0.3.0"), 0, "ok: skill v0.3.0, cage v0.3.0"},
		{"patch differs", "0.3.2", installed("refs/tags/v0.3.0"), 0, "ok: skill v0.3.0, cage v0.3.2"},
		{"old skill", "0.4.1", installed("refs/tags/v0.3.5"), 10, "gh skill install yagihash/cage cage-ops-setup --pin v0.4.1 --force"},
		{"old cage", "0.3.0", installed("refs/tags/v0.4.0"), 10, "brew upgrade cage"},
		{"major differs", "1.3.0", installed("refs/tags/v0.3.0"), 10, "mismatch"},
		{"a branch", "0.3.0", installed("refs/heads/main"), 11, "not installed from a release"},
		{"a dev cage", "dev", installed("refs/tags/v0.3.0"), 11, "cage dev is not a release"},
		{"no metadata", "0.3.0", "---\nname: cage-ops-setup\ndescription: d\n---\n", 11, "not installed with gh skill"},
		{"CRLF", "0.3.0", strings.ReplaceAll(installed("refs/tags/v0.3.0"), "\n", "\r\n"), 0, "ok"},
	} {
		t.Run(c.name, func(t *testing.T) {
			Version = c.cage
			p := writeSkill(t, c.front)
			env, out, errb := testEnv(filepath.Dir(p))
			code := Main(context.Background(), []string{"cage", "skill", "check", "SKILL.md"}, env)
			lines := strings.Split(strings.TrimSpace(out.String()), "\n")
			if code != c.code || len(lines) != 1 || !strings.Contains(lines[0], c.want) {
				t.Errorf("code %d, stdout %q, stderr %q; want %d with %q", code, out.String(), errb.String(), c.code, c.want)
			}
		})
	}
}

// What cannot be read is an error, never 0 or "cannot tell": a skill goes on
// after those only.
func TestSkillCheckErrors(t *testing.T) {
	old := Version
	t.Cleanup(func() { Version = old })
	Version = "0.3.0"
	for _, c := range []struct {
		name  string
		args  []string
		front string
	}{
		{"no file", []string{"check", "nosuch.md"}, ""},
		{"no frontmatter", []string{"check", "SKILL.md"}, "# body only\n"},
		{"no name", []string{"check", "SKILL.md"}, "---\nmetadata: {github-ref: refs/tags/v0.3.0}\n---\n"},
		{"bad yaml", []string{"check", "SKILL.md"}, "---\nname: [\n---\n"},
		{"two paths", []string{"check", "a", "b"}, ""},
		{"help", []string{"check", "-h"}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := writeSkill(t, c.front)
			env, _, _ := testEnv(filepath.Dir(p))
			code := Main(context.Background(), append([]string{"cage", "skill"}, c.args...), env)
			if code == 0 || code == skillUnchecked {
				t.Errorf("code %d", code)
			}
		})
	}
}
