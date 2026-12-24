package project

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/yagihash/cage/internal/config"
	"github.com/yagihash/cage/internal/policy"
)

// State is the answer of one check. A check that cannot decide says so,
// and never passes for one that holds: cage up starts only when
// every check holds, or only warns.
type State string

const (
	Holds     State = "holds"
	Fails     State = "fails"
	Undecided State = "undecided"
	// Warns is something the user should set up, or that cannot be told, of
	// which a project may have its own arrangement: it keeps nothing from
	// starting.
	Warns State = "warning"
)

// Result is one check on one repository: a target repository, the cages
// repository, or "" for the project as a whole (its Apps).
type Result struct {
	Repository string `json:"repository,omitempty"`
	Check      string `json:"check"`
	State      State  `json:"state"`
	Reason     string `json:"reason"`
}

// GateCheck is the check run the gate reports, which main requires.
const GateCheck = "cage/gate"

// Mint asks ghmint for role's token on repo, with policy, and gives it: an
// error that wraps ErrRefused is ghmint's no; any other (ghmint not
// reached, no key) cannot tell. Check uses a token only to read the Apps.
type Mint func(ctx context.Context, cageRole, repo, policy string) (string, error)

// BaseBranch is the branch cage works from: a task's branch is cut from
// it, the repository's memory is read from it, and the gate's stop
// commands run on it.
const BaseBranch = "main"

// ErrRefused is ghmint refusing a token.
var ErrRefused = errors.New("ghmint refused")

// Check checks the GitHub side of info's project: what cage up refuses to start without.
func Check(ctx context.Context, gh *GitHub, info Info, mint Mint) []Result {
	var rs []Result
	// The Apps do not depend on the repository: they are read once, with
	// the tokens of the repository for which ghmint gave the most.
	var appTokens map[string]string
	for _, repo := range info.Repositories {
		add := func(check string, s State, format string, a ...any) {
			rs = append(rs, Result{Repository: repo.Name, Check: check, State: s, Reason: fmt.Sprintf(format, a...)})
		}
		r, err := gh.Repository(ctx, repo.Name)
		if err != nil {
			add("repository", Undecided, "%v", err)
			continue
		}
		// cage works from one branch name wherever it has no GitHub to
		// ask (the base clone, the memory, the stop commands' checkout),
		// while this check and the gate go by GitHub's default branch:
		// they must be the same branch.
		if r.DefaultBranch == BaseBranch {
			add("default-branch", Holds, "the default branch is %s", BaseBranch)
		} else {
			add("default-branch", Fails, "the default branch is %s: cage cuts its tasks from %s, and reads the repository's memory and runs the gate's stop commands there", r.DefaultBranch, BaseBranch)
		}
		checkGateRequired(ctx, gh, info, r, add)
		rulesets, err := gh.Rulesets(ctx, repo.Name)
		checkSignatures(info, rulesets, err, add)
		checkTags(info, rulesets, err, add)
		if r.AllowAutoMerge {
			add("auto-merge", Holds, "auto-merge is allowed")
		} else {
			add("auto-merge", Fails, "auto-merge is not allowed (allow_auto_merge)")
		}
		tokens := map[string]string{}
		for _, role := range info.Roles {
			checkPolicy(ctx, gh, info, role, repo, add)
			tok, err := mint(ctx, role.CageRole, repo.Name, role.Policy)
			switch {
			case errors.Is(err, ErrRefused):
				add("token-"+role.Role, Fails, "ghmint gave no %s token with %s: %v", role.CageRole, role.Policy, err)
			case err != nil:
				add("token-"+role.Role, Undecided, "cannot ask ghmint for the %s token with %s: %v", role.CageRole, role.Policy, err)
			case tok == "":
				add("token-"+role.Role, Undecided, "ghmint answered with an empty %s token with %s", role.CageRole, role.Policy)
			default:
				add("token-"+role.Role, Holds, "ghmint gives the %s token with %s", role.CageRole, role.Policy)
				tokens[role.Role] = tok
			}
		}
		if len(tokens) > len(appTokens) {
			appTokens = tokens
		}
	}
	rs = append(rs, checkAppIDs(ctx, gh, info, appTokens)...)
	rs = append(rs, checkCagesRepository(ctx, gh, info))
	for _, other := range info.OtherCagesRepositories {
		i := info
		i.CagesRepository = other
		rs = append(rs, checkCagesRepository(ctx, gh, i))
	}
	return rs
}

