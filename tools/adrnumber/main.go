// Command adrnumber gives the draft ADRs in docs/adr/draft their numbers.
//
// Run it from the repository root: go run ./tools/adrnumber [--dry-run].
// It is a release-time tool and not part of the cage binary.
package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// idPattern must stay the same as id_pattern in .regomark/policy/lib/adrlib.rego:
// the random part is 8 lowercase hex digits, or 4 for the IDs written before
// (ADR-20261129T08...-c98d2be6 explains why both are valid).
const idPattern = `[0-9]{8}T[0-9]{6}Z-([0-9a-f]{8}|[0-9a-f]{4})`

var (
	idRe       = regexp.MustCompile(`^` + idPattern + `$`)
	numberedRe = regexp.MustCompile(`^([0-9]{3,})\.md$`)
)

func main() {
	if err := run(".", os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "adrnumber:", err)
		os.Exit(1)
	}
}

type draft struct {
	id  string
	num int
}

func run(root string, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("adrnumber", flag.ContinueOnError)
	dry := fs.Bool("dry-run", false, "print what would be done and change nothing")
	if err := fs.Parse(args); err != nil {
		return err
	}
	adrDir := filepath.Join(root, "docs", "adr")
	drafts, err := findDrafts(adrDir)
	if err != nil {
		return err
	}
	if len(drafts) == 0 {
		fmt.Fprintln(out, "no draft ADRs; nothing to do")
		return nil
	}
	next, err := highestNumber(adrDir)
	if err != nil {
		return err
	}
	for i := range drafts {
		next++
		drafts[i].num = next
	}

	// Plan everything before touching a file.
	ids := make([]string, len(drafts))
	byID := map[string]int{}
	for i, d := range drafts {
		ids[i] = d.id
		byID[d.id] = d.num
	}
	// A link to a draft is a path that ends in adr/draft/<ID>.md, from any
	// directory (docs/adr/draft/ from the root, ./adr/draft/ from docs/,
	// ../../docs/adr/draft/ from deeper), draft/<ID>.md or ./draft/<ID>.md
	// from docs/adr, or <ID>.md or ./<ID>.md between drafts. It starts where
	// a path can (not inside a word or a longer path), so that adr/ and
	// draft/ are whole directories; the start is kept.
	ref := strings.Join(ids, "|")
	re := regexp.MustCompile(`(^|[^\w./-])((?:\.{1,2}/|[\w.-]+/)*adr/draft/|(?:\./)?draft/|\./|)(` + ref + `)\.md|ADR-(` + ref + `)\b`)
	rewrite := func(s string) string {
		return re.ReplaceAllStringFunc(s, func(m string) string {
			sub := re.FindStringSubmatch(m)
			if sub[4] != "" {
				return fmt.Sprintf("ADR-%03d", byID[sub[4]])
			}
			// The draft moves up out of draft/: only the last draft/ goes.
			return fmt.Sprintf("%s%s%03d.md", sub[1], strings.TrimSuffix(sub[2], "draft/"), byID[sub[3]])
		})
	}

	moved := map[string]string{} // old relative path -> new relative path
	for _, d := range drafts {
		moved[filepath.ToSlash(filepath.Join("docs/adr/draft", d.id+".md"))] = fmt.Sprintf("docs/adr/%03d.md", d.num)
	}
	idOf := map[string]string{} // old relative path -> draft ID
	for _, d := range drafts {
		idOf[filepath.ToSlash(filepath.Join("docs/adr/draft", d.id+".md"))] = d.id
	}
	files, err := textFiles(root, moved)
	if err != nil {
		return err
	}

	type change struct {
		path, dest string
		content    []byte
		mode       os.FileMode
	}
	var changes []change
	for _, f := range files {
		data, mode, ok, err := readText(root, f)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		s := string(data)
		dest, isDraft := moved[f]
		if isDraft {
			// The file moves up one directory, so relative links lose one "../".
			s = relativeUp.ReplaceAllStringFunc(s, func(m string) string {
				if strings.HasSuffix(m, "../../") {
					return "](../"
				}
				return "](./"
			})
		}
		s = rewrite(s)
		if isDraft {
			s = withDraftID(s, idOf[f])
		}
		if !isDraft && s == string(data) {
			continue
		}
		if !isDraft {
			dest = f
		}
		changes = append(changes, change{f, dest, []byte(s), mode})
	}

	for _, d := range drafts {
		fmt.Fprintf(out, "%s -> %03d\n", d.id, d.num)
	}
	if *dry {
		for _, c := range changes {
			if c.path != c.dest {
				fmt.Fprintf(out, "would move %s to %s\n", c.path, c.dest)
			} else {
				fmt.Fprintf(out, "would rewrite %s\n", c.path)
			}
		}
		return nil
	}
	for _, c := range changes {
		if err := os.WriteFile(filepath.Join(root, c.dest), c.content, c.mode); err != nil {
			return err
		}
		if c.path != c.dest {
			if err := os.Remove(filepath.Join(root, c.path)); err != nil {
				return err
			}
		}
	}
	// Remove the draft directory when it is empty; ignore "not empty".
	_ = os.Remove(filepath.Join(adrDir, "draft"))
	return nil
}

