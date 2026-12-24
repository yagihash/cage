// Package gitcheck checks that an agent's worktree is still a plain clone:
// nothing in it would make git, run there outside the sandbox, run a
// command or read its config, hooks or objects from elsewhere.
// It reads files and runs nothing, git least of all: the worktree may be
// crafted.
package gitcheck

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
)

// Check reports what in worktree is not as a plain clone has it.
func Check(worktree string) error { return check(worktree, PlainCloneKey) }

// CheckBase is Check for a base clone, whose config also keeps
// git from removing the objects the tasks' worktrees borrow (BaseCloneKey).
// The agent cannot write a base clone; it is checked because everything is
// cloned from it.
func CheckBase(base string) error { return check(base, BaseCloneKey) }

// BaseCloneKey reports whether key may be in a base clone's config: a key
// a plain clone has, or one of the settings cage gives a base clone
// (gc.auto=0, gc.pruneExpire=never, maintenance.auto=false), which run
// nothing.
func BaseCloneKey(key string) bool {
	switch strings.ToLower(key) {
	case "gc.auto", "gc.pruneexpire", "maintenance.auto":
		return true
	}
	return PlainCloneKey(key)
}

func check(worktree string, keyOK func(string) bool) error {
	var errs []error
	bad := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }
	// The agent can put a link in the worktree's own place too, and the walk
	// below would not go into it. (One that is missing is told of below.)
	if fi, err := os.Lstat(worktree); err == nil && !fi.IsDir() {
		return fmt.Errorf("gitcheck: %s is not a directory", worktree)
	}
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
		checkGitDir(gitDir, keyOK, bad)
	}
	checkTree(worktree, bad)
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("gitcheck: %s is not a plain clone any more:\n%w", worktree, err)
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
		"gc.log": true, "gc.pid": true, "SQUASH_MSG": true, "BISECT_START": true, "BISECT_LOG": true,
		"BISECT_TERMS": true, "BISECT_NAMES": true, "BISECT_EXPECTED_REV": true, "BISECT_ANCESTORS_OK": true,
		"BISECT_RUN": true, "BISECT_FIRST_PARENT": true, "BISECT_HEAD": true,
		"cage-replayed": true, // git-remote-cage's record
	}
	// Directories git fills with refs, logs and objects.
	gitDataDirs = map[string]bool{"refs": true, "logs": true, "objects": true}
	// Directories that git's templates make and that stay empty.
	gitEmptyDirs = map[string]bool{"branches": true, "remotes": true, "worktrees": true, "glab-cli": true}

	headPattern   = regexp.MustCompile(`^(ref: refs/heads/[^\s]+|[0-9a-f]{40})\n?$`)
	objectsInfoOK = map[string]bool{"alternates": true, "packs": true, "commit-graph": true, "commit-graphs": true}
)

// What a file read here may hold: a HEAD is a line, and a clone's config a
// few sections.
const (
	maxHead   = 4 << 10
	maxConfig = 1 << 20
)

// ReadSmall reads the file at path, which the agent may have made
// anything: only a regular file of at most max bytes is read. A FIFO would
// hold an open or a read for ever, a link would lead elsewhere, and a file
// without end would be read into memory whole.
func ReadSmall(path string, max int64) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a file", path)
	}
	if fi.Size() > max {
		return nil, fmt.Errorf("%s has %d bytes, more than %d", path, fi.Size(), max)
	}
	// The size is of the moment it was asked: the read has its own limit.
	b, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > max {
		return nil, fmt.Errorf("%s has more than %d bytes", path, max)
	}
	return b, nil
}

func checkGitDir(gitDir string, keyOK func(string) bool, bad func(string, ...any)) {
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
		case name == "fsmonitor--daemon.ipc" && e.Type()&fs.ModeSocket != 0:
			// The user's own fsmonitor daemon, if any: a socket, not a file git reads.
		case gitFiles[name] || strings.HasSuffix(name, ".lock") || strings.HasPrefix(name, "sharedindex."):
			if !e.Type().IsRegular() {
				bad(".git/%s is not a file", name)
			}
		case gitDataDirs[name] && e.IsDir():
			noLinks(p, ".git/"+name, bad)
		case gitEmptyDirs[name] && e.IsDir():
			if inside, err := readDir(p, bad); err == nil && len(inside) > 0 {
				bad(".git/%s is not empty", name)
			}
		case name == "hooks" && e.IsDir():
			inside, _ := readDir(p, bad)
			for _, h := range inside {
				if !h.Type().IsRegular() || !strings.HasSuffix(h.Name(), ".sample") {
					bad(".git/hooks/%s is a hook", h.Name())
				}
			}
		case name == "info" && e.IsDir():
			inside, _ := readDir(p, bad)
			for _, f := range inside {
				if !f.Type().IsRegular() || (f.Name() != "exclude" && f.Name() != "refs") {
					bad(".git/info/%s is not what a clone has", f.Name())
				}
			}
		default:
			bad(".git/%s is not what a clone has", name)
		}
	}
	// Without objects and refs, .git is no git dir, and git looks above.
	for _, d := range []string{"objects", "refs"} {
		if fi, err := os.Lstat(filepath.Join(gitDir, d)); err != nil || !fi.IsDir() {
			bad(".git/%s is not a directory", d)
		}
	}
	if b, err := ReadSmall(filepath.Join(gitDir, "HEAD"), maxHead); err != nil || !headPattern.Match(b) {
		bad(".git/HEAD is not a branch or a commit")
	}
	if info, err := readDir(filepath.Join(gitDir, "objects", "info"), bad); err == nil {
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
		if !keyOK(k) {
			bad(".git/config sets %s", k)
		}
	}
}