// Ready reports whether every result holds, or only warns.
func Ready(rs []Result) bool {
	return !slices.ContainsFunc(rs, func(r Result) bool { return r.State != Holds && r.State != Warns })
}

type addFunc func(check string, s State, format string, a ...any)

// checkAppIDs: each role's App ID in cage.yaml is the ID GitHub gives its
// slug. The IDs are copied by hand from the Apps' pages, and the other
// checks only compare them with what was set up from the same copy: gate's
// required check, and the bypass actors that must not be agents. GitHub
// shows a private App only to an installation token (or a classic personal
// token), so each App is read with its own role's token from ghmint, which
// always sees its own App; with none, it cannot tell. The App checks are
// the project's, not a repository's.
func checkAppIDs(ctx context.Context, gh *GitHub, info Info, tokens map[string]string) []Result {
	var rs []Result
	add := func(check string, s State, format string, a ...any) {
		rs = append(rs, Result{Check: check, State: s, Reason: fmt.Sprintf(format, a...)})
	}
	for _, role := range info.Roles {
		if role.App == "" || role.ReadOnly {
			// ghmint's default App: cage.yaml names no ID to check. The
			// reviewer agent's App is the reviewer's, checked there.
			continue
		}
		check := "app-" + role.Role
		tok := tokens[role.Role]
		if tok == "" {
			add(check, Undecided, "no %s token from ghmint to read the App %s with", role.CageRole, role.App)
			continue
		}
		app, err := gh.withToken(tok).App(ctx, role.App)
		switch {
		case errors.Is(err, ErrNotFound):
			// Its own installation's token sees the App: there is none by that slug.
			add(check, Fails, "GitHub has no App %s (read with its own token)", role.App)
		case err != nil:
			add(check, Undecided, "cannot read the App %s: %v", role.App, err)
		case app.Slug != role.App:
			add(check, Undecided, "GitHub answered %s for the App %s", app.Slug, role.App)
		case app.ID != role.AppID:
			add(check, Fails, "%s is App ID %d, but cage.yaml says %d", role.App, app.ID, role.AppID)
		default:
			add(check, Holds, "%s is App ID %d", role.App, app.ID)
		}
	}
	return rs
}

// checkGateRequired: the default branch requires cage/gate from the gate
// App, as the rules in effect on it say, from every ruleset.
func checkGateRequired(ctx context.Context, gh *GitHub, info Info, r Repository, add addFunc) {
	const check = "gate-required"
	gate := roleOf(info, "gate")
	rules, err := gh.BranchRules(ctx, r.FullName, r.DefaultBranch)
	if err != nil {
		add(check, Undecided, "%v", err)
		return
	}
	for _, rule := range rules {
		if rule.Type != "required_status_checks" {
			continue
		}
		var p struct {
			Checks []struct {
				Context       string `json:"context"`
				IntegrationID *int64 `json:"integration_id"`
			} `json:"required_status_checks"`
		}
		if err := json.Unmarshal(rule.Parameters, &p); err != nil {
			add(check, Undecided, "a required_status_checks rule: %v", err)
			return
		}
		for _, c := range p.Checks {
			if c.Context != GateCheck || c.IntegrationID == nil || *c.IntegrationID != gate.AppID {
				continue
			}
			// An agent's App that may bypass the ruleset could merge
			// without the gate.
			rs, err := gh.Ruleset(ctx, r.FullName, rule.RulesetID)
			if err != nil {
				add(check, Undecided, "the ruleset that requires %s: %v", GateCheck, err)
				return
			}
			if s, why := agentBypass(info, rs); s != Holds {
				add(check, s, "%s", why)
				return
			}
			add(check, Holds, "%s requires %s from %s (ruleset %q)", r.DefaultBranch, GateCheck, gate.App, rs.Name)
			return
		}
	}
	add(check, Fails, "%s does not require %s from %s (integration_id %d)", r.DefaultBranch, GateCheck, gate.App, gate.AppID)
}

