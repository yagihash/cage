package project

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const (
	issuer  = "https://example.github.io/cages"
	machine = "cage:machine:abc"
)

// ghmintPolicy is a ghmint policy for role, as setup would write it.
func ghmintPolicy(app, role, perms string) string {
	return `package ghmint
issuer := "` + issuer + `"
app := "` + app + `"
permissions := ` + perms + `
allow if {
	input.sub == "` + machine + `"
	input.cage_role == "` + role + `"
	input.repository == "o/r"
	input.repository_id == "10"
	input.repository_owner_id == "20"
}
`
}

// fakeGitHub answers paths with bodies; a missing path is 404, and a body
// of "500" is a server error. Raw files come as they are.
func fakeGitHub(t *testing.T, routes map[string]string) *GitHub {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Each App is read with its own role's token from ghmint; the rest
		// with the user's.
		want := "Bearer user-token"
		if slug, ok := strings.CutPrefix(r.URL.Path, "/apps/a-"); ok {
			want = "Bearer app-token-" + slug
		}
		if r.Header.Get("Authorization") != want {
			t.Errorf("%s without %s", r.URL, want)
		}
		body, ok := routes[strings.TrimPrefix(r.URL.RequestURI(), "/")]
		switch {
		case !ok:
			http.NotFound(w, r)
		case body == "500":
			http.Error(w, "boom", http.StatusInternalServerError)
		default:
			w.Write([]byte(body))
		}
	}))
	t.Cleanup(srv.Close)
	return &GitHub{Base: srv.URL, Token: func(context.Context) (string, error) { return "user-token", nil }, HTTPClient: srv.Client()}
}

func testInfo() Info {
	return Info{
		Issuer: issuer, MachineSubject: machine, Host: "mbp",
		Repositories: []RepositoryInfo{{Name: "o/r", ID: "10", OwnerID: "20", DefaultBranch: "main"}},
		Roles: []RoleInfo{
			{Role: "developer", CageRole: "dev", Policy: "cage-developer", App: "a-dev", AppID: 1, Agent: true},
			{Role: "reviewer", CageRole: "review", Policy: "cage-reviewer", App: "a-review", AppID: 2, Agent: true},
			{Role: "gate", CageRole: "gate", Policy: "cage-gate", App: "a-gate", AppID: 3},
			{Role: "reviewer-agent", CageRole: "review", Policy: "cage-reviewer-read", App: "a-review", AppID: 2, Agent: true, ReadOnly: true},
		},
	}
}

