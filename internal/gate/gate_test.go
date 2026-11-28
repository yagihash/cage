package gate

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/yagihash/cage/internal/policy"
)

const (
	user     = "yagihash"
	reviewer = "yagihash-cage-reviewer[bot]"
	dev      = "yagihash-cage-developer[bot]"
	head     = "abc123"
)

var project = &policy.Module{Name: "cage.rego", Source: `package cage.project

key_paths := {"docs/adr/**", "internal/gate/**"}
`}

func newGate(t *testing.T, p *policy.Module) *Gate {
	t.Helper()
	g, err := New(context.Background(), Who{User: user, Reviewer: reviewer}, p)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

// ready is an agent's pull request that may pass: change it to see what
// keeps it from passing.
func ready() PullRequest {
	return PullRequest{
		Number: 7, Author: dev, Base: "main", DefaultBranch: "main", HeadSHA: head,
		Files:   []string{"internal/cli/cli.go"},
		Reviews: []Review{{Login: reviewer, State: "APPROVED", CommitID: head}},
		CIOK:    true,
	}
}

func decide(t *testing.T, g *Gate, pr PullRequest) Decision {
	t.Helper()
	d, err := g.Decide(context.Background(), pr, nil)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestDecide(t *testing.T) {
	g := newGate(t, project)
	userApproves := Review{Login: user, State: "APPROVED", CommitID: head}
	for name, c := range map[string]struct {
		change  func(*PullRequest)
		pass    bool
		missing string // a part of one of the reasons
	}{
		"ready":                    {func(*PullRequest) {}, true, ""},
		"draft":                    {func(p *PullRequest) { p.Draft = true }, false, "draft"},
		"base is a parent branch":  {func(p *PullRequest) { p.Base = "feat/parent" }, false, "not the default branch"},
		"ci not passed":            {func(p *PullRequest) { p.CIOK = false }, false, "ci-ok"},
		"no review":                {func(p *PullRequest) { p.Reviews = nil }, false, "reviewer has not approved"},
		"review of an old commit":  {func(p *PullRequest) { p.Reviews[0].CommitID = "old" }, false, "reviewer has not approved"},
		"changes requested after":  {func(p *PullRequest) { p.Reviews = append(p.Reviews, Review{reviewer, "CHANGES_REQUESTED", head}) }, false, "reviewer has not approved"},
		"a comment after approval": {func(p *PullRequest) { p.Reviews = append(p.Reviews, Review{reviewer, "COMMENTED", head}) }, true, ""},
		"another app approves":     {func(p *PullRequest) { p.Reviews = []Review{{"someone[bot]", "APPROVED", head}} }, false, "reviewer has not approved"},
		"built-in key place":       {func(p *PullRequest) { p.Files = []string{".github/ghmint/cage-developer.rego"} }, false, "user has not approved"},
		"workflow":                 {func(p *PullRequest) { p.Files = []string{"README.md", ".github/workflows/ci.yml"} }, false, "user has not approved"},
		"project key place":        {func(p *PullRequest) { p.Files = []string{"docs/adr/030-x.md"} }, false, "user has not approved"},
		"gate's own code":          {func(p *PullRequest) { p.Files = []string{"internal/gate/gate.rego"} }, false, "user has not approved"},
		"key place, user approved": {func(p *PullRequest) { p.Files = []string{".github/x"}; p.Reviews = append(p.Reviews, userApproves) }, true, ""},
		"key place, user approved an old commit": {func(p *PullRequest) {
			p.Files = []string{".github/x"}
			p.Reviews = append(p.Reviews, Review{user, "APPROVED", "old"})
		}, false, "user has not approved"},
		"key place, user only": {func(p *PullRequest) {
			p.Files = []string{".github/x"}
			p.Reviews = []Review{userApproves}
		}, false, "reviewer has not approved"},
		"the reviewer asked for the user": {func(p *PullRequest) { p.Requests = []ReviewRequest{{reviewer, user}} }, false, "user has not approved"},
		"the reviewer asked, the user approved": {func(p *PullRequest) {
			p.Requests = []ReviewRequest{{reviewer, user}}
			p.Reviews = append(p.Reviews, userApproves)
		}, true, ""},
		"the developer asked for the user": {func(p *PullRequest) { p.Requests = []ReviewRequest{{dev, user}} }, true, ""},
		"user's own PR":                    {func(p *PullRequest) { p.Author = user }, true, ""},
		"user's own PR, key place":         {func(p *PullRequest) { p.Author = user; p.Files = []string{"docs/adr/030-x.md"} }, false, "bypass"},
		"depends on an open PR": {func(p *PullRequest) {
			p.Body = "Depends-On: #5"
			p.Merged = func(int) (bool, error) { return false, nil }
		}, false, "#5 (Depends-On)"},
		"depends on a merged PR": {func(p *PullRequest) {
			p.Body = "x\nDepends-On: #5\n"
			p.Merged = func(int) (bool, error) { return true, nil }
		}, true, ""},
		"depends, nobody can tell": {func(p *PullRequest) { p.Body = "Depends-On: #5" }, false, "#5 (Depends-On)"},
	} {
		t.Run(name, func(t *testing.T) {
			pr := ready()
			c.change(&pr)
			d := decide(t, g, pr)
			if d.Pass != c.pass {
				t.Errorf("pass = %v, want %v (missing: %v)", d.Pass, c.pass, d.Missing)
			}
			if c.missing != "" && !slices.ContainsFunc(d.Missing, func(m string) bool { return strings.Contains(m, c.missing) }) {
				t.Errorf("missing = %v, want one with %q", d.Missing, c.missing)
			}
			if c.pass && len(d.Missing) != 0 {
				t.Errorf("passed with %v missing", d.Missing)
			}
		})
	}
}

func TestKeyFilesAreNamed(t *testing.T) {
	d := decide(t, newGate(t, project), func() PullRequest {
		pr := ready()
		pr.Files = []string{"README.md", ".github/workflows/ci.yml", "docs/adr/001-x.md", "docs/design.md"}
		return pr
	}())
	if want := []string{".github/workflows/ci.yml", "docs/adr/001-x.md"}; !slices.Equal(d.KeyFiles, want) || !d.NeedsUser {
		t.Errorf("key files = %v (needs user %v), want %v", d.KeyFiles, d.NeedsUser, want)
	}
}

func TestWithoutAProjectPolicyTheBuiltInRulesHold(t *testing.T) {
	g := newGate(t, nil)
	pr := ready()
	pr.Files = []string{"docs/adr/030-x.md"}
	if d := decide(t, g, pr); !d.Pass {
		t.Errorf("an ADR needs the user without a project policy: %v", d.Missing)
	}
	pr.Files = []string{".github/ghmint/x.rego"}
	if d := decide(t, g, pr); d.Pass {
		t.Error(".github/ passed without the user's approval")
	}
}

func TestAProjectCannotLoosenTheGate(t *testing.T) {
	for name, src := range map[string]string{
		"its own rules in cage.gate": "package cage.gate\n\nmissing := set()\n",
		"another package":            "package other\n\nkey_paths := set()\n",
		"redefines the decision":     "package cage.gate\n\ndecision := {\"pass\": true, \"missing\": [], \"key_files\": [], \"needs_user\": false}\n",
		"not rego":                   "this is not rego",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := New(context.Background(), Who{User: user, Reviewer: reviewer}, &policy.Module{Name: "p.rego", Source: src})
			if err == nil {
				t.Error("the project's policy was taken")
			}
		})
	}
	// Emptying key_paths only drops the project's own places.
	g := newGate(t, &policy.Module{Name: "p.rego", Source: "package cage.project\n\nkey_paths := set()\n"})
	pr := ready()
	pr.Files = []string{".github/x"}
	if d := decide(t, g, pr); d.Pass {
		t.Error(".github/ passed after the project emptied key_paths")
	}
}

