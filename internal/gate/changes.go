package gate

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// diffText is an answer read as a diff, not as JSON (GitHub.send).
type diffText string

// Changes reads what commit changes against base (a branch of repo), from
// their merge base, by file. Two commits' values for a file are the same
// only when the change is: the same lines, modes and names, at the same
// place. "" is a change the diff does not show (a binary file's), which is
// the same as no other.
//
// It fails when the diff may lack a part: it is checked against GitHub's
// list of the files and of their changed lines.
func (g *GitHub) Changes(ctx context.Context, repo, base, commit string) (map[string]string, error) {
	path := "/repos/" + repo + "/compare/" + url.PathEscape(base) + "..." + url.PathEscape(commit)
	var cmp struct {
		Files []ghFile `json:"files"`
	}
	if err := g.do(ctx, repo, http.MethodGet, path+"?per_page=1", nil, &cmp); err != nil {
		return nil, err
	}
	if len(cmp.Files) >= maxCompareFiles {
		return nil, fmt.Errorf("the comparison lists %d files or more", maxCompareFiles)
	}
	var diff diffText
	if err := g.do(ctx, repo, http.MethodGet, path, nil, &diff); err != nil {
		return nil, err
	}
	changes, lines, err := splitDiff(string(diff))
	if err != nil {
		return nil, err
	}
	want := 0
	for _, f := range cmp.Files {
		want += f.Additions + f.Deletions
	}
	if len(changes) != len(cmp.Files) || lines != want {
		return nil, fmt.Errorf("the diff has %d files and %d changed lines, and GitHub lists %d and %d", len(changes), lines, len(cmp.Files), want)
	}
	return changes, nil
}

// splitDiff splits git's diff into its files (see Changes), and counts the
// lines it adds and deletes.
func splitDiff(diff string) (changes map[string]string, lines int, err error) {
	const head = "diff --git "
	changes = map[string]string{}
	if diff == "" {
		return changes, 0, nil
	}
	if !strings.HasPrefix(diff, head) {
		return nil, 0, errors.New("the answer is not a diff")
	}
	// Every line of a file's text has a mark before it, so one that starts
	// so is a file's first line.
	for _, part := range strings.Split("\n"+strings.TrimSuffix(diff, "\n"), "\n"+head)[1:] {
		names, rest, _ := strings.Cut(part, "\n")
		path := ""
		var keep []string
		index, hunks := false, false
		for _, l := range strings.Split(rest, "\n") {
			switch {
			case strings.HasPrefix(l, "@@ "):
				hunks = true
			case hunks:
				if strings.HasPrefix(l, "+") || strings.HasPrefix(l, "-") {
					lines++
				}
			case strings.HasPrefix(l, "index "):
				// The whole file's ids: they differ too when only the
				// base changed the file, elsewhere in it.
				index = true
				continue
			case strings.HasPrefix(l, "rename to "):
				path = strings.TrimPrefix(l, "rename to ")
			case strings.HasPrefix(l, "copy to "):
				path = strings.TrimPrefix(l, "copy to ")
			}
			keep = append(keep, l)
		}
		if path == "" {
			// "a/<path> b/<path>", each in quotes when it has to be.
			path = strings.Replace(names[len(names)/2+1:], "b/", "", 1)
		}
		if _, twice := changes[path]; twice {
			return nil, 0, fmt.Errorf("the diff has %q twice", path)
		}
		changes[path] = names + "\n" + strings.Join(keep, "\n")
		if index && !hunks {
			changes[path] = "" // the content changed, and no line tells how
		}
	}
	return changes, lines, nil
}
