package cli

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"

	"github.com/goccy/go-yaml"
)

// Exit codes of cage skill check. They stay clear of cage's own (1 for an
// error, 2 for a usage error or an unknown command): a cage too old to have
// this command answers 2, and must not pass for "cannot tell". A skill goes
// on after 0 and skillUnchecked only (ADR-20261130T130034Z-0d37bbb8).
const (
	skillMismatch  = 10
	skillUnchecked = 11
)

// runSkill is cage skill check: does the operator's skill at a SKILL.md
// match this cage? A skill and cage are released with one tag; they go
// together when their major and minor versions are the same. It prints one
// line, for the skill to act on.
func runSkill(_ context.Context, env Env, args []string) error {
	const usageLine = "usage: cage skill check SKILL.md"
	sub, rest := subcommand(args)
	if sub != "" && sub != "check" {
		return errors.New(usageLine)
	}
	fs := newFlagSet(env, "skill", "cage skill check", usageLine)
	if err := fs.Parse(rest); err != nil {
		if errors.Is(err, flag.ErrHelp) && sub == "check" {
			return exitCode(2) // never 0: a skill reads 0 as "they go together"
		}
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
	// A SKILL.md that cannot be read or is malformed is an error, not
	// "cannot tell": a wrong path must not let the skill go on unchecked.
	name, ref, err := skillRef(path)
	if err != nil {
		return err
	}
	cage, okCage := parseVersion(Version)
	if ref == "" {
		fmt.Fprintf(env.Stdout, "unchecked: the skill was not installed with gh skill (no metadata.github-ref); cage %s\n", printable(Version))
		return exitCode(skillUnchecked)
	}
	skill, okSkill := parseVersion(ref)
	switch {
	case !okSkill:
		fmt.Fprintf(env.Stdout, "unchecked: the skill was not installed from a release (%s); cage %s\n", printable(ref), printable(Version))
		return exitCode(skillUnchecked)
	case !okCage:
		fmt.Fprintf(env.Stdout, "unchecked: cage %s is not a release; skill %s\n", printable(Version), skill)
		return exitCode(skillUnchecked)
	case skill.major == cage.major && skill.minor == cage.minor:
		fmt.Fprintf(env.Stdout, "ok: skill %s, cage %s\n", skill, cage)
		return nil
	}
	// The skill at cage's own tag goes with it, whichever is older; a plain
	// update could overshoot to a later release.
	fmt.Fprintf(env.Stdout, "mismatch: skill %s, cage %s; install the skill at cage's version (gh skill install yagihash/cage %s --pin %s --force), or upgrade cage (brew upgrade cage)\n",
		skill, cage, printable(name), cage)
	return exitCode(skillMismatch)
}

// skillRef reads a SKILL.md's name and metadata.github-ref, which gh skill
// install writes into its frontmatter: refs/tags/vX.Y.Z for a skill from a
// release. A ref of "" means the frontmatter has none.
func skillRef(path string) (name, ref string, err error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", "", err
	}
	b = bytes.ReplaceAll(bytes.TrimPrefix(b, []byte("\xef\xbb\xbf")), []byte("\r\n"), []byte("\n"))
	rest, ok := bytes.CutPrefix(b, []byte("---\n"))
	if !ok {
		return "", "", fmt.Errorf("%s has no frontmatter", path)
	}
	front, _, ok := bytes.Cut(rest, []byte("\n---"))
	if !ok {
		return "", "", fmt.Errorf("%s has no end to its frontmatter", path)
	}
	var fm struct {
		Name     string `yaml:"name"`
		Metadata struct {
			Ref string `yaml:"github-ref"`
		} `yaml:"metadata"`
	}
	if err := yaml.Unmarshal(front, &fm); err != nil {
		return "", "", fmt.Errorf("%s: %s", path, printable(err.Error()))
	}
	if fm.Name == "" {
		return "", "", fmt.Errorf("%s has no name in its frontmatter", path)
	}
	return fm.Name, fm.Metadata.Ref, nil
}

type semver struct{ major, minor, patch int }

func (v semver) String() string { return fmt.Sprintf("v%d.%d.%d", v.major, v.minor, v.patch) }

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
