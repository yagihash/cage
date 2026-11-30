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
		{"old skill", "0.4.0", installed("refs/tags/v0.3.5"), 1, "update the skill"},
		{"old cage", "0.3.0", installed("refs/tags/v0.4.0"), 1, "upgrade cage"},
		{"major differs", "1.3.0", installed("refs/tags/v0.3.0"), 1, "mismatch"},
		{"a branch", "0.3.0", installed("refs/heads/main"), 2, "not installed from a release"},
		{"a dev cage", "dev", installed("refs/tags/v0.3.0"), 2, "cage dev is not a release"},
		{"no metadata", "0.3.0", "---\nname: cage-ops-setup\ndescription: d\n---\n", 2, "no metadata.github-ref"},
		{"no frontmatter", "0.3.0", "", 2, "no frontmatter"},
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
