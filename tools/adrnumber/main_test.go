package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const (
	idA = "20261129T162530Z-a3f9"
	idB = "20261130T010203Z-0b1c"
)

func write(t *testing.T, root, rel, s string) {
	t.Helper()
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, root, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, rel))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func newRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for k, v := range files {
		write(t, root, k, v)
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "-A"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	return root
}

func TestNumbersDrafts(t *testing.T) {
	root := newRepo(t, map[string]string{
		"docs/adr/001.md":               "# ADR-001: one\n",
		"docs/adr/002.md":               "# ADR-002: two\n\nSee [ADR-" + idA + "](./draft/" + idA + ".md), [a](draft/" + idA + ".md).\n",
		"docs/adr/draft/" + idB + ".md": "# ADR-" + idB + ": b\n\nAfter [ADR-" + idA + "](./" + idA + ".md) ([a](" + idA + ".md)), [ADR-002](../002.md), [rule](../../../.claude/rules/adr.md).\n",
		"docs/adr/draft/" + idA + ".md": "# ADR-" + idA + ": a\n",
		"docs/design.md":                "See ADR-" + idB + " ([x](docs/adr/draft/" + idB + ".md), [y](./adr/draft/" + idA + ".md), [z](../../docs/adr/draft/" + idA + ".md), [w](mydraft/adr/draft/" + idA + ".md), other/notadr/draft/" + idA + ".md).\nKeep xADR-" + idB + "z and " + idB + " alone? ADR-20261129T162530Z-ffff stays.\n",
		"internal/x.go":                 "// ADR-" + idA + " explains this.\n",
		"bin.dat":                       "ADR-" + idA + "\x00",
	})
	var out bytes.Buffer
	if err := run(root, nil, &out); err != nil {
		t.Fatal(err)
	}
	if want := idA + " -> 003\n" + idB + " -> 004\n"; out.String() != want {
		t.Errorf("mapping = %q, want %q", out.String(), want)
	}
	if got := read(t, root, "docs/adr/003.md"); got != "# ADR-003: a\n\n## History\n\nDraft ID: "+idA+"\n" {
		t.Errorf("003 = %q", got)
	}
	wantB := "# ADR-004: b\n\nAfter [ADR-003](./003.md) ([a](003.md)), [ADR-002](./002.md), [rule](../../.claude/rules/adr.md).\n\n## History\n\nDraft ID: " + idB + "\n"
	if got := read(t, root, "docs/adr/004.md"); got != wantB {
		t.Errorf("004 = %q, want %q", got, wantB)
	}
	if got := read(t, root, "docs/adr/002.md"); got != "# ADR-002: two\n\nSee [ADR-003](./003.md), [a](003.md).\n" {
		t.Errorf("002 = %q", got)
	}
	wantD := "See ADR-004 ([x](docs/adr/004.md), [y](./adr/003.md), [z](../../docs/adr/003.md), [w](mydraft/adr/003.md), other/notadr/draft/" + idA + ".md).\nKeep xADR-" + idB + "z and " + idB + " alone? ADR-20261129T162530Z-ffff stays.\n"
	if got := read(t, root, "docs/design.md"); got != wantD {
		t.Errorf("design = %q, want %q", got, wantD)
	}
	if got := read(t, root, "internal/x.go"); got != "// ADR-003 explains this.\n" {
		t.Errorf("x.go = %q", got)
	}
	if got := read(t, root, "bin.dat"); got != "ADR-"+idA+"\x00" {
		t.Errorf("binary changed: %q", got)
	}
	if _, err := os.Stat(filepath.Join(root, "docs/adr/draft")); !os.IsNotExist(err) {
		t.Errorf("draft dir should be gone: %v", err)
	}
}

func TestNoDrafts(t *testing.T) {
	root := newRepo(t, map[string]string{"docs/adr/001.md": "# ADR-001: one\n"})
	var out bytes.Buffer
	if err := run(root, nil, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "no draft") {
		t.Errorf("out = %q", out.String())
	}
}

func TestDryRunChangesNothing(t *testing.T) {
	root := newRepo(t, map[string]string{
		"docs/adr/001.md":               "# ADR-001: one\n",
		"docs/adr/draft/" + idA + ".md": "# ADR-" + idA + ": a\n",
		"docs/design.md":                "ADR-" + idA + "\n",
	})
	var out bytes.Buffer
	if err := run(root, []string{"--dry-run"}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), idA+" -> 002") {
		t.Errorf("out = %q", out.String())
	}
	if read(t, root, "docs/design.md") != "ADR-"+idA+"\n" {
		t.Error("design.md changed")
	}
	if _, err := os.Stat(filepath.Join(root, "docs/adr/draft/"+idA+".md")); err != nil {
		t.Error("draft moved")
	}
}