// checkSignatures: every branch requires signed commits, and no
// agent's App may bypass it. It holds when one active ruleset requires
// them on ~ALL branches, with no exclusion, and lets no agent's App by.
// rulesets are the repository's, or err why they could not be read.
func checkSignatures(info Info, rulesets []Ruleset, err error, add addFunc) {
	const check = "signatures-required"
	if err != nil {
		add(check, Undecided, "%v", err)
		return
	}
	for _, rs := range rulesets {
		if rs.Target != "branch" || rs.Enforcement != "active" || !slices.ContainsFunc(rs.Rules, func(r Rule) bool { return r.Type == "required_signatures" }) {
			continue
		}
		rn := rs.Conditions.RefName
		if rn == nil || !slices.Contains(rn.Include, "~ALL") || len(rn.Exclude) > 0 {
			continue
		}
		if s, why := agentBypass(info, rs); s != Holds {
			add(check, s, "%s", why)
			return
		}
		add(check, Holds, "ruleset %q requires signed commits on all branches", rs.Name)
		return
	}
	add(check, Fails, "no active ruleset requires signed commits on all branches (~ALL, nothing excluded)")
}

// checkTags: no agent makes, moves or deletes a release tag. The
// developer's token may write contents, so without a ruleset it can make v*
// tags, and releases of them, that no review saw: rulesets on branches say
// nothing of tags. It only warns: a project that releases by other means has
// nothing here to protect, and the agents run as they did without it.
func checkTags(info Info, rulesets []Ruleset, err error, add addFunc) {
	const check = "release-tags"
	if err != nil {
		add(check, Warns, "cannot tell whether agents can make release tags: %v", err)
		return
	}
	var open, why []string
	for _, rule := range []string{"creation", "update", "deletion"} {
		closed := false
		for _, rs := range rulesets {
			if rs.Target != "tag" || rs.Enforcement != "active" || !coversReleaseTags(rs) ||
				!slices.ContainsFunc(rs.Rules, func(r Rule) bool { return r.Type == rule }) {
				continue
			}
			if s, reason := agentBypass(info, rs); s != Holds {
				if !slices.Contains(why, reason) {
					why = append(why, reason)
				}
				continue
			}
			closed = true
			break
		}
		if !closed {
			open = append(open, rule)
		}
	}
	if len(open) == 0 {
		add(check, Holds, "rulesets keep agents from making, moving and deleting v* tags")
		return
	}
	reason := "no active ruleset on the tags refs/tags/v* (or ~ALL, nothing excluded) restricts their " + strings.Join(open, ", ") +
		": the developer's token can publish a release that nobody reviewed"
	if len(why) > 0 {
		reason += " (" + strings.Join(why, "; ") + ")"
	}
	add(check, Warns, "%s", reason)
}

// coversReleaseTags reports whether the tag ruleset rs is on every v* tag.
func coversReleaseTags(rs Ruleset) bool {
	rn := rs.Conditions.RefName
	return rn != nil && len(rn.Exclude) == 0 && slices.ContainsFunc(rn.Include, func(p string) bool {
		return slices.Contains([]string{"~ALL", "refs/tags/*", "refs/tags/**", "refs/tags/**/*", "refs/tags/v*", "refs/tags/v**"}, p)
	})
}

// agentWrites are the permissions a policy may give an agent's role to
// write. Not among them: checks and statuses, which are the gate's word, and
// what changes the settings that hold the agents (administration, which
// deletes the rulesets checked here, secrets, environments, hooks and the
// like), including any that GitHub adds later.
var agentWrites = []string{"actions", "contents", "discussions", "issues", "packages", "pull_requests", "workflows"}