func js(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// tagRuleset is a ruleset that keeps release tags to the user and another
// App, as cage asks, then changed.
func tagRuleset(id int, change func(map[string]any)) string {
	m := map[string]any{
		"id": id, "name": "release tags", "target": "tag", "enforcement": "active",
		"conditions":    map[string]any{"ref_name": map[string]any{"include": []string{"refs/tags/v*"}, "exclude": []string{}}},
		"rules":         []any{map[string]any{"type": "creation"}, map[string]any{"type": "update"}, map[string]any{"type": "deletion"}},
		"bypass_actors": []any{map[string]any{"actor_id": 99, "actor_type": "Integration"}},
	}
	if change != nil {
		change(m)
	}
	return js(m)
}

// goodRoutes is a repository set up as cage asks.
func goodRoutes() map[string]string {
	return map[string]string{
		"repos/o/r": js(map[string]any{"id": 10, "full_name": "o/r", "default_branch": "main", "allow_auto_merge": true, "owner": map[string]any{"id": 20}}),
		"repos/o/r/rules/branches/main?per_page=100": js([]any{
			map[string]any{"type": "required_status_checks", "ruleset_id": 8, "parameters": map[string]any{"required_status_checks": []any{
				map[string]any{"context": "ci-ok", "integration_id": 15368},
				map[string]any{"context": "cage/gate", "integration_id": 3},
			}}},
		}),
		"repos/o/r/rulesets/8?includes_parents=true": js(map[string]any{
			"id": 8, "name": "required checks", "target": "branch", "enforcement": "active",
			"rules":         []any{map[string]any{"type": "required_status_checks"}},
			"bypass_actors": []any{map[string]any{"actor_id": 5, "actor_type": "RepositoryRole"}},
		}),
		"repos/o/r/rulesets?includes_parents=true&per_page=100": js([]any{map[string]any{"id": 7}, map[string]any{"id": 9}}),
		"repos/o/r/rulesets/9?includes_parents=true":            tagRuleset(9, nil),
		"repos/o/r/rulesets/7?includes_parents=true": js(map[string]any{
			"id": 7, "name": "all branches", "target": "branch", "enforcement": "active",
			"conditions":    map[string]any{"ref_name": map[string]any{"include": []string{"~ALL"}, "exclude": []string{}}},
			"rules":         []any{map[string]any{"type": "required_signatures"}},
			"bypass_actors": []any{map[string]any{"actor_id": 5, "actor_type": "RepositoryRole"}},
		}),
		"repos/o/r/contents/.github/ghmint/cage-developer.rego":     ghmintPolicy("a-dev", "dev", `{"contents": "write", "checks": "read"}`),
		"repos/o/r/contents/.github/ghmint/cage-reviewer.rego":      ghmintPolicy("a-review", "review", `{"pull_requests": "write"}`),
		"repos/o/r/contents/.github/ghmint/cage-reviewer-read.rego": ghmintPolicy("a-review", "review", `{"pull_requests": "read", "contents": "read"}`),
		"repos/o/r/contents/.github/ghmint/cage-gate.rego":          ghmintPolicy("a-gate", "gate", `{"checks": "write", "actions": "read"}`),
		"apps/a-dev":    js(map[string]any{"id": 1, "slug": "a-dev"}),
		"apps/a-review": js(map[string]any{"id": 2, "slug": "a-review"}),
		"apps/a-gate":   js(map[string]any{"id": 3, "slug": "a-gate"}),
	}
}

func mintOK(_ context.Context, role, _, _ string) (string, error) { return "app-token-" + role, nil }

func TestCheckHolds(t *testing.T) {
	rs := Check(context.Background(), fakeGitHub(t, goodRoutes()), testInfo(), mintOK)
	for _, r := range rs {
		if r.State != Holds {
			t.Errorf("%s: %s (%s)", r.Check, r.State, r.Reason)
		}
	}
	if len(rs) != 17 || !Ready(rs) {
		t.Errorf("%d results, ready %v", len(rs), Ready(rs))
	}
}

func TestCheckFindings(t *testing.T) {
	ruleset := func(change func(map[string]any)) string {
		var m map[string]any
		json.Unmarshal([]byte(goodRoutes()["repos/o/r/rulesets/7?includes_parents=true"]), &m)
		change(m)
		return js(m)
	}
	for _, c := range []struct {
		name   string
		change func(map[string]string)
		mint   Mint
		check  string
		want   State
		reason string
	}{
		{"gate not required", func(r map[string]string) {
			r["repos/o/r/rules/branches/main?per_page=100"] = "[]"
		}, nil, "gate-required", Fails, "does not require cage/gate"},
		{"cage/gate from another App", func(r map[string]string) {
			r["repos/o/r/rules/branches/main?per_page=100"] = js([]any{map[string]any{"type": "required_status_checks", "parameters": map[string]any{"required_status_checks": []any{map[string]any{"context": "cage/gate", "integration_id": 99}}}}})
		}, nil, "gate-required", Fails, "integration_id 3"},
		{"rules unreadable", func(r map[string]string) {
			r["repos/o/r/rules/branches/main?per_page=100"] = "500"
		}, nil, "gate-required", Undecided, "500"},
		{"signatures on main only", func(r map[string]string) {
			r["repos/o/r/rulesets/7?includes_parents=true"] = ruleset(func(m map[string]any) {
				m["conditions"] = map[string]any{"ref_name": map[string]any{"include": []string{"~DEFAULT_BRANCH"}}}
			})
		}, nil, "signatures-required", Fails, "no active ruleset"},
		{"signatures with an exclusion", func(r map[string]string) {
			r["repos/o/r/rulesets/7?includes_parents=true"] = ruleset(func(m map[string]any) {
				m["conditions"] = map[string]any{"ref_name": map[string]any{"include": []string{"~ALL"}, "exclude": []string{"refs/heads/cage/*"}}}
			})
		}, nil, "signatures-required", Fails, "no active ruleset"},
		{"signatures only evaluated", func(r map[string]string) {
			r["repos/o/r/rulesets/7?includes_parents=true"] = ruleset(func(m map[string]any) { m["enforcement"] = "evaluate" })
		}, nil, "signatures-required", Fails, "no active ruleset"},
		{"the developer bypasses signatures", func(r map[string]string) {
			r["repos/o/r/rulesets/7?includes_parents=true"] = ruleset(func(m map[string]any) {
				m["bypass_actors"] = []any{map[string]any{"actor_id": 1, "actor_type": "Integration"}}
			})
		}, nil, "signatures-required", Fails, "lets a-dev bypass"},
		{"a ruleset unreadable", func(r map[string]string) {
			r["repos/o/r/rulesets/7?includes_parents=true"] = "500"
		}, nil, "signatures-required", Undecided, "500"},
		{"no auto-merge", func(r map[string]string) {
			r["repos/o/r"] = strings.Replace(r["repos/o/r"], `"allow_auto_merge":true`, `"allow_auto_merge":false`, 1)
		}, nil, "auto-merge", Fails, "not allowed"},
		{"no developer policy", func(r map[string]string) {
			delete(r, "repos/o/r/contents/.github/ghmint/cage-developer.rego")
		}, nil, "ghmint-cage-developer", Fails, "is not on main"},
		{"the developer may write checks", func(r map[string]string) {
			r["repos/o/r/contents/.github/ghmint/cage-developer.rego"] = ghmintPolicy("a-dev", "dev", `{"contents": "write", "checks": "write"}`)
		}, nil, "ghmint-cage-developer", Fails, "checks: write"},
		{"the reviewer may write statuses", func(r map[string]string) {
			r["repos/o/r/contents/.github/ghmint/cage-reviewer.rego"] = ghmintPolicy("a-review", "review", `{"statuses": "write"}`)
		}, nil, "ghmint-cage-reviewer", Fails, "statuses: write"},
		// It could delete the rulesets the other checks have just read.
		{"the developer may change the settings", func(r map[string]string) {
			r["repos/o/r/contents/.github/ghmint/cage-developer.rego"] = ghmintPolicy("a-dev", "dev", `{"contents": "write", "administration": "write"}`)
		}, nil, "ghmint-cage-developer", Fails, "administration: write"},
		{"the reviewer may write a permission cage does not know", func(r map[string]string) {
			r["repos/o/r/contents/.github/ghmint/cage-reviewer.rego"] = ghmintPolicy("a-review", "review", `{"pull_requests": "write", "new_settings": "write"}`)
		}, nil, "ghmint-cage-reviewer", Fails, "new_settings: write"},
		// The reviewer agent's own token must not be able to post a review.
		{"the reviewer agent's policy writes", func(r map[string]string) {
			r["repos/o/r/contents/.github/ghmint/cage-reviewer-read.rego"] = ghmintPolicy("a-review", "review", `{"pull_requests": "write", "contents": "read"}`)
		}, nil, "ghmint-cage-reviewer-read", Fails, "pull_requests: write"},
		{"no policy for the reviewer agent", func(r map[string]string) {
			delete(r, "repos/o/r/contents/.github/ghmint/cage-reviewer-read.rego")
		}, nil, "ghmint-cage-reviewer-read", Fails, "is not on main"},
		{"another default branch", func(r map[string]string) {
			r["repos/o/r"] = js(map[string]any{"id": 10, "full_name": "o/r", "default_branch": "trunk", "allow_auto_merge": true, "owner": map[string]any{"id": 20}})
			r["repos/o/r/rules/branches/trunk?per_page=100"] = r["repos/o/r/rules/branches/main?per_page=100"]
		}, nil, "default-branch", Fails, "the default branch is trunk"},
		{"another App", func(r map[string]string) {
			r["repos/o/r/contents/.github/ghmint/cage-gate.rego"] = ghmintPolicy("other", "gate", `{"checks": "write"}`)
		}, nil, "ghmint-cage-gate", Fails, `its app is "other"`},
		{"the gate may not read Actions", func(r map[string]string) {
			r["repos/o/r/contents/.github/ghmint/cage-gate.rego"] = ghmintPolicy("a-gate", "gate", `{"checks": "write"}`)
		}, nil, "ghmint-cage-gate", Fails, "actions: read"},
		{"not for this machine's role", func(r map[string]string) {
			r["repos/o/r/contents/.github/ghmint/cage-gate.rego"] = ghmintPolicy("a-gate", "dev", `{"checks": "write"}`)
		}, nil, "ghmint-cage-gate", Fails, "does not allow"},
		{"a policy that does not compile", func(r map[string]string) {
			r["repos/o/r/contents/.github/ghmint/cage-gate.rego"] = "package ghmint\nallow if {"
		}, nil, "ghmint-cage-gate", Undecided, "cage-gate.rego"},
		{"ghmint gives nothing", nil, func(_ context.Context, role, _, policy string) (string, error) {
			if policy == "cage-reviewer" {
				return "", fmt.Errorf("%w: denied", ErrRefused)
			}
			return "app-token-" + role, nil
		}, "token-reviewer", Fails, "denied"},
		{"ghmint not reached", nil, func(_ context.Context, role, _, _ string) (string, error) {
			if role == "gate" {
				return "", errors.New("connection refused")
			}
			return "app-token-" + role, nil
		}, "token-gate", Undecided, "connection refused"},
		// The IDs of two Apps swapped in cage.yaml, and the ruleset set up from it.
		{"an App ID that is another App's", func(r map[string]string) {
			r["apps/a-gate"] = js(map[string]any{"id": 2, "slug": "a-gate"})
			r["apps/a-review"] = js(map[string]any{"id": 3, "slug": "a-review"})
		}, nil, "app-*", Fails, "cage.yaml says"},
		{"an App GitHub does not show", func(r map[string]string) { delete(r, "apps/a-review") }, nil, "app-reviewer", Fails, "no App a-review"},
		{"an empty token", nil, func(_ context.Context, role, _, _ string) (string, error) {
			if role == "dev" {
				return "", nil
			}
			return "app-token-" + role, nil
		}, "token-developer", Undecided, "empty"},
		{"an App GitHub cannot read", func(r map[string]string) { r["apps/a-gate"] = "500" }, nil, "app-gate", Undecided, "cannot read"},
		{"signature bypass hidden", func(r map[string]string) {
			r["repos/o/r/rulesets/7?includes_parents=true"] = ruleset(func(m map[string]any) { delete(m, "bypass_actors") })
		}, nil, "signatures-required", Undecided, "does not show who may bypass"},
		{"the developer bypasses the gate", func(r map[string]string) {
			r["repos/o/r/rulesets/8?includes_parents=true"] = js(map[string]any{"id": 8, "name": "required checks", "target": "branch", "enforcement": "active",
				"bypass_actors": []any{map[string]any{"actor_id": 1, "actor_type": "Integration"}}})
		}, nil, "gate-required", Fails, "lets a-dev bypass"},
		{"gate bypass hidden", func(r map[string]string) {
			r["repos/o/r/rulesets/8?includes_parents=true"] = js(map[string]any{"id": 8, "name": "required checks", "target": "branch", "enforcement": "active"})
		}, nil, "gate-required", Undecided, "does not show who may bypass"},
		{"a policy that gives checks to one host", func(r map[string]string) {
			r["repos/o/r/contents/.github/ghmint/cage-developer.rego"] = strings.Replace(ghmintPolicy("a-dev", "dev", `{"contents": "write"}`),
				"permissions := {\"contents\": \"write\"}", "default permissions := {\"contents\": \"write\"}\npermissions := {\"checks\": \"write\"} if input.cage_host == \"mbp\"", 1)
		}, nil, "ghmint-cage-developer", Fails, "checks: write"},
		{"no App token from ghmint", nil, func(context.Context, string, string, string) (string, error) {
			return "", errors.New("connection refused")
		}, "*", Undecided, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			routes := goodRoutes()
			if c.change != nil {
				c.change(routes)
			}
			mint := c.mint
			if mint == nil {
				mint = mintOK
			}
			rs := Check(context.Background(), fakeGitHub(t, routes), testInfo(), mint)
			for _, r := range rs {
				if r.Check == c.check || (strings.HasSuffix(c.check, "*") && strings.HasPrefix(r.Check, strings.TrimSuffix(c.check, "*")) && r.State != Holds) {
					if r.State != c.want || !strings.Contains(r.Reason, c.reason) {
						t.Errorf("%s: %s %q, want %s with %q", r.Check, r.State, r.Reason, c.want, c.reason)
					}
				} else if r.Check == "release-tags" && c.name == "a ruleset unreadable" {
					// The same rulesets, which it cannot read either.
					if r.State != Warns || !strings.Contains(r.Reason, "cannot tell") {
						t.Errorf("%s: %s %q", r.Check, r.State, r.Reason)
					}
				} else if r.State != Holds && !(strings.HasPrefix(c.check, "token-") && r.Check == "app-"+strings.TrimPrefix(c.check, "token-") && r.State == Undecided) {
					t.Errorf("%s also: %s %q", r.Check, r.State, r.Reason)
				}
			}
			if Ready(rs) {
				t.Error("Ready with a finding")
			}
		})
	}
}