func TestRefuses(t *testing.T) {
	cases := map[string]map[string]string{
		"H1 mismatch": {"docs/adr/draft/" + idA + ".md": "# ADR-" + idB + ": a\n"},
		"bad ID":      {"docs/adr/draft/foo.md": "# ADR-foo: a\n"},
		"5 digits":    {"docs/adr/draft/20261129T162530Z-a3f9c.md": "# ADR-20261129T162530Z-a3f9c: a\n"},
		"7 digits":    {"docs/adr/draft/20261129T162530Z-a3f9c21.md": "# ADR-20261129T162530Z-a3f9c21: a\n"},
		"9 digits":    {"docs/adr/draft/20261129T162530Z-a3f9c21e0.md": "# ADR-20261129T162530Z-a3f9c21e0: a\n"},
		"bad ID case": {"docs/adr/draft/20261129T162530Z-A3F9.md": "# ADR-20261129T162530Z-A3F9: a\n"},
		"good one and bad one": {
			"docs/adr/draft/" + idA + ".md": "# ADR-" + idA + ": a\n",
			"docs/adr/draft/notes.txt":      "x",
		},
	}
	for name, files := range cases {
		t.Run(name, func(t *testing.T) {
			files["docs/adr/001.md"] = "# ADR-001: one\n"
			files["docs/design.md"] = "ADR-" + idA + "\n"
			root := newRepo(t, files)
			if err := run(root, nil, &bytes.Buffer{}); err == nil {
				t.Fatal("want error")
			}
			if read(t, root, "docs/design.md") != "ADR-"+idA+"\n" {
				t.Error("design.md changed")
			}
			if _, err := os.Stat(filepath.Join(root, "docs/adr/002.md")); err == nil {
				t.Error("002.md created")
			}
		})
	}
}

func TestDraftIDLine(t *testing.T) {
	const line = "Draft ID: " + idA
	cases := map[string]struct{ in, want string }{
		"no History": {"# T\n\n## Consequences\n\nx\n", "# T\n\n## Consequences\n\nx\n\n## History\n\n" + line + "\n"},
		"History last": {
			"# T\n\n## History\n\n- earlier\n",
			"# T\n\n## History\n\n- earlier\n\n" + line + "\n",
		},
		"History in the middle": {
			"# T\n\n## History\n\nearlier\n\n## Consequences\n\nx\n",
			"# T\n\n## History\n\nearlier\n\n" + line + "\n\n## Consequences\n\nx\n",
		},
		"already there": {"# T\n\n## History\n\n" + line + "\n", "# T\n\n## History\n\n" + line + "\n"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if got := withDraftID(c.in, idA); got != c.want {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
}

func TestDraftIDIsFound(t *testing.T) {
	root := newRepo(t, map[string]string{
		"docs/adr/001.md":               "# ADR-001: one\n",
		"docs/adr/draft/" + idA + ".md": "# ADR-" + idA + ": a\n\n## History\n\nHow it came about.\n\n## Consequences\n\nx\n",
	})
	if err := run(root, nil, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("grep", "-rl", idA, filepath.Join(root, "docs/adr")).Output()
	if err != nil || !strings.HasSuffix(strings.TrimSpace(string(out)), "docs/adr/002.md") {
		t.Errorf("grep = %q, %v", out, err)
	}
}

func TestMixedDraftLengths(t *testing.T) {
	const (
		id4  = "20261129T162530Z-ffff"
		id8a = "20261129T162530Z-a3f9c21e"
		id8b = "20261129T080623Z-c98d2be6"
	)
	root := newRepo(t, map[string]string{
		"docs/adr/001.md":                "# ADR-001: one\n",
		"docs/adr/draft/" + id4 + ".md":  "# ADR-" + id4 + ": four\n",
		"docs/adr/draft/" + id8a + ".md": "# ADR-" + id8a + ": a\n",
		"docs/adr/draft/" + id8b + ".md": "# ADR-" + id8b + ": b\n",
	})
	if err := run(root, nil, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	// By ID as text: earlier time first; at the same time, "a3f9c21e" < "ffff".
	for rel, title := range map[string]string{"002.md": "b", "003.md": "a", "004.md": "four"} {
		if got := read(t, root, "docs/adr/"+rel); !strings.HasPrefix(got, "# ADR-"+rel[:3]+": "+title+"\n") {
			t.Errorf("%s = %q", rel, got)
		}
	}
}
