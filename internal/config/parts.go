package config

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"github.com/goccy/go-yaml"

	"github.com/yagihash/cage/internal/agent"
	"github.com/yagihash/cage/internal/dispatch"
	"github.com/yagihash/cage/internal/gate"
	"github.com/yagihash/cage/internal/layout"
	"github.com/yagihash/cage/internal/proxy"
	"github.com/yagihash/cage/internal/review"
)

// The files in a project directory that the parts read, at fixed names.
const (
	DeveloperPrompt = "prompts/developer.md"
	ReviewerPrompt  = "prompts/reviewer.md"
	// PlannerPrompt is required with a planner, and Goals is what it plans
	// for: without it, the planner is not started. Only the user writes it.
	PlannerPrompt = "prompts/planner.md"

	// SkillsDir holds the project's skills for each agent: <role>/<name>/SKILL.md
	// under it, the role being developer, reviewer or planner.
	SkillsDir = "skills"
	Goals     = "goals.md"
	// GatePolicy is optional: without it, the gate has no project policy.
	GatePolicy = "policy/gate.rego"
)

// The roles' names in ID tokens (cage_role) and in the project's proxy.
// The dispatcher starts developers with DeveloperRole; review.yaml names
// ReviewerRole.
const (
	DeveloperRole = "dev"
	ReviewerRole  = "review"
	GateRole      = "gate"
	// PlannerRole has no App of cage's: its ghmint policy names none, and
	// ghmint gives its default App, read only.
	PlannerRole = "plan"
)

// The ghmint policies of the roles' tokens in the target repositories
// (.github/ghmint/<policy>.rego).
const (
	developerPolicy = "cage-developer"
	reviewerPolicy  = "cage-reviewer"
	// ReviewerReadPolicy is the reviewer agent's, in its sandbox: read
	// only. The reviews it decides are posted by cage review, outside the
	// sandbox, with reviewerPolicy's token, so that nothing the agent
	// runs from a pull request can post one.
	ReviewerReadPolicy = "cage-reviewer-read"
	gatePolicy         = "cage-gate"
	// PlannerPolicy is the planner's: it names no App, and gives read
	// only.
	PlannerPolicy = "cage-planner"
)

// Role is one of cage's roles that has a GitHub App.
type Role struct {
	// Name is the role as cage.yaml's github.apps names it.
	Name string
	// CageRole is the role in its ID tokens (cage_role).
	CageRole string
	// Policy is the ghmint policy of its tokens in a target repository.
	Policy string
	// Agent says whether the role is an agent's, which may not write
	// checks or statuses: only the gate reports cage/gate.
	Agent bool
}

// Roles are cage's roles that have a GitHub App, in a fixed order.
var Roles = []Role{
	{"developer", DeveloperRole, developerPolicy, true},
	{"reviewer", ReviewerRole, reviewerPolicy, true},
	{"gate", GateRole, gatePolicy, false},
}

// Of returns the App of role (a Role's Name).
func (a Apps) Of(role string) App {
	switch role {
	case "developer":
		return a.Developer
	case "reviewer":
		return a.Reviewer
	case "gate":
		return a.Gate
	}
	return App{}
}

// Parts are the parts' configuration files that cage up writes, in the
// parts' own formats. The paths are absolute.
type Parts struct {
	Dir                                                string
	Proxy, Developer, Reviewer, Gate, Review, Dispatch string
	// Planner is the planner's agent configuration; empty when the project
	// has no planner.
	Planner string
}

// AgentDataDir is the data_dir of the agents' configuration cage up
// writes: where the project's state store is. cage task, run in the project
// directory, opens the store there too.
func AgentDataDir(l layout.Layout) string { return l.Base }

// PartsDir is where cage up writes the parts' configuration: under the
// runtime data that agents do not see.
func PartsDir(l layout.Layout) string { return filepath.Join(l.State(), "config") }

// DeveloperPart is the developer's agent configuration that WriteParts
// writes into PartsDir(l).
func DeveloperPart(l layout.Layout) string { return filepath.Join(PartsDir(l), "agent-developer.yaml") }

// DefaultAllowRead is what the agents of every project may read besides
// cage.yaml's allow_read, and DefaultPath what is put on their PATH: the tools the agents are told to
// run, installed by the user's mise outside the sandbox. arbitre was named
// jactionlint before, and a Mac may still have only that one; a place that
// is not there does no harm.
var (
	DefaultAllowRead = []string{"~/.local/share/mise/installs/arbitre", "~/.local/share/mise/installs/jactionlint"}
	DefaultPath      = []string{"~/.local/share/mise/installs/arbitre/latest", "~/.local/share/mise/installs/jactionlint/latest"}
	// DeveloperSkills are the skills cage ships that the developer is given.
	DeveloperSkills = []string{"pr"}
)