func TestCheckCagesRepository(t *testing.T) {
	info := testInfo()
	info.CagesRepository = "o/cages"
	unknown := testInfo()
	unknown.CagesRepositoryError = "origin is an alias"
	if r := checkCagesRepository(context.Background(), fakeGitHub(t, nil), unknown); r.State != Undecided {
		t.Errorf("unknown cages repository: %s %q", r.State, r.Reason)
	}
	for _, c := range []struct {
		name   string
		routes map[string]string
		want   State
	}{
		{"no ghmint directory", map[string]string{}, Holds},
		{"another issuer's policy", map[string]string{
			"repos/o/cages/contents/.github/ghmint":            js([]any{map[string]any{"name": "tagpr.rego", "type": "file"}}),
			"repos/o/cages/contents/.github/ghmint/tagpr.rego": "package ghmint\nissuer := \"https://token.actions.githubusercontent.com\"\n",
		}, Holds},
		{"a policy for cage's tokens", map[string]string{
			"repos/o/cages/contents/.github/ghmint":           js([]any{map[string]any{"name": "cage.rego", "type": "file"}}),
			"repos/o/cages/contents/.github/ghmint/cage.rego": "package ghmint\nissuer := \"" + issuer + "\"\n",
		}, Fails},
		{"a policy that does not compile", map[string]string{
			"repos/o/cages/contents/.github/ghmint":        js([]any{map[string]any{"name": "x.rego", "type": "file"}}),
			"repos/o/cages/contents/.github/ghmint/x.rego": "package ghmint\nissuer := ",
		}, Undecided},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := checkCagesRepository(context.Background(), fakeGitHub(t, c.routes), info)
			if r.State != c.want {
				t.Errorf("%s %q, want %s", r.State, r.Reason, c.want)
			}
		})
	}
}

