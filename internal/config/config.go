// Package config reads the harness configuration: cages.yaml at the root of a
// cages repository, and cage.yaml in each project directory under it.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"

	"github.com/goccy/go-yaml"
	"github.com/goccy/go-yaml/ast"
	"github.com/goccy/go-yaml/parser"

	"github.com/yagihash/cage/internal/agent"
	"github.com/yagihash/cage/internal/dispatch"
	"github.com/yagihash/cage/internal/gate"
	"github.com/yagihash/cage/internal/quota"
)

const (
	// RootFile marks the root of a cages repository.
	RootFile = "cages.yaml"
	// ProjectFile holds the configuration of one project.
	ProjectFile = "cage.yaml"
)

// Root is the content of cages.yaml: the values every project in the cages
// repository shares, and the defaults that
// setting up a project copies into its cage.yaml.
type Root struct {
	Version int `yaml:"version"`
	// GitHub is where the ID tokens come from.
	GitHub RootGitHub `yaml:"github"`
	// Usage is, by window of the Claude account's usage (five_hour,
	// seven_day), the percent at which every project's agents are held. A window it leaves out takes cage's
	// default (95 and 98).
	Usage quota.Limits `yaml:"usage"`
	// Defaults are copied into a new project's cage.yaml by the operator's
	// skill. cage never reads them at run time.
	Defaults Defaults `yaml:"defaults"`
}

// Defaults are cage.yaml's values a new project starts with.
type Defaults struct {
	GitHub Who `yaml:"github"`
}

// RootGitHub is cages.yaml's github section.
type RootGitHub struct {
	// Issuer is the issuer of the ID tokens: where this cages repository
	// publishes the JWKS.
	Issuer string `yaml:"issuer"`
	// Audience is ghmint's host name. Empty means the parts' default.
	Audience string `yaml:"audience"`
	// Endpoint is ghmint's token endpoint. Empty means https://<audience>/token.
	Endpoint string `yaml:"endpoint"`
}

// Who are the GitHub accounts of a project: the user and cage's Apps.
type Who struct {
	// User is the user's GitHub login: whose approval key changes need, and
	// whom the reviewer asks for a review.
	User string `yaml:"user"`
	// Apps are cage's GitHub Apps, one per role.
	Apps Apps `yaml:"apps"`
}

// App is one of cage's GitHub Apps.
type App struct {
	// Slug is the App's name, without [bot]. The parts tell the App's check
	// runs and reviews by it.
	Slug string `yaml:"slug"`
	// ID is the App's ID: a ruleset's integration_id and bypass actor. The
	// parts do not use it; the setup and its check do. A private App's ID
	// cannot be read with the user's login, so it is written here.
	ID int64 `yaml:"id"`
}

// UnmarshalYAML refuses the slug alone, the form before App IDs, with what
// to write instead.
func (a *App) UnmarshalYAML(b []byte) error {
	var slug string
	if err := yaml.Unmarshal(b, &slug); err == nil {
		return fmt.Errorf("an App is written {slug: %s, id: <the App's ID>}", slug)
	}
	type plain App
	var p plain
	if err := yaml.UnmarshalWithOptions(b, &p, yaml.DisallowUnknownField()); err != nil {
		return err
	}
	*a = App(p)
	return nil
}

// Apps are cage's GitHub Apps.
type Apps struct {
	Developer App `yaml:"developer"`
	Reviewer  App `yaml:"reviewer"`
	Gate      App `yaml:"gate"`
}