// noLinks reports symbolic links under dir (git follows them out), what is
// neither a file nor a directory (git would wait on a FIFO), and any
// repository, dir itself included: a clone has none of them in refs, logs
// or objects.
func noLinks(dir, shown string, bad func(string, ...any)) {
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			bad("%s cannot be read: %v", shown, err)
			return nil
		}
		rel, _ := filepath.Rel(dir, p)
		switch {
		case d.Type()&fs.ModeSymlink != 0:
			bad("%s/%s is a symbolic link", shown, rel)
		case p != dir && strings.EqualFold(d.Name(), ".git"):
			bad("%s/%s is a repository's .git", shown, rel)
		case d.IsDir() && looksBare(p):
			bad("%s has the layout of a bare repository", filepath.Join(shown, rel))
		case !d.IsDir() && !d.Type().IsRegular():
			bad("%s/%s is not a file", shown, rel)
		}
		return nil
	})
}

// checkTree reports anything below the worktree that git would take for a
// repository of its own: a .git in a subdirectory, in any case, or the
// layout of a bare repository (looksBare), which git finds when
// .git is broken, through symbolic links too. What cannot be read is a
// finding: git may still reach it by its path.
func checkTree(worktree string, bad func(string, ...any)) {
	// A HEAD at the top alone is enough for git to try the worktree as a
	// bare repository; the agent may not write one there.
	if entries, err := readDir(worktree, bad); err == nil {
		for _, e := range entries {
			if strings.EqualFold(e.Name(), "HEAD") {
				bad("%s is at the top of the worktree", e.Name())
			}
		}
	}
	// Links are not followed: a link to a directory inside the worktree
	// leads to what the walk sees anyway, but for .git, which the walk
	// skips, so a link into .git is refused; one to a directory outside is
	// refused too (it may be the whole disk, and the agent's cache and temp
	// directory are outside).
	top := worktree
	if real, err := filepath.EvalSymlinks(worktree); err == nil {
		top = real
	}
	filepath.WalkDir(worktree, func(p string, d fs.DirEntry, err error) error {
		name := rel(worktree, p)
		if err != nil {
			bad("%s cannot be read: %v", name, err)
			return nil
		}
		if p == filepath.Join(worktree, ".git") {
			return fs.SkipDir
		}
		if p != worktree && strings.EqualFold(d.Name(), ".git") {
			bad("%s is a repository's .git", name)
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			if fi, err := os.Stat(p); err == nil && fi.IsDir() {
				target, err := filepath.EvalSymlinks(p)
				switch {
				case err != nil || (target != top && !strings.HasPrefix(target, top+string(filepath.Separator))):
					bad("%s links to a directory outside the worktree", name)
				case inGitDir(top, target):
					// The walk does not look into .git for repositories.
					bad("%s links into .git", name)
				}
			}
			return nil
		}
		if d.IsDir() && looksBare(p) {
			bad("%s has the layout of a bare repository", name)
		}
		return nil
	})
}

// inGitDir reports whether target is the worktree's .git or below it, in
// any case (on a case-insensitive volume, .GIT is the same directory).
func inGitDir(top, target string) bool {
	rest, ok := strings.CutPrefix(target, top+string(filepath.Separator))
	if !ok {
		return false
	}
	first, _, _ := strings.Cut(rest, string(filepath.Separator))
	return strings.EqualFold(first, ".git")
}

// looksBare reports whether dir has what git looks for in a repository's
// git dir. git takes more than a clone has: a HEAD that is a link to a ref
// that is not there, objects and refs that are any file it may execute, and
// both of them elsewhere, by a commondir. So the names alone count here:
// what is behind them could change after the check too.
func looksBare(dir string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	var head, objects, refs, common bool
	for _, e := range entries {
		switch name := e.Name(); {
		case strings.EqualFold(name, "HEAD"):
			head = head || !e.IsDir() // both cases of the name may be there
		case strings.EqualFold(name, "objects"):
			objects = true
		case strings.EqualFold(name, "refs"):
			refs = true
		case strings.EqualFold(name, "commondir"):
			common = true
		}
	}
	return head && (common || objects && refs)
}

// readDir is os.ReadDir, reporting a directory it cannot read.
func readDir(dir string, bad func(string, ...any)) ([]fs.DirEntry, error) {
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		bad("%s cannot be read: %v", dir, err)
	}
	return entries, err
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
	b, err := ReadSmall(path, maxConfig)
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