// header starts every file WriteParts writes.
const header = "# Written by cage up from cages.yaml and cage.yaml; edits are lost at the next start.\n"

// WriteParts makes the parts' configuration from w and writes it into
// PartsDir(l), replacing what an earlier start wrote as a whole. The files
// are cage up's output, not to be edited by hand. Each is read back by its
// part before WriteParts returns.
func (w *Workspace) WriteParts(l layout.Layout) (Parts, error) {
	p := w.Project
	// How tasks map to repositories is not decided yet: one repository until then.
	if len(p.Repositories) != 1 {
		return Parts{}, fmt.Errorf("%s: cage up runs a project with one repository for now; this one has %d", ProjectFile, len(p.Repositories))
	}
	repo := p.Repositories[0]
	prompts := []string{DeveloperPrompt, ReviewerPrompt}
	if p.Planner != nil {
		prompts = append(prompts, PlannerPrompt)
	}
	for _, f := range prompts {
		fi, err := os.Stat(filepath.Join(w.ProjectDir, f))
		if err != nil {
			return Parts{}, fmt.Errorf("%s is required in the project directory: %w", f, err)
		}
		if !fi.Mode().IsRegular() {
			return Parts{}, fmt.Errorf("%s in the project directory is not a file", f)
		}
	}
	policyPath, err := w.gatePolicy()
	if err != nil {
		return Parts{}, err
	}
	claude, err := w.claude()
	if err != nil {
		return Parts{}, err
	}
	dir := PartsDir(l)
	ps := Parts{
		Dir:       dir,
		Proxy:     filepath.Join(dir, "proxy.yaml"),
		Developer: DeveloperPart(l),
		Reviewer:  filepath.Join(dir, "agent-reviewer.yaml"),
		Gate:      filepath.Join(dir, "gate.yaml"),
		Review:    filepath.Join(dir, "review.yaml"),
		Dispatch:  filepath.Join(dir, "dispatch.yaml"),
	}
	g := w.Root.GitHub
	gh := proxy.GitHubConfig{Repositories: []string{repo}, Issuer: g.Issuer, Audience: g.Audience, Endpoint: g.Endpoint}
	who := p.GitHub
	base := filepath.Join(l.Repos(), filepath.FromSlash(repo))
	allowRead := append(append([]string{filepath.Join(base, ".git", "objects")}, DefaultAllowRead...), p.AllowRead...)
	var goEnv map[string]string
	if p.GoModCache != "" {
		proxy, err := goModProxy(p.GoModCache)
		if err != nil {
			return Parts{}, err
		}
		allowRead = append(allowRead, p.GoModCache)
		goEnv = map[string]string{"GOPROXY": proxy}
	}
	agentFor := func(role string, a Agents) agent.Config {
		c := agent.Config{
			Proxy:         ps.Proxy,
			Worktree:      filepath.Join(l.Worktrees(), role),
			Claude:        claude,
			Model:         a.Model,
			Effort:        a.Effort,
			DataDir:       AgentDataDir(l),
			Tasks:         agent.Tasks{Repository: repo, Base: base},
			AllowRead:     slices.Clone(allowRead),
			Path:          DefaultPath,
			Env:           mergeEnv(mergeEnv(goEnv, p.Env), a.Env),
			Resources:     a.Resources,
			CompactWindow: a.CompactWindow,
			Skills:        filepath.Join(w.ProjectDir, SkillsDir, skillRole[role]),
		}
		if role == DeveloperRole {
			c.DefaultSkills = DeveloperSkills
		}
		if role == ReviewerRole {
			// A review is one session that is not resumed and seldom waits
			// 5 minutes between calls: the dearer 1h cache writes are not
			// earned back. A developer waits for tests and is resumed after
			// CI, and keeps claude's default.
			c.CacheTTL = "5m"
		}
		return c
	}
	reviewCfg := review.Config{
		GitHub: gh, Reviewer: who.Apps.Reviewer.Slug, Developer: who.Apps.Developer.Slug, User: who.User, Agent: ps.Reviewer, Role: ReviewerRole,
		TokenPolicy: reviewerPolicy, Prompt: filepath.Join(w.ProjectDir, ReviewerPrompt),
		LogDir: filepath.Join(l.State(), "reviews"), FollowUps: l.FollowUps(), Usage: l.State(), UserReview: p.Gate.UserReview, CIWorkflow: p.Gate.CIWorkflow,
	}
	if p.Reviewer.Parallel != nil {
		reviewCfg.Parallel = *p.Reviewer.Parallel
	}
	dispatchCfg := dispatch.Config{
		Agent: ps.Developer, Prompt: filepath.Join(w.ProjectDir, DeveloperPrompt),
		Repository: repo, Reviewer: who.Apps.Reviewer.Slug, Developer: who.Apps.Developer.Slug, User: who.User, Developers: p.Developer.Parallel,
		Usage: w.Root.Usage, GoalTasks: p.GoalTasks, Events: p.Events, CIWorkflow: p.Gate.CIWorkflow,
	}
	if p.Planner != nil {
		ps.Planner = filepath.Join(dir, "agent-planner.yaml")
		dispatchCfg.Planner, dispatchCfg.PlannerPrompt, dispatchCfg.Goals = ps.Planner, filepath.Join(w.ProjectDir, PlannerPrompt), filepath.Join(w.ProjectDir, Goals)
	}
	roles := map[string]proxy.RoleConfig{
		DeveloperRole: {Listen: fmt.Sprintf("127.0.0.1:%d", p.Developer.Port), Policy: developerPolicy},
		ReviewerRole:  {Listen: fmt.Sprintf("127.0.0.1:%d", p.Reviewer.Port), Policy: ReviewerReadPolicy},
	}
	if p.Planner != nil {
		// The planner reads the tasks it is not given whole (their bodies,
		// the ones that ended long ago) through its proxy: cage task show
		// and list in its sandbox.
		roles[PlannerRole] = proxy.RoleConfig{Listen: fmt.Sprintf("127.0.0.1:%d", p.Planner.Port), Policy: PlannerPolicy, Tasks: ps.Planner}
	}
	files := []struct {
		path string
		v    any
		load func(string) error
	}{
		{ps.Proxy, proxy.Config{
			CADir:  l.CA(),
			Roles:  roles,
			Log:    &proxy.LogConfig{Path: filepath.Join(l.Logs(), "access.jsonl")},
			GitHub: &gh,
		}, func(s string) error { _, err := proxy.LoadConfig(s); return err }},
		{ps.Developer, agentFor(DeveloperRole, p.Developer), func(s string) error { _, err := agent.LoadConfig(s); return err }},
		{ps.Reviewer, agentFor(ReviewerRole, p.Reviewer), func(s string) error { _, err := agent.LoadConfig(s); return err }},
		{ps.Gate, gate.Config{
			GitHub: gh, User: who.User, Reviewer: who.Apps.Reviewer.Slug, App: who.Apps.Gate.Slug, TokenPolicy: gatePolicy, Policy: policyPath,
			Tasks: ps.Developer, Stops: p.Gate.Stops, UserReview: p.Gate.UserReview, CIWorkflow: p.Gate.CIWorkflow,
		}, func(s string) error { _, err := gate.LoadConfig(s); return err }},
		{ps.Review, reviewCfg, func(s string) error { _, err := review.LoadConfig(s); return err }},
		{ps.Dispatch, dispatchCfg, func(s string) error { _, err := dispatch.LoadConfig(s); return err }},
	}

	if p.Planner != nil {
		// No tasks: a planner's run is not a task, and has no task's
		// worktree.
		pc := agentFor(PlannerRole, Agents{Port: p.Planner.Port, Model: p.Planner.Model, Effort: p.Planner.Effort, Resources: p.Planner.Resources})
		// env is for building and testing, which the planner does not do.
		pc.Env = nil
		pc.Tasks = agent.Tasks{}
		pc.TaskLookup = true
		files = append(files, struct {
			path string
			v    any
			load func(string) error
		}{ps.Planner, pc, func(s string) error { _, err := agent.LoadConfig(s); return err }})
	}

	// Write the whole set into a fresh directory, then put it in place:
	// a failure part way leaves the earlier set as it was.
	if err := layout.EnsurePrivateDir(l.State()); err != nil {
		return Parts{}, err
	}
	tmp, err := os.MkdirTemp(l.State(), ".config-")
	if err != nil {
		return Parts{}, err
	}
	defer os.RemoveAll(tmp)
	for _, f := range files {
		b, err := marshalPart(f.v)
		if err != nil {
			return Parts{}, fmt.Errorf("%s: %w", f.path, err)
		}
		if err := os.WriteFile(filepath.Join(tmp, filepath.Base(f.path)), append([]byte(header), b...), 0o600); err != nil {
			return Parts{}, err
		}
	}
	old := tmp + ".old"
	if err := os.Rename(dir, old); err != nil && !errors.Is(err, os.ErrNotExist) {
		return Parts{}, err
	}
	if err := os.Rename(tmp, dir); err != nil {
		return Parts{}, errors.Join(err, os.Rename(old, dir))
	}
	os.RemoveAll(old)
	// A file its part refuses would only show when that part starts.
	for _, f := range files {
		if err := f.load(f.path); err != nil {
			return Parts{}, fmt.Errorf("cage made a configuration its part refuses: %w", err)
		}
	}
	return ps, nil
}