// Project is the content of cage.yaml: the values of one project.
type Project struct {
	// Name identifies the project. It must equal the name of the project
	// directory, and it names the project's runtime data directory.
	Name string `yaml:"name"`
	// Repositories are the GitHub repositories the project works on, as owner/name.
	Repositories []string `yaml:"repositories"`
	// GitHub are the user and the Apps of this project. Every part reads
	// them from here.
	GitHub Who `yaml:"github"`
	// Claude is the claude executable the agents run. Empty means the one
	// in PATH.
	Claude string `yaml:"claude"`
	// AllowRead are more places, directories or files, that the agents of
	// both roles may read in the sandbox, besides DefaultAllowRead. Each is absolute, or starts with ~/.
	AllowRead []string `yaml:"allow_read"`
	// GoModCache is a Go module cache (a GOMODCACHE) that the agents of
	// both roles read modules from before the network: it is read only
	// (added to allow_read), and GOPROXY is set to its cache/download
	// first, then the default proxy. Each agent still extracts what it uses
	// into its own task's cache. Absolute, or starts with ~/. Empty means
	// none.
	GoModCache string `yaml:"go_mod_cache"`
	// Env are environment variables for the agents of both roles. A
	// role's own env adds to it, and wins for a name in both.
	Env agent.Env `yaml:"env"`
	// Developer and Reviewer are how the agents of the two roles run.
	Developer Agents `yaml:"developer"`
	Reviewer  Agents `yaml:"reviewer"`
	// Planner is how the planner runs. Nil
	// means the project has no planner.
	Planner *Planner `yaml:"planner"`
	// Gate is what the gate does besides its checks.
	Gate Gate `yaml:"gate"`
	// Events is whether dispatch, the gate and cage review run a round at
	// once when GitHub tells that a pull request changed (GitHub's event
	// subscriptions, a preview; cage makes them with the user's gh login). Nil means
	// yes; false leaves it to the interval alone.
	Events *bool `yaml:"events"`
	// GoalTasks is when the operator is told that a goal has many tasks
	// (cage goal): past limit, 20 by default, and each step more, 10.
	GoalTasks dispatch.GoalTasks `yaml:"goal_tasks,omitempty"`
	// Operator is what the user lets the operator do in their place.
	Operator Operator `yaml:"operator"`
}

// Operator is what the user lets the operator do in their place, with the
// user's own GitHub login.
type Operator struct {
	// Approve lets the operator review cage's pull requests in the user's
	// place, with cage pr approve and cage pr request-changes. False means
	// the commands refuse.
	Approve bool `yaml:"approve"`
}

// Gate is the project's settings of the gate.
type Gate struct {
	// Stops are local commands whose failure stops every pull request
	// until they pass. They run outside the sandbox, as the
	// user, on a checkout of main.
	Stops []gate.StopCommand `yaml:"stops"`
	// UserReview is what needs the user's approval: "all" (the default,
	// key places, the reviewer's request and tagpr's release pull request)
	// or "guards" (only ghmint's policies, the CI workflow, the
	// project's own key places and tagpr's release pull request).
	UserReview string `yaml:"user_review,omitempty"`
	// CIWorkflow is the CI workflow: the CI check counts only as a job of
	// its run for the pull request, the guards mode asks the user for a
	// change to it, and dispatch waits longer for a run of it that is queued
	// or in progress. Empty means .github/workflows/ci.yml.
	CIWorkflow string `yaml:"ci_workflow,omitempty"`
	// TagprApp is read and ignored: cage 0.18.3 and 0.18.4 told tagpr's
	// release pull request by this App, and a cage.yaml written for them
	// still loads. The branch alone tells it now (gate.IsRelease).
	TagprApp string `yaml:"tagpr_app,omitempty"`
}

// Planner is how the project's one planner runs.
type Planner struct {
	// Port is the loopback port of the planner on the project's proxy.
	Port int `yaml:"port"`
	// Model is passed to claude as --model. Empty means claude's default.
	Model string `yaml:"model"`
	// Effort is passed to claude as --effort (agent.Efforts). Empty means
	// claude's default for the model.
	Effort string `yaml:"effort"`
	// Resources is as in Agents.
	Resources agent.Resources `yaml:"resources"`
}

// Agents is how the agents of one role run.
type Agents struct {
	// Port is the loopback port of the role on the project's proxy. Each
	// project running at once needs its own ports.
	Port int `yaml:"port"`
	// Model is passed to claude as --model. Empty means claude's default.
	Model string `yaml:"model"`
	// Effort is passed to claude as --effort (agent.Efforts). Empty means
	// claude's default for the model.
	Effort string `yaml:"effort"`
	// Parallel is how many agents of the role run at once. Nil means the
	// part's default.
	Parallel *int `yaml:"parallel"`
	// Env are environment variables for the role's agents, over the
	// project's env.
	Env agent.Env `yaml:"env"`
	// Resources is how much of the Mac the role's agents, and all they
	// start, may take. Empty means the QoS clamp utility.
	Resources agent.Resources `yaml:"resources"`
	// CompactWindow is the context size at which the role's sessions are
	// compacted (agent.Config's). 0 means agent.DefaultCompactWindow.
	CompactWindow int `yaml:"compact_window"`
}

