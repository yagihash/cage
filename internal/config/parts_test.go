package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/yagihash/cage/internal/agent"
	"github.com/yagihash/cage/internal/dispatch"
	"github.com/yagihash/cage/internal/gate"
	"github.com/yagihash/cage/internal/layout"
	"github.com/yagihash/cage/internal/proxy"
	"github.com/yagihash/cage/internal/quota"
	"github.com/yagihash/cage/internal/review"
)

func writePrompts(t *testing.T, dir string, files ...string) {
	t.Helper()
	for _, f := range files {
		p := filepath.Join(dir, f)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// Every file cage up writes is read back by its own part, with
// the values of cages.yaml and cage.yaml in it. allow_read goes to both
// roles after the defaults; env goes to both, under a role's own.
func TestWriteParts(t *testing.T) {
	dir := writeWorkspace(t, validRoot, "name: rivus\nrepositories: [yagihash/rivus]\nclaude: ~/bin/claude\nallow_read: [~/tools, /opt/x/tool.conf]\nenv: {A: project, B: project, V: \"3.10\"}\n"+
		"developer: {port: 18201, model: m-dev, effort: high, parallel: 3, env: {B: dev}}\nreviewer: {port: 18202, model: m-review, parallel: 2}\n"+who)
	writePrompts(t, dir, DeveloperPrompt, ReviewerPrompt, GatePolicy)
	w, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	// The agent part resolves symbolic links (/var is /private/var on macOS).
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	l := layout.Layout{Base: filepath.Join(tmp, "rivus")}
	ps, err := w.WriteParts(l)
	if err != nil {
		t.Fatalf("WriteParts: %v", err)
	}
	if fi, err := os.Stat(ps.Dir); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("parts dir: %v, %v", fi, err)
	}
	// The agent part resolves symbolic links, in the home directory too.
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	if h, err := filepath.EvalSymlinks(home); err == nil {
		home = h
	}
	base := filepath.Join(l.Repos(), "yagihash", "rivus")

	p, err := proxy.LoadConfig(ps.Proxy)
	if err != nil {
		t.Fatalf("proxy: %v", err)
	}
	if p.Roles["dev"].Listen != "127.0.0.1:18201" || p.Roles["dev"].Policy != "cage-developer" ||
		p.Roles["review"].Listen != "127.0.0.1:18202" || p.Roles["review"].Policy != "cage-reviewer-read" ||
		p.CADir != l.CA() || p.GitHub.Issuer != "https://example.github.io/cages" || p.GitHub.Repositories[0] != "yagihash/rivus" {
		t.Errorf("proxy = %+v", p)
	}

	for _, tt := range []struct{ path, model, effort, cacheTTL, worktree, b string }{
		{ps.Developer, "m-dev", "high", "", "dev", "dev"}, {ps.Reviewer, "m-review", "", "5m", "review", "project"},
	} {
		a, err := agent.LoadConfig(tt.path)
		if err != nil {
			t.Fatalf("agent: %v", err)
		}
		if a.Proxy != ps.Proxy || a.Model != tt.model || a.Effort != tt.effort || a.CacheTTL != tt.cacheTTL || a.Claude != filepath.Join(home, "bin", "claude") ||
			a.DataDir != l.Base || a.Worktree != filepath.Join(l.Worktrees(), tt.worktree) ||
			a.Tasks.Repository != "yagihash/rivus" || a.Tasks.Base != base ||
			strings.Join(a.AllowRead, " ") != strings.Join([]string{filepath.Join(base, ".git", "objects"),
				filepath.Join(home, ".local/share/mise/installs/arbitre"), filepath.Join(home, ".local/share/mise/installs/jactionlint"),
				filepath.Join(home, "tools"), "/opt/x/tool.conf"}, " ") ||
			len(a.Path) != 2 || !strings.HasPrefix(a.Path[0], filepath.Join(home, ".local/share/mise/installs/arbitre")) ||
			!strings.HasPrefix(a.Path[1], filepath.Join(home, ".local/share/mise/installs/jactionlint")) {
			t.Errorf("agent %s = %+v", tt.path, a)
		}
		// The role's env wins over the project's.
		if len(a.Env) != 3 || a.Env["V"] != "3.10" || a.Env["A"] != "project" || a.Env["B"] != tt.b {
			t.Errorf("agent %s env = %v", tt.path, a.Env)
		}
	}

	g, err := gate.LoadConfig(ps.Gate)
	if err != nil {
		t.Fatalf("gate: %v", err)
	}
	if g.User != "alice" || g.Reviewer != "a-review" || g.ReviewerLogin() != "a-review[bot]" || g.App != "a-gate" || g.TokenPolicy != "cage-gate" ||
		g.Policy != filepath.Join(dir, GatePolicy) {
		t.Errorf("gate = %+v", g)
	}

	r, err := review.LoadConfig(ps.Review)
	if err != nil {
		t.Fatalf("review: %v", err)
	}
	if r.Agent != ps.Reviewer || r.Role != "review" || r.Prompt != filepath.Join(dir, ReviewerPrompt) ||
		r.Parallel != 2 || r.FollowUps != l.FollowUps() || r.Reviewer != "a-review" || r.User != "alice" || r.DeveloperLogin() != "a-dev[bot]" {
		t.Errorf("review = %+v", r)
	}

	d, err := dispatch.LoadConfig(ps.Dispatch)
	if err != nil {
		t.Fatalf("dispatch: %v", err)
	}
	if d.Agent != ps.Developer || d.Prompt != filepath.Join(dir, DeveloperPrompt) || d.Repository != "yagihash/rivus" || d.Reviewer != "a-review" || d.User != "alice" || d.DeveloperLogin() != "a-dev[bot]" ||
		d.Developers == nil || *d.Developers != 3 {
		t.Errorf("dispatch = %+v", d)
	}
	// No gate.ci_workflow: dispatch reads the default CI workflow, and the
	// gate's CI check.
	if d.CIWorkflowPath() != gate.DefaultCIWorkflow || d.CI != g.CI {
		t.Errorf("dispatch's CI = %+v, %q; gate's %+v", d.CI, d.CIWorkflowPath(), g.CI)
	}
}

func TestWritePartsDefaults(t *testing.T) {
	dir := writeWorkspace(t, validRoot, "name: rivus\nrepositories: [yagihash/rivus]\n"+agents)
	writePrompts(t, dir, DeveloperPrompt, ReviewerPrompt)
	w, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	ps, err := w.WriteParts(layout.Layout{Base: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	g, err := gate.LoadConfig(ps.Gate)
	if err != nil || g.Policy != "" {
		t.Errorf("gate without policy/gate.rego: %+v, %v", g, err)
	}
	d, err := dispatch.LoadConfig(ps.Dispatch)
	if err != nil || d.Developers != nil {
		t.Errorf("dispatch without parallel: %+v, %v", d, err)
	}
	r, err := review.LoadConfig(ps.Review)
	if err != nil || r.Parallel != 1 {
		t.Errorf("review without parallel: %+v, %v", r, err)
	}
}

func TestWritePartsRefuses(t *testing.T) {
	for _, tt := range []struct {
		name, project string
		files         []string
		want          string
	}{
		{"two repositories", "name: rivus\nrepositories: [yagihash/rivus, yagihash/rivus-web]\n" + agents, []string{DeveloperPrompt, ReviewerPrompt}, "one repository"},
		{"no developer prompt", "name: rivus\nrepositories: [yagihash/rivus]\n" + agents, []string{ReviewerPrompt}, DeveloperPrompt},
		{"no reviewer prompt", "name: rivus\nrepositories: [yagihash/rivus]\n" + agents, []string{DeveloperPrompt}, ReviewerPrompt},
		{"prompt is a directory", "name: rivus\nrepositories: [yagihash/rivus]\n" + agents, []string{DeveloperPrompt + "/x", ReviewerPrompt}, "not a file"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := writeWorkspace(t, validRoot, tt.project)
			writePrompts(t, dir, tt.files...)
			w, err := Load(dir)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := w.WriteParts(layout.Layout{Base: t.TempDir()}); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("WriteParts error = %v, want %q", err, tt.want)
			}
		})
	}
}

// A policy/gate.rego that is there but cannot be read stops cage up: the
// gate must never start without the project's policy by mistake.
func TestWritePartsBrokenGatePolicy(t *testing.T) {
	dir := writeWorkspace(t, validRoot, "name: rivus\nrepositories: [yagihash/rivus]\n"+agents)
	writePrompts(t, dir, DeveloperPrompt, ReviewerPrompt)
	if err := os.MkdirAll(filepath.Join(dir, "policy"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "moved.rego"), filepath.Join(dir, GatePolicy)); err != nil {
		t.Fatal(err)
	}
	w, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.WriteParts(layout.Layout{Base: t.TempDir()}); err == nil || !strings.Contains(err.Error(), GatePolicy) {
		t.Errorf("WriteParts error = %v, want one about %s", err, GatePolicy)
	}
}

// A second start replaces the whole set, and leaves no temporary files.
func TestWritePartsReplaces(t *testing.T) {
	dir := writeWorkspace(t, validRoot, "name: rivus\nrepositories: [yagihash/rivus]\n"+agents)
	writePrompts(t, dir, DeveloperPrompt, ReviewerPrompt)
	w, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	l := layout.Layout{Base: t.TempDir()}
	for range 2 {
		if _, err := w.WriteParts(l); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := os.ReadDir(l.State())
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "config" {
		t.Errorf("state/ has %v, want only config", entries)
	}
	files, err := os.ReadDir(PartsDir(l))
	if err != nil || len(files) != 6 {
		t.Errorf("config/ has %v (%v), want 6 files", files, err)
	}
}

// With a planner, cage up writes its agent
// configuration and its role on the proxy, and needs its prompt; without
// one, neither is written.
func TestWritePartsWithAPlanner(t *testing.T) {
	dir := writeWorkspace(t, validRoot, "name: rivus\nrepositories: [yagihash/rivus]\nplanner: {port: 18203, model: m-plan, effort: low}\nenv: {A: x}\n"+agents)
	writePrompts(t, dir, DeveloperPrompt, ReviewerPrompt)
	w, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	l := layout.Layout{Base: filepath.Join(tmp, "rivus")}
	if _, err := w.WriteParts(l); err == nil || !strings.Contains(err.Error(), PlannerPrompt) {
		t.Fatalf("without the planner's prompt: %v", err)
	}
	writePrompts(t, dir, PlannerPrompt)
	ps, err := w.WriteParts(l)
	if err != nil {
		t.Fatal(err)
	}
	a, err := agent.LoadConfig(ps.Planner)
	if err != nil || a.Model != "m-plan" || a.Effort != "low" || a.CacheTTL != "" || a.Worktree != filepath.Join(l.Worktrees(), PlannerRole) || a.Tasks.Repository != "" || len(a.Env) != 0 || !a.TaskLookup {
		t.Errorf("planner = %+v, %v", a, err)
	}
	// The planner reads the tasks through its proxy; no other role does.
	p, err := proxy.LoadConfig(ps.Proxy)
	if err != nil || p.Roles[PlannerRole].Listen != "127.0.0.1:18203" || p.Roles[PlannerRole].Policy != "cage-planner" || p.Roles[PlannerRole].Tasks != ps.Planner {
		t.Errorf("proxy roles = %+v, %v", p.Roles, err)
	}
	for _, role := range []string{DeveloperRole, ReviewerRole} {
		if p.Roles[role].Tasks != "" {
			t.Errorf("the %s role's proxy answers the tasks", role)
		}
	}
	for _, path := range []string{ps.Developer, ps.Reviewer} {
		if c, err := agent.LoadConfig(path); err != nil || c.TaskLookup {
			t.Errorf("%s has task_lookup (%v)", path, err)
		}
	}
	dc, err := dispatch.LoadConfig(ps.Dispatch)
	if err != nil || dc.Planner != ps.Planner || dc.Goals != filepath.Join(dir, Goals) || dc.PlannerPrompt != filepath.Join(dir, PlannerPrompt) {
		t.Errorf("dispatch = %+v, %v", dc, err)
	}

	dir = writeWorkspace(t, validRoot, "name: rivus\nrepositories: [yagihash/rivus]\n"+agents)
	writePrompts(t, dir, DeveloperPrompt, ReviewerPrompt)
	if w, err = Load(dir); err != nil {
		t.Fatal(err)
	}
	if ps, err = w.WriteParts(l); err != nil || ps.Planner != "" {
		t.Errorf("without a planner: %q, %v", ps.Planner, err)
	}
	if p, _ := proxy.LoadConfig(ps.Proxy); len(p.Roles) != 2 {
		t.Errorf("proxy roles without a planner = %v", p.Roles)
	}
}

// cage.yaml's gate.stops go to gate.yaml, and a bad one is refused.
func TestWritePartsWithStops(t *testing.T) {
	stops := "gate:\n  stops:\n    - {name: main-ci, command: [gh, run, list], every: 10m, timeout: 1m}\n    - {name: regress, command: [make, regress], on_main: true}\n"
	dir := writeWorkspace(t, validRoot, "name: rivus\nrepositories: [yagihash/rivus]\n"+stops+agents)
	writePrompts(t, dir, DeveloperPrompt, ReviewerPrompt)
	w, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ps, err := w.WriteParts(layout.Layout{Base: filepath.Join(tmp, "rivus")})
	if err != nil {
		t.Fatal(err)
	}
	g, err := gate.LoadConfig(ps.Gate)
	if err != nil || len(g.Stops) != 2 || g.Stops[0].Every != 10*time.Minute || g.Stops[0].Timeout != time.Minute || !g.Stops[1].OnMain || g.Stops[1].Command[1] != "regress" {
		t.Errorf("stops = %+v, %v", g.Stops, err)
	}
	bad := writeWorkspace(t, validRoot, "name: rivus\nrepositories: [yagihash/rivus]\ngate: {stops: [{name: a, command: [x], on_main: true, every: 1m}]}\n"+agents)
	if _, err := Load(bad); err == nil || !strings.Contains(err.Error(), "gate.stops") {
		t.Errorf("both on_main and every: %v", err)
	}
}

// A cage.yaml from 0.18.x that still has gate.tagpr_app loads: the
// release pull request is told by its branch alone now.
func TestALeftOverTagprAppLoads(t *testing.T) {
	dir := writeWorkspace(t, validRoot, "name: rivus\nrepositories: [yagihash/rivus]\ngate: {tagpr_app: yagihash-ghmint}\n"+agents)
	writePrompts(t, dir, DeveloperPrompt, ReviewerPrompt)
	if _, err := Load(dir); err != nil {
		t.Fatal(err)
	}
}

// A role's resources go to its agent.yaml; a value cage does not know is
// refused.
func TestWritePartsWithResources(t *testing.T) {
	project := "name: rivus\nrepositories: [yagihash/rivus]\n" + strings.Replace(agents, "developer: {port: 18201}", "developer: {port: 18201, resources: {qos: background, io: throttle}}", 1)
	dir := writeWorkspace(t, validRoot, project)
	writePrompts(t, dir, DeveloperPrompt, ReviewerPrompt)
	w, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ps, err := w.WriteParts(layout.Layout{Base: filepath.Join(tmp, "rivus")})
	if err != nil {
		t.Fatal(err)
	}
	dev, err := agent.LoadConfig(ps.Developer)
	if err != nil || dev.Resources != (agent.Resources{QoS: "background", IO: "throttle"}) {
		t.Errorf("developer: %+v, %v", dev.Resources, err)
	}
	rev, err := agent.LoadConfig(ps.Reviewer)
	if err != nil || rev.Resources != (agent.Resources{}) || rev.Resources.Clamp() != "utility" {
		t.Errorf("reviewer: %+v, %v", rev.Resources, err)
	}
	bad := writeWorkspace(t, validRoot, "name: rivus\nrepositories: [yagihash/rivus]\n"+strings.Replace(agents, "reviewer: {port: 18202}", "reviewer: {port: 18202, resources: {qos: fast}}", 1))
	if _, err := Load(bad); err == nil || !strings.Contains(err.Error(), "reviewer.resources.qos") {
		t.Errorf("an unknown qos: %v", err)
	}
}

// cages.yaml's usage goes to dispatch.yaml, and review.yaml says where the
// dispatcher keeps the hold; a limit out of
// 1 to 100, or for a window cage does not know, is refused.
func TestWritePartsWithUsage(t *testing.T) {
	dir := writeWorkspace(t, validRoot+"usage: {seven_day: 90}\n", "name: rivus\nrepositories: [yagihash/rivus]\n"+agents)
	writePrompts(t, dir, DeveloperPrompt, ReviewerPrompt)
	w, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	l := layout.Layout{Base: filepath.Join(tmp, "rivus")}
	ps, err := w.WriteParts(l)
	if err != nil {
		t.Fatal(err)
	}
	d, err := dispatch.LoadConfig(ps.Dispatch)
	if err != nil || len(d.Usage) != 1 || d.Usage[quota.SevenDay] != 90 {
		t.Errorf("dispatch usage = %v, %v", d.Usage, err)
	}
	r, err := review.LoadConfig(ps.Review)
	if err != nil || r.Usage != l.State() {
		t.Errorf("review usage = %q, %v", r.Usage, err)
	}
	two := writeWorkspace(t, validRoot+"usage: {seven_day: 0, five_hour: 101}\n", "name: rivus\nrepositories: [yagihash/rivus]\n"+agents)
	if _, err := Load(two); err == nil || strings.Count(err.Error(), "cages.yaml: usage:") != 2 {
		t.Errorf("each wrong limit is said with its file: %v", err)
	}
	for _, bad := range []string{"usage: {seven_day: 0}\n", "usage: {five_hour: 101}\n", "usage: {seven_day_opus: 90}\n"} {
		dir := writeWorkspace(t, validRoot+bad, "name: rivus\nrepositories: [yagihash/rivus]\n"+agents)
		if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), "cages.yaml: usage:") {
			t.Errorf("%s: %v", strings.TrimSpace(bad), err)
		}
	}
}

