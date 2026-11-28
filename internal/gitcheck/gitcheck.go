// Package gitcheck checks that an agent's worktree is still a plain clone:
// nothing in it would make git, run there outside the sandbox, run a
// command or read its config, hooks or objects from elsewhere (ADR-030).
// It reads files and runs nothing, git least of all: the worktree may be
// crafted.
package gitcheck

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Check reports what in worktree is not as a plain clone has it.
func Check(worktree string) error {
	var errs []error
	bad := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }
	gitDir := filepath.Join(worktree, ".git")
	fi, err := os.Lstat(gitDir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		// Not a repository: only nothing below may look like one.
	case err != nil:
		return fmt.Errorf("gitcheck: %w", err)
	case !fi.IsDir():
		return fmt.Errorf("gitcheck: %s is not a directory", gitDir)
	default:
		checkGitDir(gitDir, bad)
	}
	checkTree(worktree, bad)
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("gitcheck: %s is not a plain clone any more (ADR-030):\n%w", worktree, err)
	}
	return nil
}

// The top of a plain clone's .git. Names are compared as they are: on a
// case-insensitive volume, .git/Rebase-Merge is git's rebase-merge, and it
// is no name here.
var (
	gitFiles = map[string]bool{
		"HEAD": true, "config": true, "description": true, "index": true, "packed-refs": true,
		"FETCH_HEAD": true, "ORIG_HEAD": true, "COMMIT_EDITMSG": true, "MERGE_HEAD": true, "MERGE_MSG": true,
		"MERGE_MODE": true, "AUTO_MERGE": true, "CHERRY_PICK_HEAD": true, "REVERT_HEAD": true, "shallow": true,
		"gc.log":        true,
		"cage-replayed": true, // git-remote-cage's record (ADR-013)
	}
	// Directories git fills with refs, logs and objects.
	gitDataDirs = map[string]bool{"refs": true, "logs": true, "objects": true}
	// Directories that git's templates make and that stay empty.
	gitEmptyDirs = map[string]bool{"branches": true, "remotes": true, "worktrees": true, "glab-cli": true}

	headPattern   = regexp.MustCompile(`^(ref: refs/heads/[^\s]+|[0-9a-f]{40})\n?$`)
	objectsInfoOK = map[string]bool{"alternates": true, "packs": true, "commit-graph": true, "commit-graphs": true}
)

func checkGitDir(gitDir string, bad func(string, ...any)) {
	entries, err := os.ReadDir(gitDir)
	if err != nil {
		bad("%v", err)
		return
	}
	for _, e := range entries {
		name, p := e.Name(), filepath.Join(gitDir, e.Name())
		switch {
		case e.Type()&fs.ModeSymlink != 0:
			bad(".git/%s is a symbolic link", name)
		case gitFiles[name] || strings.HasSuffix(name, ".lock") || strings.HasPrefix(name, "sharedindex."):
			if !e.Type().IsRegular() {
				bad(".git/%s is not a file", name)
			}
		case gitDataDirs[name] && e.IsDir():
			noLinks(p, ".git/"+name, bad)
		case gitEmptyDirs[name] && e.IsDir():
			if inside, _ := os.ReadDir(p); len(inside) > 0 {
				bad(".git/%s is not empty", name)
			}
		case name == "hooks" && e.IsDir():
			inside, _ := os.ReadDir(p)
			for _, h := range inside {
				if !h.Type().IsRegular() || !strings.HasSuffix(h.Name(), ".sample") {
					bad(".git/hooks/%s is a hook", h.Name())
				}
			}
		case name == "info" && e.IsDir():
			inside, _ := os.ReadDir(p)
			for _, f := range inside {
				if !f.Type().IsRegular() || (f.Name() != "exclude" && f.Name() != "refs") {
					bad(".git/info/%s is not what a clone has", f.Name())
				}
			}
		default:
			bad(".git/%s is not what a clone has", name)
		}
	}
	if b, err := os.ReadFile(filepath.Join(gitDir, "HEAD")); err != nil || !headPattern.Match(b) {
		bad(".git/HEAD is not a branch or a commit")
	}
	if info, err := os.ReadDir(filepath.Join(gitDir, "objects", "info")); err == nil {
		for _, f := range info {
			if !objectsInfoOK[f.Name()] {
				bad(".git/objects/info/%s is not what a clone has", f.Name())
			}
		}
	}
	keys, err := configKeys(filepath.Join(gitDir, "config"))
	if err != nil {
		bad(".git/config: %v", err)
	}
	for _, k := range keys {
		if !PlainCloneKey(k) {
			bad(".git/config sets %s", k)
		}
	}
}