// withDraftID records the draft's provisional ID as a line "Draft ID: <id>" in
// the "## History" section, which it adds at the end when the ADR has none.
// References outside the repository keep using the ID, so that
// grep -r <id> docs/adr finds the number.
func withDraftID(s, id string) string {
	line := "Draft ID: " + id
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	start := -1
	for i, l := range lines {
		if strings.TrimRight(l, " \t") == line {
			return s
		}
		if start < 0 && strings.TrimRight(l, " \t") == "## History" {
			start = i
		}
	}
	if start < 0 {
		return strings.Join(lines, "\n") + "\n\n## History\n\n" + line + "\n"
	}
	end := len(lines)
	for i := start + 1; i < len(lines); i++ {
		if strings.HasPrefix(lines[i], "## ") || strings.HasPrefix(lines[i], "# ") {
			end = i
			break
		}
	}
	section := strings.TrimRight(strings.Join(lines[start:end], "\n"), "\n") + "\n\n" + line + "\n"
	out := strings.Join(lines[:start], "\n") + "\n" + section
	if end < len(lines) {
		out += "\n" + strings.Join(lines[end:], "\n") + "\n"
	}
	return out
}

// In a moved draft, "](../x" becomes "](./x" and "](../../x" becomes "](../x".
var relativeUp = regexp.MustCompile(`\]\(\.\./(\.\./)?`)

// findDrafts validates docs/adr/draft and returns the drafts ordered by ID as text (time first; the random part breaks ties).
func findDrafts(adrDir string) ([]draft, error) {
	dir := filepath.Join(adrDir, "draft")
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var drafts []draft
	seen := map[string]bool{}
	for _, e := range entries {
		name := e.Name()
		id, ok := strings.CutSuffix(name, ".md")
		if e.IsDir() || !ok || !idRe.MatchString(id) {
			return nil, fmt.Errorf("docs/adr/draft/%s: not a draft ADR file name (want <YYYYMMDDTHHMMSSZ-xxxxxxxx>.md, or 4 hex digits)", name)
		}
		if seen[strings.ToLower(id)] {
			return nil, fmt.Errorf("docs/adr/draft/%s: duplicate ID", name)
		}
		seen[strings.ToLower(id)] = true
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return nil, err
		}
		if err := checkH1(data, id); err != nil {
			return nil, fmt.Errorf("docs/adr/draft/%s: %w", name, err)
		}
		drafts = append(drafts, draft{id: id})
	}
	sort.Slice(drafts, func(i, j int) bool { return drafts[i].id < drafts[j].id })
	return drafts, nil
}

func checkH1(data []byte, id string) error {
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "# ") {
			if !strings.HasPrefix(line, "# ADR-"+id+": ") {
				return fmt.Errorf("H1 %q does not match the file (want \"# ADR-%s: <title>\")", line, id)
			}
			return nil
		}
	}
	return errors.New("no H1")
}

func highestNumber(adrDir string) (int, error) {
	entries, err := os.ReadDir(adrDir)
	if err != nil {
		return 0, err
	}
	highest := 0
	for _, e := range entries {
		if m := numberedRe.FindStringSubmatch(e.Name()); m != nil {
			n, _ := strconv.Atoi(m[1])
			highest = max(highest, n)
		}
	}
	return highest, nil
}

// textFiles lists the tracked files plus the drafts, as slash-separated paths.
func textFiles(root string, drafts map[string]string) ([]string, error) {
	cmd := exec.Command("git", "ls-files", "-z")
	cmd.Dir = root
	b, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git ls-files: %w", err)
	}
	set := map[string]bool{}
	var files []string
	for _, f := range strings.Split(string(b), "\x00") {
		if f != "" && !set[f] {
			set[f] = true
			files = append(files, f)
		}
	}
	for d := range drafts {
		if !set[d] {
			files = append(files, d)
		}
	}
	return files, nil
}

// readText reads a file; ok is false for binaries and files that are gone.
func readText(root, rel string) (data []byte, mode os.FileMode, ok bool, err error) {
	p := filepath.Join(root, rel)
	info, err := os.Lstat(p)
	if errors.Is(err, os.ErrNotExist) || (err == nil && !info.Mode().IsRegular()) {
		return nil, 0, false, nil
	}
	if err != nil {
		return nil, 0, false, err
	}
	data, err = os.ReadFile(p)
	if err != nil || bytes.IndexByte(data, 0) >= 0 {
		return nil, 0, false, err
	}
	return data, info.Mode().Perm(), true, nil
}