// Workspace is a project directory inside a cages repository.
type Workspace struct {
	RootDir    string
	ProjectDir string
	Root       Root
	Project    Project
}

var (
	namePattern = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	// As the parts check it (dispatch, agent): the owner starts with a letter or digit.
	repoPattern  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9._-]+$`)
	loginPattern = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?$`)
	// GitHub gives App slugs in lower case; the gate compares them as they are.
	slugPattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)
)

// Load reads the project in dir and the cages repository that contains it.
// dir must be a project directory: it holds cage.yaml, and its parent holds cages.yaml.
func Load(dir string) (*Workspace, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	var p Project
	if err := decodeFile(filepath.Join(dir, ProjectFile), &p); err != nil {
		return nil, err
	}
	rootDir := filepath.Dir(dir)
	var r Root
	if err := decodeFile(filepath.Join(rootDir, RootFile), &r); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%s is not directly under a cages repository: %s not found in %s", dir, RootFile, rootDir)
		}
		return nil, err
	}
	w := &Workspace{RootDir: rootDir, ProjectDir: dir, Root: r, Project: p}
	if err := w.validate(); err != nil {
		return nil, err
	}
	return w, nil
}

// LoadRoot reads the cages.yaml in dir, a cages repository's root, on its
// own: for what needs only the root, such as the issuer.
func LoadRoot(dir string) (*Root, error) {
	var r Root
	if err := decodeFile(filepath.Join(dir, RootFile), &r); err != nil {
		return nil, err
	}
	if err := errors.Join(r.errors()...); err != nil {
		return nil, err
	}
	return &r, nil
}

func (r Root) errors() []error {
	var errs []error
	if r.Version != 1 {
		errs = append(errs, fmt.Errorf("%s: version must be 1, got %d", RootFile, r.Version))
	}
	g := r.GitHub
	if !strings.HasPrefix(g.Issuer, "https://") {
		errs = append(errs, fmt.Errorf("%s: github.issuer %q must be an https URL", RootFile, g.Issuer))
	}
	if g.Endpoint != "" && !strings.HasPrefix(g.Endpoint, "https://") {
		errs = append(errs, fmt.Errorf("%s: github.endpoint %q must be an https URL", RootFile, g.Endpoint))
	}
	for _, err := range r.Usage.Problems() {
		errs = append(errs, fmt.Errorf("%s: %w", RootFile, err))
	}
	// The defaults are only copied, so they may be left out; what is
	// there must still be a login or a slug.
	return append(errs, checkWho(RootFile, "defaults.github", r.Defaults.GitHub, true)...)
}