// The planner's policy names no App, so that
// ghmint gives its default one, and gives read only; its App has no ID to
// check.
func TestCheckThePlanner(t *testing.T) {
	info := testInfo()
	info.Roles = append(info.Roles, RoleInfo{Role: "planner", CageRole: "plan", Policy: "cage-planner", Agent: true, ReadOnly: true})
	noApp := func(perms string) string {
		return strings.Replace(ghmintPolicy("", "plan", perms), "app := \"\"\n", "", 1)
	}
	r := goodRoutes()
	r["repos/o/r/contents/.github/ghmint/cage-planner.rego"] = noApp(`{"contents": "read", "pull_requests": "read"}`)
	rs := Check(context.Background(), fakeGitHub(t, r), info, mintOK)
	if !Ready(rs) {
		t.Errorf("not ready: %+v", rs)
	}
	for _, c := range []struct{ name, policy, want string }{
		{"an App", ghmintPolicy("a-plan", "plan", `{"contents": "read"}`), `its app is "a-plan": it names none`},
		{"a write", noApp(`{"contents": "write", "pull_requests": "read"}`), "it gives contents: write, and the planner reads only"},
	} {
		r["repos/o/r/contents/.github/ghmint/cage-planner.rego"] = c.policy
		var got string
		for _, res := range Check(context.Background(), fakeGitHub(t, r), info, mintOK) {
			if res.Check == "ghmint-cage-planner" {
				got = res.Reason
			}
		}
		if !strings.Contains(got, c.want) {
			t.Errorf("%s: %q", c.name, got)
		}
	}
}