// checkPolicy evaluates the role's ghmint policy in repo as ghmint would,
// for a token of this machine: it must take cages.yaml's issuer, give the
// role's App, allow this machine, give an agent's role no write beyond
// agentWrites, give the gate's role a read of Actions, and give a role
// that only reads (the planner, the reviewer agent) nothing but reads.
func checkPolicy(ctx context.Context, gh *GitHub, info Info, role RoleInfo, repo RepositoryInfo, add addFunc) {
	check := "ghmint-" + role.Policy
	path := ".github/ghmint/" + role.Policy + ".rego"
	src, err := gh.File(ctx, repo.Name, path)
	if errors.Is(err, ErrNotFound) {
		add(check, Fails, "%s is not on %s", path, repo.DefaultBranch)
		return
	}
	if err != nil {
		add(check, Undecided, "%v", err)
		return
	}
	input, err := info.claims(role, repo, time.Now())
	if err != nil {
		add(check, Undecided, "%v", err)
		return
	}
	v, err := evalGhmint(ctx, path, src, input)
	if err != nil {
		add(check, Undecided, "%s: %v", path, err)
		return
	}
	var bad []string
	if v.Issuer != info.Issuer {
		bad = append(bad, fmt.Sprintf("its issuer is %q, not %q", v.Issuer, info.Issuer))
	}
	switch {
	case role.App == "" && v.App != "":
		bad = append(bad, fmt.Sprintf("its app is %q: it names none, so that ghmint gives its default App", v.App))
	case v.App != role.App:
		bad = append(bad, fmt.Sprintf("its app is %q, not %q", v.App, role.App))
	}
	if role.ReadOnly {
		var writes []string
		for p, lvl := range v.Permissions {
			if lvl != "read" {
				writes = append(writes, fmt.Sprintf("it gives %s: %s, and the %s reads only", p, lvl, role.Role))
			}
		}
		slices.Sort(writes) // a map's order: the message is the same every time
		bad = append(bad, writes...)
	}
	if !v.Allow {
		bad = append(bad, "it does not allow this machine's "+role.CageRole+" token")
	}
	if role.CageRole == config.GateRole && v.Permissions["actions"] == "" {
		// The gate tells the CI check from a check run of the same name
		// by the workflow run it is a job of.
		bad = append(bad, "it gives no actions: read, which the gate needs to read the CI check's workflow run")
	}
	if role.Agent && !role.ReadOnly {
		for _, p := range slices.Sorted(maps.Keys(v.Permissions)) {
			if lvl := v.Permissions[p]; lvl != "read" && !(lvl == "write" && slices.Contains(agentWrites, p)) {
				bad = append(bad, fmt.Sprintf("it gives %s: %s, which an agent's role must not have", p, lvl))
			}
		}
	}
	if len(bad) > 0 {
		add(check, Fails, "%s: %s", path, strings.Join(bad, "; "))
		return
	}
	app := role.App
	if app == "" {
		app = "ghmint's default App"
	}
	add(check, Holds, "%s gives %s to this machine's %s token", path, app, role.CageRole)
}

// checkCagesRepository: the cages repository has no ghmint policy that
// takes cage's ID tokens: an agent must not get a token for it.
func checkCagesRepository(ctx context.Context, gh *GitHub, info Info) Result {
	r := Result{Repository: info.CagesRepository, Check: "cages-repository-closed"}
	if info.CagesRepositoryError != "" {
		r.State, r.Reason = Undecided, "cannot tell where the cages repository is on GitHub: "+info.CagesRepositoryError
		return r
	}
	if info.CagesRepository == "" {
		r.State, r.Reason = Holds, "the cages repository is not on GitHub"
		return r
	}
	names, err := gh.Dir(ctx, info.CagesRepository, ".github/ghmint")
	if errors.Is(err, ErrNotFound) {
		r.State, r.Reason = Holds, info.CagesRepository+" has no .github/ghmint"
		return r
	}
	if err != nil {
		r.State, r.Reason = Undecided, err.Error()
		return r
	}
	for _, n := range names {
		if !strings.HasSuffix(n, ".rego") {
			continue
		}
		path := ".github/ghmint/" + n
		src, err := gh.File(ctx, info.CagesRepository, path)
		if err != nil {
			r.State, r.Reason = Undecided, err.Error()
			return r
		}
		iss, err := evalString(ctx, path, src, "data.ghmint.issuer")
		if err != nil {
			r.State, r.Reason = Undecided, fmt.Sprintf("%s: %v", path, err)
			return r
		}
		if iss == info.Issuer {
			r.State, r.Reason = Fails, fmt.Sprintf("%s in %s takes cage's ID tokens (issuer %s)", path, info.CagesRepository, iss)
			return r
		}
	}
	r.State, r.Reason = Holds, info.CagesRepository+" has no ghmint policy for cage's ID tokens"
	return r
}