func TestEveryRoleHasASkillsDirectoryAndOnlyTheDeveloperHasDefaults(t *testing.T) {
	for _, role := range []string{DeveloperRole, ReviewerRole, PlannerRole} {
		if skillRole[role] == "" {
			t.Errorf("role %s has no skills directory", role)
		}
	}
	if !slices.Equal(DeveloperSkills, []string{"pr"}) {
		t.Errorf("DeveloperSkills = %v", DeveloperSkills)
	}
}

// cage.yaml's gate.user_review and gate.ci_workflow go to gate.yaml, and
// user_review to review.yaml; a bad one is refused.
func TestWritePartsWithUserReview(t *testing.T) {
	body := "gate: {user_review: guards, ci_workflow: .github/workflows/test.yml}\n"
	dir := writeWorkspace(t, validRoot, "name: rivus\nrepositories: [yagihash/rivus]\n"+body+agents)
	writePrompts(t, dir, DeveloperPrompt, ReviewerPrompt)
	w, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ps, err := w.WriteParts(layout.Layout{Base: filepath.Join(tmp, "rivus")})
	if err != nil {
		t.Fatal(err)
	}
	g, err := gate.LoadConfig(ps.Gate)
	if err != nil || g.UserReview != "guards" || g.CIWorkflow != ".github/workflows/test.yml" {
		t.Errorf("gate = %+v, %v", g, err)
	}
	r, err := review.LoadConfig(ps.Review)
	if err != nil || r.UserReview != "guards" {
		t.Errorf("review = %+v, %v", r, err)
	}
	// dispatch reads the same CI workflow, and the same CI check as the gate.
	d, err := dispatch.LoadConfig(ps.Dispatch)
	if err != nil || d.CIWorkflowPath() != ".github/workflows/test.yml" || d.CI != g.CI {
		t.Errorf("dispatch = %+v, %v; gate's CI %+v", d, err, g.CI)
	}
	for _, bad := range []string{"gate: {user_review: some}\n", "gate: {ci_workflow: ../test.yml}\n"} {
		d := writeWorkspace(t, validRoot, "name: rivus\nrepositories: [yagihash/rivus]\n"+bad+agents)
		if _, err := Load(d); err == nil || !strings.Contains(err.Error(), "gate.") {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

// cage.yaml's events goes to dispatch.yaml; it is on when cage.yaml says nothing.
func TestWritePartsWithEvents(t *testing.T) {
	for _, tc := range []struct {
		line string
		want bool
	}{{"", true}, {"events: false\n", false}, {"events: true\n", true}} {
		dir := writeWorkspace(t, validRoot, "name: rivus\nrepositories: [yagihash/rivus]\n"+tc.line+agents)
		writePrompts(t, dir, DeveloperPrompt, ReviewerPrompt)
		w, err := Load(dir)
		if err != nil {
			t.Fatal(err)
		}
		tmp, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		ps, err := w.WriteParts(layout.Layout{Base: filepath.Join(tmp, "rivus")})
		if err != nil {
			t.Fatal(err)
		}
		d, err := dispatch.LoadConfig(ps.Dispatch)
		if err != nil || d.EventsOn() != tc.want {
			t.Errorf("%q: events on = %v, %v", tc.line, d.EventsOn(), err)
		}
	}
}

// go_mod_cache is read only for both roles, and GOPROXY reads its
// cache/download before the default proxy; a directory that is no module
// cache is refused when the parts are written.
func TestWritePartsWithGoModCache(t *testing.T) {
	cache, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(cache, "cache", "download"), 0o755); err != nil {
		t.Fatal(err)
	}
	dir := writeWorkspace(t, validRoot, "name: rivus\nrepositories: [yagihash/rivus]\ngo_mod_cache: "+cache+"\nenv: {A: b}\n"+agents)
	writePrompts(t, dir, DeveloperPrompt, ReviewerPrompt)
	w, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ps, err := w.WriteParts(layout.Layout{Base: filepath.Join(tmp, "rivus")})
	if err != nil {
		t.Fatal(err)
	}
	want := "file://" + filepath.ToSlash(filepath.Join(cache, "cache", "download")) + ",https://proxy.golang.org,direct"
	for _, p := range []string{ps.Developer, ps.Reviewer} {
		c, err := agent.LoadConfig(p)
		if err != nil {
			t.Fatal(err)
		}
		if c.Env["GOPROXY"] != want || c.Env["A"] != "b" || !slices.Contains(c.AllowRead, cache) {
			t.Errorf("%s: env %v, allow_read %v", p, c.Env, c.AllowRead)
		}
	}
	// A # in the path is escaped, not taken for the URL's end.
	odd := filepath.Join(cache, "a#b")
	os.MkdirAll(filepath.Join(odd, "cache", "download"), 0o755)
	if got, err := goModProxy(odd); err != nil || !strings.HasPrefix(got, "file://"+filepath.ToSlash(cache)+"/a%23b/cache/download,") {
		t.Errorf("proxy of %s: %s, %v", odd, got, err)
	}
	if err := os.RemoveAll(filepath.Join(cache, "cache")); err != nil {
		t.Fatal(err)
	}
	if _, err := w.WriteParts(layout.Layout{Base: filepath.Join(tmp, "rivus")}); err == nil || !strings.Contains(err.Error(), "has no cache/download") {
		t.Errorf("a directory that is no module cache: %v", err)
	}
}

// The parts read the values cage.yaml has, whatever characters are in them.
func TestWritePartsKeepsTheValues(t *testing.T) {
	odd := []string{"a\tb", "\t", "a\r\nb", "\n", ".inf", "010", "null", "# x", "a: b", `\t "q" 'r'`, "\u2028", "\x1b", "é😀", " x ", ""}
	w, err := Load(writeWorkspace(t, validRoot, "name: rivus\nrepositories: [yagihash/rivus]\nenv: {SEP: \"a\\tb\", LIMIT: \".inf\"}\n"+agents))
	if err != nil {
		t.Fatal(err)
	}
	writePrompts(t, w.ProjectDir, DeveloperPrompt, ReviewerPrompt)
	w.Project.Gate.Stops = []gate.StopCommand{{Name: "s", Command: append([]string{"x"}, odd...), OnMain: true}}
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	l := layout.Layout{Base: filepath.Join(tmp, "rivus")}
	ps, err := w.WriteParts(l)
	if err != nil {
		t.Fatal(err)
	}
	g, err := gate.LoadConfig(ps.Gate)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(g.Stops[0].Command[1:], odd) {
		t.Errorf("the gate runs %q, want %q", g.Stops[0].Command[1:], odd)
	}
	a, err := agent.LoadConfig(ps.Developer)
	if err != nil {
		t.Fatal(err)
	}
	if a.Env["SEP"] != "a\tb" || a.Env["LIMIT"] != ".inf" {
		t.Errorf("env = %q", a.Env)
	}
	// What cannot be written so is refused, and the earlier set stays.
	before, err := os.ReadFile(ps.Gate)
	if err != nil {
		t.Fatal(err)
	}
	w.Project.Gate.Stops[0].Command = []string{"x", "\xff"}
	if _, err := w.WriteParts(l); err == nil || !strings.Contains(err.Error(), "reads back the same") {
		t.Errorf("a value that is not UTF-8: %v", err)
	}
	if after, _ := os.ReadFile(ps.Gate); string(after) != string(before) {
		t.Error("the refused set replaced the earlier one")
	}
}

func TestWritePartsWithGoalTasks(t *testing.T) {
	dir := writeWorkspace(t, validRoot, "name: rivus\nrepositories: [yagihash/rivus]\ngoal_tasks: {limit: 15}\n"+agents)
	writePrompts(t, dir, DeveloperPrompt, ReviewerPrompt)
	w, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ps, err := w.WriteParts(layout.Layout{Base: filepath.Join(tmp, "rivus")})
	if err != nil {
		t.Fatal(err)
	}
	if d, err := dispatch.LoadConfig(ps.Dispatch); err != nil || d.GoalTasks != (dispatch.GoalTasks{Limit: 15}) {
		t.Errorf("goal_tasks = %+v, %v", d.GoalTasks, err)
	}
	bad := writeWorkspace(t, validRoot, "name: rivus\nrepositories: [yagihash/rivus]\ngoal_tasks: {step: -1}\n"+agents)
	if _, err := Load(bad); err == nil || !strings.Contains(err.Error(), "goal_tasks") {
		t.Errorf("a negative step: %v", err)
	}
}