// noLinks reports symbolic links under dir: git follows them out.
func noLinks(dir, shown string, bad func(string, ...any)) {
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			rel, _ := filepath.Rel(dir, p)
			bad("%s/%s is a symbolic link", shown, rel)
		}
		return nil
	})
}

// checkTree reports anything below the worktree that git would take for a
// repository of its own: a .git in a subdirectory, in any case, or the
// layout of a bare repository (HEAD, objects, refs), which git finds when
// .git is broken.
func checkTree(worktree string, bad func(string, ...any)) {
	filepath.WalkDir(worktree, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() && d.Type()&fs.ModeSymlink == 0 {
			if err == nil && strings.EqualFold(d.Name(), ".git") && filepath.Dir(p) != worktree {
				bad("%s is a repository's .git", rel(worktree, p))
			}
			return nil
		}
		if p == filepath.Join(worktree, ".git") {
			return fs.SkipDir
		}
		if strings.EqualFold(d.Name(), ".git") && p != worktree {
			bad("%s is a repository's .git", rel(worktree, p))
			return fs.SkipDir
		}
		if d.IsDir() && looksBare(p) {
			bad("%s has the layout of a bare repository", rel(worktree, p))
		}
		return nil
	})
}

func looksBare(dir string) bool {
	has := func(name string, wantDir bool) bool {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return false
		}
		for _, e := range entries {
			if strings.EqualFold(e.Name(), name) && e.IsDir() == wantDir {
				return true
			}
		}
		return false
	}
	return has("HEAD", false) && has("objects", true) && has("refs", true)
}

func rel(base, p string) string {
	r, err := filepath.Rel(base, p)
	if err != nil || r == "." {
		return p
	}
	return r
}

// configKeys reads the names of a git config file's keys, lower case
// (section.subsection.name; the subsection keeps its case). It does not
// follow includes: an include is itself a key, which is refused.
func configKeys(path string) ([]string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var keys []string
	section := ""
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || line[0] == '#' || line[0] == ';' {
			continue
		}
		if line[0] == '[' {
			end := strings.IndexByte(line, ']')
			if end < 0 {
				return nil, fmt.Errorf("a section is not closed: %q", line)
			}
			head := strings.TrimSpace(line[1:end])
			name, sub, quoted := strings.Cut(head, " ")
			section = strings.ToLower(name)
			if quoted {
				sub = strings.TrimSpace(sub)
				if len(sub) < 2 || sub[0] != '"' || sub[len(sub)-1] != '"' {
					return nil, fmt.Errorf("a subsection is not quoted: %q", line)
				}
				section += "." + sub[1:len(sub)-1]
			} else if dot := strings.IndexByte(name, '.'); dot >= 0 {
				section = strings.ToLower(name)
			}
			line = strings.TrimSpace(line[end+1:])
			if line == "" {
				continue
			}
		}
		if section == "" {
			return nil, fmt.Errorf("a key before any section: %q", line)
		}
		name, _, _ := strings.Cut(line, "=")
		name = strings.ToLower(strings.TrimSpace(name))
		if name == "" || strings.ContainsAny(name, " \t") {
			return nil, fmt.Errorf("not a key: %q", line)
		}
		keys = append(keys, section+"."+name)
	}
	return keys, sc.Err()
}

// PlainCloneKey reports whether key is one that git clone writes, and
// nothing that runs a command or points elsewhere.
func PlainCloneKey(key string) bool {
	switch strings.ToLower(key) {
	case "core.repositoryformatversion", "core.filemode", "core.bare", "core.logallrefupdates",
		"core.ignorecase", "core.precomposeunicode", "remote.origin.url", "remote.origin.fetch":
		return true
	}
	if rest, ok := strings.CutPrefix(strings.ToLower(key), "branch."); ok {
		for _, end := range []string{".remote", ".merge", ".rebase"} {
			if strings.HasSuffix(rest, end) {
				return true
			}
		}
	}
	return false
}