// marshalPart writes a part's configuration so that the part reads the same
// values back: every string is quoted (JSON is YAML), since the encoder
// writes some strings plain that the decoder changes (a tab goes, .inf
// becomes +Inf). What still would not come back the same is refused.
func marshalPart(v any) ([]byte, error) {
	b, err := yaml.MarshalWithOptions(v, yaml.JSON())
	if err != nil {
		return nil, err
	}
	back := reflect.New(reflect.TypeOf(v))
	if err := yaml.UnmarshalWithOptions(b, back.Interface(), yaml.DisallowUnknownField()); err != nil {
		return nil, err
	}
	again, err := yaml.MarshalWithOptions(back.Elem().Interface(), yaml.JSON())
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(b, again) {
		return nil, errors.New("a value of cages.yaml or cage.yaml cannot be written so that it reads back the same (is it all UTF-8?)")
	}
	return b, nil
}

// gatePolicy returns the project's gate policy, or "" when the project has
// none. A policy/gate.rego that is there but cannot be read is an error,
// never "no policy": the gate would then pass what the policy stops.
func (w *Workspace) gatePolicy() (string, error) {
	path := filepath.Join(w.ProjectDir, GatePolicy)
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return "", nil
	} else if err != nil {
		return "", err
	}
	fi, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("%s: %w", GatePolicy, err)
	}
	if !fi.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a file", GatePolicy)
	}
	return path, nil
}

