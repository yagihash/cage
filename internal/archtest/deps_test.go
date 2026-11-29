// Package archtest guards the package boundaries in ADR-015: parts run on
// their own and never import the harness.
package archtest

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const module = "github.com/yagihash/cage/internal/"

// Every package directly under internal/ is either a part or a harness
// package. A new package must be added to one of these lists.
var (
	parts   = []string{"proxy", "policy", "identity", "token", "remotehelper", "agent", "gitcheck"}
	harness = []string{"cli", "config", "layout", "task", "dispatch", "gate", "review", "audit", "monitor", "planner", "tui"}
	other   = []string{"archtest", "testenv"}
)

func internalDir(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Dir(wd)
}

func TestEveryPackageIsClassified(t *testing.T) {
	known := map[string]bool{}
	for _, list := range [][]string{parts, harness, other} {
		for _, p := range list {
			known[p] = true
		}
	}
	entries, err := os.ReadDir(internalDir(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		// Go ignores directories that start with a dot, so does this test.
		// Claude Code leaves .claude/.cc-writes in the sandbox (not in git).
		if strings.HasPrefix(e.Name(), ".") {
			continue
		}
		if e.IsDir() && !known[e.Name()] {
			t.Errorf("internal/%s is neither a part nor a harness package; add it to the lists in this test", e.Name())
		}
	}
}

func TestPartsDoNotImportHarness(t *testing.T) {
	dir := internalDir(t)
	for _, part := range parts {
		if _, err := os.Stat(filepath.Join(dir, part)); err != nil {
			continue // not written yet
		}
		cmd := exec.Command("go", "list", "-deps", "-f", "{{.ImportPath}}", "./"+part+"/...")
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("go list ./%s/...: %v\n%s", part, err, out)
		}
		for dep := range strings.FieldsSeq(string(out)) {
			for _, h := range harness {
				if dep == module+h || strings.HasPrefix(dep, module+h+"/") {
					t.Errorf("part %s depends on harness package %s", part, dep)
				}
			}
		}
	}
}