func roleOf(info Info, name string) RoleInfo {
	for _, r := range info.Roles {
		if r.Role == name {
			return r
		}
	}
	return RoleInfo{}
}

// agentBypass says whether an agent's App may bypass rs: Fails if one may,
// Undecided if GitHub does not show who may.
func agentBypass(info Info, rs Ruleset) (State, string) {
	if rs.BypassActors == nil {
		return Undecided, fmt.Sprintf("GitHub does not show who may bypass ruleset %q (only to who may edit it)", rs.Name)
	}
	for _, b := range *rs.BypassActors {
		if b.ActorType != "Integration" {
			continue
		}
		for _, role := range info.Roles {
			if role.Agent && role.AppID == b.ActorID {
				return Fails, fmt.Sprintf("ruleset %q lets %s bypass it", rs.Name, role.App)
			}
		}
	}
	return Holds, ""
}

// ghmintValues are what a ghmint policy decides.
type ghmintValues struct {
	Issuer      string
	App         string
	Allow       bool
	Permissions map[string]string
}

// evalGhmint evaluates a ghmint policy (package ghmint) for input.
func evalGhmint(ctx context.Context, name, src string, input map[string]any) (ghmintValues, error) {
	var v ghmintValues
	pkg, err := policy.Package(policy.Module{Name: name, Source: src})
	if err != nil {
		return v, err
	}
	if pkg != "ghmint" {
		return v, fmt.Errorf("its package is %s, not ghmint", pkg)
	}
	if v.Issuer, err = evalString(ctx, name, src, "data.ghmint.issuer"); err != nil {
		return v, err
	}
	// Without app, ghmint gives its default App: never one of cage's.
	if v.App, err = evalString(ctx, name, src, "data.ghmint.app"); errors.Is(err, policy.ErrUndefined) {
		v.App = ""
	} else if err != nil {
		return v, err
	}
	allow, err := eval(ctx, name, src, "data.ghmint.allow", input)
	switch {
	case errors.Is(err, policy.ErrUndefined):
		v.Allow = false
	case err != nil:
		return v, err
	default:
		v.Allow = allow == true
	}
	perms, err := eval(ctx, name, src, "data.ghmint.permissions", input)
	if err != nil {
		return v, fmt.Errorf("permissions: %w", err)
	}
	m, ok := perms.(map[string]any)
	if !ok {
		return v, errors.New("permissions is not an object")
	}
	v.Permissions = map[string]string{}
	for k, lvl := range m {
		s, ok := lvl.(string)
		if !ok {
			return v, fmt.Errorf("permissions.%s is not a string", k)
		}
		v.Permissions[k] = s
	}
	return v, nil
}

func eval(ctx context.Context, name, src, query string, input any) (any, error) {
	q, err := policy.Prepare(ctx, query, policy.Module{Name: name, Source: src})
	if err != nil {
		return nil, err
	}
	return q.Eval(ctx, input)
}

func evalString(ctx context.Context, name, src, query string) (string, error) {
	v, err := eval(ctx, name, src, query, map[string]any{})
	if err != nil {
		return "", err
	}
	s, ok := v.(string)
	if !ok {
		return "", fmt.Errorf("%s is not a string", query)
	}
	return s, nil
}
