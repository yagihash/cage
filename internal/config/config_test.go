package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeWorkspace(t *testing.T, root, project string) string {
	t.Helper()
	base := t.TempDir()
	if root != "" {
		if err := os.WriteFile(filepath.Join(base, RootFile), []byte(root), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	dir := filepath.Join(base, "rivus")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ProjectFile), []byte(project), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// The smallest valid cages.yaml and the head of a valid cage.yaml.
const (
	validRoot = "version: 1\ngithub:\n  issuer: https://example.github.io/cages\n"
	agents    = "developer: {port: 18201}\nreviewer: {port: 18202}\n" + who
	who       = "github: {user: alice, apps: {developer: {slug: a-dev, id: 1}, reviewer: {slug: a-review, id: 2}, gate: {slug: a-gate, id: 3}}}\n"
)

func TestLoad(t *testing.T) {
	dir := writeWorkspace(t, validRoot, "name: rivus\nrepositories:\n  - yagihash/rivus\n  - yagihash/rivus-action\n"+agents)
	w, err := Load(dir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if w.Project.Name != "rivus" || len(w.Project.Repositories) != 2 {
		t.Errorf("unexpected project: %+v", w.Project)
	}
	if w.RootDir != filepath.Dir(dir) || w.ProjectDir != dir {
		t.Errorf("unexpected dirs: root=%s project=%s", w.RootDir, w.ProjectDir)
	}
}

// The defaults in cages.yaml are only copied by the operator's skill:
// they may be there, and cage up does not read them.
func TestLoadKeepsDefaultsApart(t *testing.T) {
	root := validRoot + "defaults:\n  github: {user: bob, apps: {developer: {slug: b-dev, id: 4}, reviewer: {slug: b-review, id: 5}, gate: {slug: b-gate, id: 6}}}\n"
	w, err := Load(writeWorkspace(t, root, "name: rivus\nrepositories: [yagihash/rivus]\n"+agents))
	if err != nil {
		t.Fatal(err)
	}
	if w.Root.Defaults.GitHub.User != "bob" || w.Project.GitHub.User != "alice" || w.Project.GitHub.Apps.Reviewer != (App{Slug: "a-review", ID: 2}) {
		t.Errorf("root %+v, project %+v", w.Root, w.Project)
	}
}

func TestLoadErrors(t *testing.T) {
	tests := []struct {
		name, root, project, want string
	}{
		{"no cages.yaml", "", "name: rivus\nrepositories: [yagihash/rivus]\n" + agents, "not directly under a cages repository"},
		{"unknown root field", validRoot + "extra: true\n", "name: rivus\nrepositories: [yagihash/rivus]\n" + agents, "extra"},
		{"wrong version", strings.Replace(validRoot, "version: 1", "version: 2", 1), "name: rivus\nrepositories: [yagihash/rivus]\n" + agents, "version must be 1"},
		{"unknown project field", validRoot, "name: rivus\nrepositories: [yagihash/rivus]\nrepos: []\n" + agents, "repos"},
		{"missing name", validRoot, "repositories: [yagihash/rivus]\n" + agents, "name is required"},
		{"bad name", validRoot, "name: Rivus\nrepositories: [yagihash/rivus]\n" + agents, "lowercase"},
		{"name differs from directory", validRoot, "name: other\nrepositories: [yagihash/rivus]\n" + agents, "must equal the directory name"},
		{"no repositories", validRoot, "name: rivus\n" + agents, "at least one repository"},
		{"bad repository", validRoot, "name: rivus\nrepositories: [rivus]\n" + agents, "must be owner/name"},
		{"no issuer", "version: 1\n", "name: rivus\nrepositories: [yagihash/rivus]\n" + agents, "github.issuer"},
		{"apps in cages.yaml's github", validRoot + "  user: alice\n", "name: rivus\nrepositories: [yagihash/rivus]\n" + agents, "user"},
		{"bad default", validRoot + "defaults: {github: {apps: {gate: {slug: \"a-gate[bot]\", id: 3}}}}\n", "name: rivus\nrepositories: [yagihash/rivus]\n" + agents, "defaults.github.apps.gate.slug"},
		{"no github in cage.yaml", validRoot, "name: rivus\nrepositories: [yagihash/rivus]\ndeveloper: {port: 18201}\nreviewer: {port: 18202}\n", "github.user"},
		{"bot user", validRoot, "name: rivus\nrepositories: [yagihash/rivus]\n" + strings.Replace(agents, "user: alice", "user: \"alice[bot]\"", 1), "github.user"},
		{"reviewer with [bot]", validRoot, "name: rivus\nrepositories: [yagihash/rivus]\n" + strings.Replace(agents, "slug: a-review,", "slug: \"a-review[bot]\",", 1), "github.apps.reviewer.slug"},
		{"capital slug", validRoot, "name: rivus\nrepositories: [yagihash/rivus]\n" + strings.Replace(agents, "slug: a-gate,", "slug: A-Gate,", 1), "github.apps.gate.slug"},
		{"no gate app", validRoot, "name: rivus\nrepositories: [yagihash/rivus]\n" + strings.Replace(agents, ", gate: {slug: a-gate, id: 3}", "", 1), "github.apps.gate.slug"},
		{"an App as a slug alone", validRoot, "name: rivus\nrepositories: [yagihash/rivus]\ndeveloper: {port: 18201}\nreviewer: {port: 18202}\ngithub: {user: alice, apps: {developer: a-dev, reviewer: {slug: a-review, id: 2}, gate: {slug: a-gate, id: 3}}}\n", "{slug: a-dev, id: <the App's ID>}"},
		{"no app id", validRoot, "name: rivus\nrepositories: [yagihash/rivus]\n" + strings.Replace(agents, "slug: a-gate, id: 3", "slug: a-gate", 1), "github.apps.gate.id"},
		{"no ports", validRoot, "name: rivus\nrepositories: [yagihash/rivus]\n" + who, "developer.port"},
		{"same ports", validRoot, "name: rivus\nrepositories: [yagihash/rivus]\ndeveloper: {port: 18201}\nreviewer: {port: 18201}\n" + who, "must differ"},
		{"planner on a role's port", validRoot, "name: rivus\nrepositories: [yagihash/rivus]\nplanner: {port: 18202}\n" + agents, "planner.port must differ"},
		{"planner without a port", validRoot, "name: rivus\nrepositories: [yagihash/rivus]\nplanner: {model: m}\n" + agents, "planner.port 0"},
		// An older cage's progress report: the error names the key to delete, and its line.
		{"report, which cage no longer has", validRoot, "name: rivus\nrepositories: [yagihash/rivus]\nreport: {interval: 6h}\n" + agents, "[3:1] unknown field \"report\""},
		{"relative allow_read", validRoot, "name: rivus\nrepositories: [yagihash/rivus]\nallow_read: [tools]\n" + agents, "must be absolute or start with ~/"},
		{"the home in allow_read", validRoot, "name: rivus\nrepositories: [yagihash/rivus]\nallow_read: [~/]\n" + agents, "would open the home"},
		{"small compact_window", validRoot, "name: rivus\nrepositories: [yagihash/rivus]\n" + strings.Replace(agents, "developer: {port: 18201}", "developer: {port: 18201, compact_window: 1000}", 1), "developer.compact_window 1000 is below 100000"},
		{"unknown effort", validRoot, "name: rivus\nrepositories: [yagihash/rivus]\n" + strings.Replace(agents, "developer: {port: 18201}", "developer: {port: 18201, effort: hard}", 1), "developer.effort \"hard\" must be one of"},
		{"unknown planner effort", validRoot, "name: rivus\nrepositories: [yagihash/rivus]\nplanner: {port: 18203, effort: hard}\n" + agents, "planner.effort \"hard\" must be one of"},
		{"relative go_mod_cache", validRoot, "name: rivus\nrepositories: [yagihash/rivus]\ngo_mod_cache: gomod\n" + agents, "go_mod_cache \"gomod\" must be absolute"},
		{"go_mod_cache and GOPROXY", validRoot, "name: rivus\nrepositories: [yagihash/rivus]\ngo_mod_cache: /tmp/gomod\nenv: {GOPROXY: \"off\"}\n" + agents, "env sets GOPROXY, which go_mod_cache sets"},
		{"negative parallel", validRoot, "name: rivus\nrepositories: [yagihash/rivus]\ndeveloper: {port: 18201, parallel: -1}\nreviewer: {port: 18202}\n" + who, "developer.parallel"},
		{"owner starts with a hyphen", validRoot, "name: rivus\nrepositories: [-acme/rivus]\n" + agents, "must be owner/name"},
		{"reviewer parallel 0", validRoot, "name: rivus\nrepositories: [yagihash/rivus]\ndeveloper: {port: 18201}\nreviewer: {port: 18202, parallel: 0}\n" + who, "reviewer.parallel 0 must be 1"},
		{"a reserved env", validRoot, "name: rivus\nrepositories: [yagihash/rivus]\nenv: {PATH: /x}\n" + agents, "env: PATH is set by cage"},
		{"a reserved role env", validRoot, "name: rivus\nrepositories: [yagihash/rivus]\ndeveloper: {port: 18201}\nreviewer: {port: 18202, env: {GH_TOKEN: x}}\n" + who, "reviewer.env: GH_TOKEN"},
		{"an unquoted env value", validRoot, "name: rivus\nrepositories: [yagihash/rivus]\nenv: {V: 0755}\n" + agents, "quote it"},
		{"duplicate repository", validRoot, "name: rivus\nrepositories: [yagihash/rivus, yagihash/rivus]\n" + agents, "more than once"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Load(writeWorkspace(t, tt.root, tt.project))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("Load error = %v, want it to contain %q", err, tt.want)
			}
		})
	}
}

func TestLoadNotAProject(t *testing.T) {
	if _, err := Load(t.TempDir()); err == nil {
		t.Error("Load of a directory without cage.yaml succeeded")
	}
}

// A string field holds what was written: a scalar YAML would turn into
// another string is refused, one that stays the same is taken.
func TestLoadKeepsUnquotedScalars(t *testing.T) {
	load := func(t *testing.T, command, model string) (*Workspace, error) {
		t.Helper()
		return Load(writeWorkspace(t, validRoot, "name: rivus\nrepositories: [yagihash/rivus]\n"+
			"gate:\n  stops:\n    - name: s\n      on_main: true\n      command: "+command+"\n"+
			"developer: {port: 18201, model: "+model+"}\nreviewer:\n  port: 18202\n  model:\n"+who))
	}
	for _, c := range []struct{ command, model, want string }{
		{"[go, test, -count, 010]", "opus", `gate.stops[0].command[3]: 010 would be read as "8"`},
		{"[x, 0x1F]", "opus", "command[1]: 0x1F"},
		{"[x, 1_000]", "opus", "command[1]: 1_000"},
		{"[x, .inf]", "opus", "command[1]: .inf"},
		{"\n        - x\n        - 3.10", "opus", "command[1]: 3.10"},
		{"[x, null]", "opus", "command[1]: an empty value or null"},
		{"[x, ~]", "opus", "command[1]: an empty value or null"},
		{"[x]", "3.10", `developer.model: 3.10 would be read as "3.1"`},
		{"[x]", "&m 0755", `developer.model: 0755 would be read as "493"`},
	} {
		if _, err := load(t, c.command, c.model); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("command %q, model %s: %v, want %q", c.command, c.model, err, c.want)
		}
	}
	w, err := load(t, `[go, test, -count, 1, true, 1.5, "010", '3.10', "null", "", -5]`, "5")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(w.Project.Gate.Stops[0].Command, "|"); got != "go|test|-count|1|true|1.5|010|3.10|null||-5" || w.Project.Developer.Model != "5" || w.Project.Reviewer.Model != "" {
		t.Errorf("command %s, models %q %q", got, w.Project.Developer.Model, w.Project.Reviewer.Model)
	}
}
