package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"

	"github.com/goccy/go-yaml"
)

// Exit codes of cage skill check.
const (
	skillMismatch  = 1
	skillUnchecked = 2
)

// runSkill is cage skill check: does the operator's skill at a SKILL.md
// match this cage? A skill and cage are released with one tag; they go
// together when their major and minor versions are the same
// (ADR-20261130T130034Z-0d37bbb8). It prints one line, for the skill to
// act on: 0 matches, 1 does not, 2 cannot tell.
func runSkill(_ context.Context, env Env, args []string) error {
	const usageLine = "usage: cage skill check SKILL.md"
	sub, rest := subcommand(args)
	if sub != "" && sub != "check" {
		return errors.New(usageLine)
	}
	fs := newFlagSet(env, "skill", "cage skill check", usageLine)
	if err := fs.Parse(rest); err != nil {
		return err
	}
	if sub == "" || fs.NArg() != 1 {
		return errors.New(usageLine)
	}
	path := fs.Arg(0)
	if !filepath.IsAbs(path) {
		wd, err := env.Getwd()
		if err != nil {
			return err
		}
		path = filepath.Join(wd, path)
	}
	ref, err := skillRef(path)
	if err != nil {
		fmt.Fprintf(env.Stdout, "unchecked: %v; cage %s\n", err, Version)
		return exitCode(skillUnchecked)
	}
	skill, okSkill := parseVersion(ref)
	cage, okCage := parseVersion(Version)
	switch {
	case !okSkill:
		fmt.Fprintf(env.Stdout, "unchecked: the skill was not installed from a release (%s); cage %s\n", printable(ref), Version)
		return exitCode(skillUnchecked)
	case !okCage:
		fmt.Fprintf(env.Stdout, "unchecked: cage %s is not a release; skill %s\n", Version, skill)
		return exitCode(skillUnchecked)
	case skill.major == cage.major && skill.minor == cage.minor:
		fmt.Fprintf(env.Stdout, "ok: skill %s, cage %s\n", skill, cage)
		return nil
	case skill.less(cage):
		fmt.Fprintf(env.Stdout, "mismatch: skill %s, cage %s; update the skill (gh skill update)\n", skill, cage)
	default:
		fmt.Fprintf(env.Stdout, "mismatch: skill %s, cage %s; upgrade cage (brew upgrade cage)\n", skill, cage)
	}
	return exitCode(skillMismatch)
}

// skillRef reads metadata.github-ref, which gh skill install writes into
// a SKILL.md's frontmatter: refs/tags/vX.Y.Z for a skill from a release.
func skillRef(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	rest, ok := bytes.CutPrefix(b, []byte("---\n"))
	if !ok {
		return "", fmt.Errorf("%s has no frontmatter", path)
	}
	front, _, ok := bytes.Cut(rest, []byte("\n---"))
	if !ok {
		return "", fmt.Errorf("%s has no end to its frontmatter", path)
	}
	var fm struct {
		Metadata struct {
			Ref string `yaml:"github-ref"`
		} `yaml:"metadata"`
	}
	if err := yaml.Unmarshal(front, &fm); err != nil {
		return "", fmt.Errorf("%s: %w", path, err)
	}
	if fm.Metadata.Ref == "" {
		return "", fmt.Errorf("%s has no metadata.github-ref (not installed with gh skill)", path)
	}
	return fm.Metadata.Ref, nil
}

type semver struct{ major, minor, patch int }

func (v semver) String() string { return fmt.Sprintf("v%d.%d.%d", v.major, v.minor, v.patch) }

func (v semver) less(o semver) bool {
	if v.major != o.major {
		return v.major < o.major
	}
	if v.minor != o.minor {
		return v.minor < o.minor
	}
	return v.patch < o.patch
}

var versionPattern = regexp.MustCompile(`^(?:refs/tags/)?v?(\d+)\.(\d+)\.(\d+)$`)

// parseVersion reads a release's version: a tag (refs/tags/v0.3.0) or
// cage's own (0.3.0).
func parseVersion(s string) (semver, bool) {
	m := versionPattern.FindStringSubmatch(s)
	if m == nil {
		return semver{}, false
	}
	var n [3]int
	for i := range n {
		v, err := strconv.Atoi(m[i+1])
		if err != nil {
			return semver{}, false
		}
		n[i] = v
	}
	return semver{n[0], n[1], n[2]}, true
}