func TestDecideNeedsAHead(t *testing.T) {
	pr := ready()
	pr.HeadSHA = ""
	if _, err := newGate(t, nil).Decide(context.Background(), pr, nil); err == nil {
		t.Error("a pull request without a head commit was decided")
	}
}

func TestDependsOnLookupFailsClosed(t *testing.T) {
	pr := ready()
	pr.Body = "Depends-On: #5"
	pr.Merged = func(int) (bool, error) { return false, errors.New("network") }
	if _, err := newGate(t, nil).Decide(context.Background(), pr, nil); err == nil {
		t.Error("a failed lookup was taken as merged or not")
	}
}

func TestApprovedOn(t *testing.T) {
	for name, c := range map[string]struct {
		reviews []Review
		want    bool
	}{
		"approved":                {[]Review{{reviewer, "APPROVED", head}}, true},
		"case of the login":       {[]Review{{"Yagihash-Cage-Reviewer[bot]", "APPROVED", head}}, true},
		"dismissed":               {[]Review{{reviewer, "APPROVED", head}, {reviewer, "DISMISSED", head}}, false},
		"approved again":          {[]Review{{reviewer, "CHANGES_REQUESTED", head}, {reviewer, "APPROVED", head}}, true},
		"only comments":           {[]Review{{reviewer, "COMMENTED", head}}, false},
		"approval of a later one": {[]Review{{reviewer, "APPROVED", head}, {reviewer, "APPROVED", "newer"}}, false},
	} {
		if got := ApprovedOn(c.reviews, reviewer, head); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}

func TestDependsOn(t *testing.T) {
	body := "Summary\n\nDepends-On: #12\ndepends-on: #3\n  Depends-On:   #12  \nNot Depends-On: #9\nDepends-On: #0\nDepends-On: 4\n"
	if got := DependsOn(body); !slices.Equal(got, []int{12, 3}) {
		t.Errorf("DependsOn = %v", got)
	}
}

type fakeStops struct {
	stops []Stop
	err   error
}

func (f fakeStops) Name() string                          { return "the Mac's tests" }
func (f fakeStops) Stops(context.Context) ([]Stop, error) { return f.stops, f.err }

func TestStopsHoldEveryPullRequest(t *testing.T) {
	ctx := context.Background()
	g := newGate(t, project)
	stops := Stops(ctx,
		fakeStops{stops: []Stop{{Source: "scheduled workflow nightly", Reason: "go test failed on main"}}},
		fakeStops{},
		fakeStops{err: errors.New("the Mac's test runner did not answer")},
	)
	if len(stops) != 2 {
		t.Fatalf("stops = %v", stops)
	}
	d, err := g.Decide(ctx, ready(), stops)
	if err != nil {
		t.Fatal(err)
	}
	if d.Pass || len(d.Missing) != 2 || !strings.Contains(d.Missing[0]+d.Missing[1], "nightly") || !strings.Contains(d.Missing[0]+d.Missing[1], "could not be checked") {
		t.Errorf("decision = %+v", d)
	}
	if d, _ := g.Decide(ctx, ready(), Stops(ctx, fakeStops{})); !d.Pass {
		t.Errorf("no stop held a ready pull request: %v", d.Missing)
	}
}