func (w *Workspace) validate() error {
	errs := w.Root.errors()
	p := w.Project
	errs = append(errs, checkWho(ProjectFile, "github", p.GitHub, false)...)
	switch {
	case p.Name == "":
		errs = append(errs, fmt.Errorf("%s: name is required", ProjectFile))
	case !namePattern.MatchString(p.Name):
		errs = append(errs, fmt.Errorf("%s: name %q must be lowercase letters, digits and single hyphens", ProjectFile, p.Name))
	case p.Name != filepath.Base(w.ProjectDir):
		errs = append(errs, fmt.Errorf("%s: name %q must equal the directory name %q", ProjectFile, p.Name, filepath.Base(w.ProjectDir)))
	}
	if len(p.Repositories) == 0 {
		errs = append(errs, fmt.Errorf("%s: repositories must list at least one repository", ProjectFile))
	}
	seen := map[string]bool{}
	for _, r := range p.Repositories {
		if !repoPattern.MatchString(r) {
			errs = append(errs, fmt.Errorf("%s: repository %q must be owner/name", ProjectFile, r))
		}
		if seen[r] {
			errs = append(errs, fmt.Errorf("%s: repository %q is listed more than once", ProjectFile, r))
		}
		seen[r] = true
	}
	// developer.parallel 0 pauses the dispatcher; the reviewer has no pause,
	// so 0 there would quietly run one.
	for _, r := range []struct {
		role string
		a    Agents
		min  int
	}{{"developer", p.Developer, 0}, {"reviewer", p.Reviewer, 1}} {
		if r.a.Port < 1024 || r.a.Port > 65535 {
			errs = append(errs, fmt.Errorf("%s: %s.port %d must be from 1024 to 65535", ProjectFile, r.role, r.a.Port))
		}
		if r.a.Parallel != nil && *r.a.Parallel < r.min {
			errs = append(errs, fmt.Errorf("%s: %s.parallel %d must be %d or more", ProjectFile, r.role, *r.a.Parallel, r.min))
		}
		if err := agent.CheckEnv(r.a.Env); err != nil {
			errs = append(errs, fmt.Errorf("%s: %s.env: %w", ProjectFile, r.role, err))
		}
		if err := r.a.Resources.Check(); err != nil {
			errs = append(errs, fmt.Errorf("%s: %s.%w", ProjectFile, r.role, err))
		}
		if err := agent.CheckEffort(r.a.Effort); err != nil {
			errs = append(errs, fmt.Errorf("%s: %s.%w", ProjectFile, r.role, err))
		}
	}
	if err := agent.CheckEnv(p.Env); err != nil {
		errs = append(errs, fmt.Errorf("%s: env: %w", ProjectFile, err))
	}
	if p.Developer.Port != 0 && p.Developer.Port == p.Reviewer.Port {
		errs = append(errs, fmt.Errorf("%s: developer.port and reviewer.port must differ", ProjectFile))
	}
	if p.Planner != nil {
		if err := p.Planner.Resources.Check(); err != nil {
			errs = append(errs, fmt.Errorf("%s: planner.%w", ProjectFile, err))
		}
		if err := agent.CheckEffort(p.Planner.Effort); err != nil {
			errs = append(errs, fmt.Errorf("%s: planner.%w", ProjectFile, err))
		}
	}
	if err := gate.ValidateStops(p.Gate.Stops); err != nil {
		errs = append(errs, fmt.Errorf("%s: gate.stops: %w", ProjectFile, err))
	}
	if err := gate.ValidateUserReview(p.Gate.UserReview, p.Gate.CIWorkflow); err != nil {
		errs = append(errs, fmt.Errorf("%s: gate.%w", ProjectFile, err))
	}
	if err := p.GoalTasks.Check(); err != nil {
		errs = append(errs, fmt.Errorf("%s: %w", ProjectFile, err))
	}
	if pl := p.Planner; pl != nil {
		switch {
		case pl.Port < 1024 || pl.Port > 65535:
			errs = append(errs, fmt.Errorf("%s: planner.port %d must be from 1024 to 65535", ProjectFile, pl.Port))
		case pl.Port == p.Developer.Port || pl.Port == p.Reviewer.Port:
			errs = append(errs, fmt.Errorf("%s: planner.port must differ from developer.port and reviewer.port", ProjectFile))
		}
	}
	// What else would open is refused when the agent starts (agent.yaml's
	// own checks); here, only what cage.yaml alone can tell.
	for _, a := range p.AllowRead {
		if err := checkReadPath("allow_read", a); err != nil {
			errs = append(errs, err)
		}
	}
	for _, r := range []struct {
		key string
		a   Agents
	}{{"developer", p.Developer}, {"reviewer", p.Reviewer}} {
		if w := r.a.CompactWindow; w != 0 && w < agent.MinCompactWindow {
			errs = append(errs, fmt.Errorf("%s: %s.compact_window %d is below %d, the least Claude Code takes", ProjectFile, r.key, w, agent.MinCompactWindow))
		}
	}
	if p.GoModCache != "" {
		if err := checkReadPath("go_mod_cache", p.GoModCache); err != nil {
			errs = append(errs, err)
		}
		// GOPROXY is what go_mod_cache sets: both would leave one unused.
		for _, e := range []struct {
			where string
			env   agent.Env
		}{{"env", p.Env}, {"developer.env", p.Developer.Env}, {"reviewer.env", p.Reviewer.Env}} {
			if _, ok := e.env["GOPROXY"]; ok {
				errs = append(errs, fmt.Errorf("%s: %s sets GOPROXY, which go_mod_cache sets: give one of them", ProjectFile, e.where))
			}
		}
	}
	return errors.Join(errs...)
}

// checkReadPath checks a place the agents may read, given at key: absolute
// or under ~/, and not the home directory or more.
func checkReadPath(key, a string) error {
	rest, home := strings.CutPrefix(a, "~/")
	switch {
	case !filepath.IsAbs(a) && !home:
		return fmt.Errorf("%s: %s %q must be absolute or start with ~/", ProjectFile, key, a)
	case home && (filepath.Clean(rest) == "." || strings.HasPrefix(filepath.Clean(rest), "..")), filepath.Clean(a) == "/":
		return fmt.Errorf("%s: %s %q would open the home directory or more", ProjectFile, key, a)
	}
	return nil
}

