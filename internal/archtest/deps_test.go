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
	harness = []string{"cli", "config", "layout", "state", "dispatch", "gate", "github", "review", "audit", "monitor", "planner", "tui", "project"}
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

// The state store is touched through internal/state only (ADR-033,
// ADR-036, ADR-20261201T161802Z-f81354e5): every check of what goes in is there, in the transaction of the
// write. No other package, tests included, imports the SQL driver or
// database/sql.
func TestOnlyStateImportsTheSQLDriver(t *testing.T) {
	root := filepath.Dir(internalDir(t))
	cmd := exec.Command("go", "list", "-f", `{{.ImportPath}}{{range .Imports}} {{.}}{{end}}{{range .TestImports}} {{.}}{{end}}{{range .XTestImports}} {{.}}{{end}}`, "./...")
	cmd.Dir = root
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go list ./...: %v\n%s", err, out)
	}
	sawState := false
	for line := range strings.SplitSeq(strings.TrimSpace(string(out)), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		pkg := fields[0]
		for _, imp := range fields[1:] {
			if imp != "database/sql" && !strings.HasPrefix(imp, "modernc.org/sqlite") && !strings.HasPrefix(imp, "database/sql/") {
				continue
			}
			if pkg == module+"state" {
				sawState = true
				continue
			}
			t.Errorf("%s imports %s; only internal/state touches the state store", pkg, imp)
		}
	}
	if !sawState {
		t.Error("internal/state does not import the SQL driver: has the store moved? Update this test")
	}
}

// What the gate decides on, and its check run, depend on internal/gate only:
// the reads that the dispatcher and cage review alone use live in
// internal/github, on top of the gate's client. If the gate imported it, a
// change there could change what the gate decides.
func TestGateDoesNotImportGitHub(t *testing.T) {
	cmd := exec.Command("go", "list", "-deps", "-test", "-f", "{{.ImportPath}}", "./gate")
	cmd.Dir = internalDir(t)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go list ./gate: %v\n%s", err, out)
	}
	for dep := range strings.FieldsSeq(string(out)) {
		if dep == module+"github" || strings.HasPrefix(dep, module+"github/") {
			t.Errorf("internal/gate depends on %s; the gate must not import internal/github", dep)
		}
	}
}