// claude resolves cage.yaml's claude: ~/ is the home directory, and a
// relative path with a slash is relative to the project directory. A bare
// name is looked up in PATH by the agent part.
func (w *Workspace) claude() (string, error) {
	c := w.Project.Claude
	if rest, ok := strings.CutPrefix(c, "~/"); ok {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		return filepath.Join(home, rest), nil
	}
	if strings.HasPrefix(c, "~") {
		return "", fmt.Errorf("%s: claude %q: only ~/ is expanded", ProjectFile, c)
	}
	if c != "" && strings.ContainsRune(c, '/') && !filepath.IsAbs(c) {
		return filepath.Join(w.ProjectDir, c), nil
	}
	return c, nil
}

// skillRole is the directory under SkillsDir of each role's skills.
var skillRole = map[string]string{DeveloperRole: "developer", ReviewerRole: "reviewer", PlannerRole: "planner"}

// goModProxy is the GOPROXY for cage.yaml's go_mod_cache, the module cache
// at dir: the modules it has were downloaded into its cache/download, which
// the go command reads as a proxy; what it does not have comes from the
// default proxy, as without it. A version list the cache has (@v/list) is
// answered from it too: the go command goes on to the next proxy only for
// what the first does not have.
func goModProxy(dir string) (string, error) {
	if rest, ok := strings.CutPrefix(dir, "~/"); ok {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		dir = filepath.Join(home, rest)
	}
	dl := filepath.Join(dir, "cache", "download")
	if fi, err := os.Stat(dl); err != nil || !fi.IsDir() {
		return "", fmt.Errorf("%s: go_mod_cache %s has no cache/download: it must be a Go module cache (a GOMODCACHE)", ProjectFile, dir)
	}
	if strings.ContainsAny(dl, ",|") {
		return "", fmt.Errorf("%s: go_mod_cache %s has a comma or a bar, which GOPROXY cannot hold", ProjectFile, dir)
	}
	// Escaped as a URL: a # or ? in the path would end it.
	return (&url.URL{Scheme: "file", Path: filepath.ToSlash(dl)}).String() + ",https://proxy.golang.org,direct", nil
}

// mergeEnv is the project's env with the role's over it; nil if both are
// empty, so that agent.yaml says nothing of it.
func mergeEnv(project, role map[string]string) map[string]string {
	if len(project)+len(role) == 0 {
		return nil
	}
	m := maps.Clone(project)
	if m == nil {
		m = map[string]string{}
	}
	maps.Copy(m, role)
	return m
}