// checkWho checks a user's login and the Apps' slugs at prefix in file.
// With optional, an empty value passes.
func checkWho(file, prefix string, w Who, optional bool) []error {
	var errs []error
	// A slice, not a map: the errors come out in the same order every time.
	if !(optional && w.User == "") && !loginPattern.MatchString(w.User) {
		errs = append(errs, fmt.Errorf("%s: %s.user %q must be a GitHub login", file, prefix, w.User))
	}
	for _, f := range []struct {
		name string
		app  App
	}{{"developer", w.Apps.Developer}, {"reviewer", w.Apps.Reviewer}, {"gate", w.Apps.Gate}} {
		if optional && f.app == (App{}) {
			continue
		}
		if !slugPattern.MatchString(f.app.Slug) {
			errs = append(errs, fmt.Errorf("%s: %s.apps.%s.slug %q must be an App slug (lower case, without [bot])", file, prefix, f.name, f.app.Slug))
		}
		if f.app.ID <= 0 {
			errs = append(errs, fmt.Errorf("%s: %s.apps.%s.id must be the App's ID (on its settings page)", file, prefix, f.name))
		}
	}
	return errs
}

// decodeFile decodes a YAML file into v and rejects fields that v does not have.
func decodeFile(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := yaml.NewDecoder(bytes.NewReader(b), yaml.DisallowUnknownField()).Decode(v); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	f, err := parser.ParseBytes(b, 0)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	var errs []error
	if len(f.Docs) > 0 {
		errs = changedStrings(f.Docs[0].Body, reflect.ValueOf(v), "")
	}
	if len(errs) > 0 {
		return fmt.Errorf("%s: %w", path, errors.Join(errs...))
	}
	return nil
}

// changedStrings finds the scalars of n that v, decoded from it, holds as
// another string than the one written: YAML reads an unquoted 010 as the
// number 8 and 3.10 as 3.1, and a string field would take that. One that
// stays as written (18, true) passes. A null is an unset field, but in a list
// it would be an empty string that nobody wrote.
func changedStrings(n ast.Node, v reflect.Value, at string) []error {
	for v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return nil
		}
		v = v.Elem()
	}
	var errs []error
	switch n := n.(type) {
	case *ast.AnchorNode:
		return changedStrings(n.Value, v, at)
	case *ast.MappingValueNode:
		return changedStrings(ast.Mapping(n.Start, false, n), v, at)
	case *ast.MappingNode:
		for _, e := range n.Values {
			key := e.Key.GetToken().Value
			var f reflect.Value
			switch v.Kind() {
			case reflect.Struct:
				f = fieldOf(v, key)
			case reflect.Map:
				if v.Type().Key().Kind() == reflect.String {
					f = v.MapIndex(reflect.ValueOf(key).Convert(v.Type().Key()))
				}
			}
			if f.IsValid() {
				errs = append(errs, changedStrings(e.Value, f, strings.TrimPrefix(at+"."+key, "."))...)
			}
		}
	case *ast.SequenceNode:
		for i, e := range n.Values {
			if v.Kind() != reflect.Slice || i >= v.Len() {
				break
			}
			where := fmt.Sprintf("%s[%d]", at, i)
			if _, null := e.(*ast.NullNode); null && v.Index(i).Kind() == reflect.String {
				errs = append(errs, fmt.Errorf("%s: an empty value or null in a list of strings; quote it", where))
				continue
			}
			errs = append(errs, changedStrings(e, v.Index(i), where)...)
		}
	case *ast.IntegerNode, *ast.FloatNode, *ast.BoolNode, *ast.InfinityNode, *ast.NanNode:
		if written := n.GetToken().Value; v.Kind() == reflect.String && v.String() != written {
			errs = append(errs, fmt.Errorf("%s: %s would be read as %q; quote it", at, written, v.String()))
		}
	}
	return errs
}

// fieldOf is v's field that the YAML key names.
func fieldOf(v reflect.Value, key string) reflect.Value {
	for i := range v.NumField() {
		if name, _, _ := strings.Cut(v.Type().Field(i).Tag.Get("yaml"), ","); name == key {
			return v.Field(i)
		}
	}
	return reflect.Value{}
}