// What setup's template and a wider policy give the developer passes.
func TestCheckTakesTheWritesOfAnAgentsRole(t *testing.T) {
	r := goodRoutes()
	r["repos/o/r/contents/.github/ghmint/cage-developer.rego"] = ghmintPolicy("a-dev", "dev",
		`{"contents": "write", "pull_requests": "write", "issues": "write", "actions": "write", "workflows": "write", "administration": "read", "checks": "read"}`)
	if rs := Check(context.Background(), fakeGitHub(t, r), testInfo(), mintOK); !Ready(rs) {
		t.Errorf("not ready: %+v", rs)
	}
}

// Agents that can make release tags are a warning: it says so, and stops
// nothing.
func TestCheckReleaseTags(t *testing.T) {
	const list, nine, ten = "repos/o/r/rulesets?includes_parents=true&per_page=100", "repos/o/r/rulesets/9?includes_parents=true", "repos/o/r/rulesets/10?includes_parents=true"
	for _, c := range []struct {
		name   string
		change func(map[string]string)
		want   State
		reason string
	}{
		{"set up", nil, Holds, ""},
		{"no tag ruleset", func(r map[string]string) { r[list] = js([]any{map[string]any{"id": 7}}) }, Warns, "restricts their creation, update, deletion"},
		{"creation left open", func(r map[string]string) {
			r[nine] = tagRuleset(9, func(m map[string]any) {
				m["rules"] = []any{map[string]any{"type": "update"}, map[string]any{"type": "deletion"}, map[string]any{"type": "required_signatures"}}
			})
		}, Warns, "restricts their creation:"},
		{"two rulesets together", func(r map[string]string) {
			r[list] = js([]any{map[string]any{"id": 7}, map[string]any{"id": 9}, map[string]any{"id": 10}})
			r[nine] = tagRuleset(9, func(m map[string]any) { m["rules"] = []any{map[string]any{"type": "creation"}} })
			r[ten] = tagRuleset(10, func(m map[string]any) {
				m["rules"] = []any{map[string]any{"type": "update"}, map[string]any{"type": "deletion"}}
				m["conditions"] = map[string]any{"ref_name": map[string]any{"include": []string{"~ALL"}}}
			})
		}, Holds, ""},
		{"only evaluated", func(r map[string]string) {
			r[nine] = tagRuleset(9, func(m map[string]any) { m["enforcement"] = "evaluate" })
		}, Warns, "no active ruleset"},
		{"on branches", func(r map[string]string) {
			r[nine] = tagRuleset(9, func(m map[string]any) { m["target"] = "branch" })
		}, Warns, "no active ruleset"},
		{"some tags only", func(r map[string]string) {
			r[nine] = tagRuleset(9, func(m map[string]any) {
				m["conditions"] = map[string]any{"ref_name": map[string]any{"include": []string{"refs/tags/v1.*"}}}
			})
		}, Warns, "no active ruleset"},
		{"an exclusion", func(r map[string]string) {
			r[nine] = tagRuleset(9, func(m map[string]any) {
				m["conditions"] = map[string]any{"ref_name": map[string]any{"include": []string{"~ALL"}, "exclude": []string{"refs/tags/v9*"}}}
			})
		}, Warns, "no active ruleset"},
		{"the developer bypasses it", func(r map[string]string) {
			r[nine] = tagRuleset(9, func(m map[string]any) {
				m["bypass_actors"] = []any{map[string]any{"actor_id": 1, "actor_type": "Integration"}}
			})
		}, Warns, "lets a-dev bypass"},
		{"bypass hidden", func(r map[string]string) {
			r[nine] = tagRuleset(9, func(m map[string]any) { delete(m, "bypass_actors") })
		}, Warns, "does not show who may bypass"},
	} {
		t.Run(c.name, func(t *testing.T) {
			routes := goodRoutes()
			if c.change != nil {
				c.change(routes)
			}
			rs := Check(context.Background(), fakeGitHub(t, routes), testInfo(), mintOK)
			found := false
			for _, r := range rs {
				if r.Check == "release-tags" {
					found = true
					if r.State != c.want || !strings.Contains(r.Reason, c.reason) {
						t.Errorf("%s %q, want %s with %q", r.State, r.Reason, c.want, c.reason)
					}
				}
			}
			if !found || !Ready(rs) {
				t.Errorf("found %v, ready %v", found, Ready(rs))
			}
		})
	}
}

// Every GitHub repository the cages repository's remotes name is looked at.
func TestCheckTheOtherCagesRepositories(t *testing.T) {
	info := testInfo()
	info.CagesRepository, info.OtherCagesRepositories = "o/cages", []string{"o/mirror"}
	r := goodRoutes()
	r["repos/o/mirror/contents/.github/ghmint"] = js([]any{map[string]any{"name": "cage.rego", "type": "file"}})
	r["repos/o/mirror/contents/.github/ghmint/cage.rego"] = "package ghmint\nissuer := \"" + issuer + "\"\n"
	got := map[string]State{}
	rs := Check(context.Background(), fakeGitHub(t, r), info, mintOK)
	for _, r := range rs {
		if r.Check == "cages-repository-closed" {
			got[r.Repository] = r.State
		}
	}
	if len(got) != 2 || got["o/cages"] != Holds || got["o/mirror"] != Fails || Ready(rs) {
		t.Errorf("%v", got)
	}
}
