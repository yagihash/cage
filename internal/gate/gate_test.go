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
		FilesAt: head,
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
		"ready":                   {func(*PullRequest) {}, true, ""},
		"draft":                   {func(p *PullRequest) { p.Draft = true }, false, "draft"},
		"base is a parent branch": {func(p *PullRequest) { p.Base = "feat/parent" }, false, "not the default branch"},
		"ci not passed":           {func(p *PullRequest) { p.CIOK = false }, false, "ci-ok"},
		"no review":               {func(p *PullRequest) { p.Reviews = nil }, false, "reviewer has not approved"},
		"review of an old commit": {func(p *PullRequest) { p.Reviews[0].CommitID = "old" }, false, "reviewer has not approved"},
		"changes requested after": {func(p *PullRequest) {
			p.Reviews = append(p.Reviews, Review{reviewer, "CHANGES_REQUESTED", head, 0, false})
		}, false, "reviewer has not approved"},
		"a comment after approval": {func(p *PullRequest) { p.Reviews = append(p.Reviews, Review{reviewer, "COMMENTED", head, 0, false}) }, true, ""},
		"another app approves":     {func(p *PullRequest) { p.Reviews = []Review{{"someone[bot]", "APPROVED", head, 0, false}} }, false, "reviewer has not approved"},
		"built-in key place":       {func(p *PullRequest) { p.Files = []string{".github/ghmint/cage-developer.rego"} }, false, "user has not approved"},
		"workflow":                 {func(p *PullRequest) { p.Files = []string{"README.md", ".github/workflows/ci.yml"} }, false, "user has not approved"},
		"project key place":        {func(p *PullRequest) { p.Files = []string{"docs/adr/030-x.md"} }, false, "user has not approved"},
		"gate's own code":          {func(p *PullRequest) { p.Files = []string{"internal/gate/gate.rego"} }, false, "user has not approved"},
		"key place, user approved": {func(p *PullRequest) { p.Files = []string{".github/x"}; p.Reviews = append(p.Reviews, userApproves) }, true, ""},
		"key place, user approved an old commit": {func(p *PullRequest) {
			p.Files = []string{".github/x"}
			p.Reviews = append(p.Reviews, Review{user, "APPROVED", "old", 0, false})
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
		"approved":                {[]Review{{reviewer, "APPROVED", head, 0, false}}, true},
		"case of the login":       {[]Review{{"Yagihash-Cage-Reviewer[bot]", "APPROVED", head, 0, false}}, true},
		"dismissed":               {[]Review{{reviewer, "APPROVED", head, 0, false}, {reviewer, "DISMISSED", head, 0, false}}, false},
		"approved again":          {[]Review{{reviewer, "CHANGES_REQUESTED", head, 0, false}, {reviewer, "APPROVED", head, 0, false}}, true},
		"only comments":           {[]Review{{reviewer, "COMMENTED", head, 0, false}}, false},
		"approval of a later one": {[]Review{{reviewer, "APPROVED", head, 0, false}, {reviewer, "APPROVED", "newer", 0, false}}, false},
	} {
		if got := ApprovedOn(c.reviews, reviewer, head); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}

func TestDependsOn(t *testing.T) {
	body := "Summary\n\nDepends-On: #12\ndepends-on: #3\n  Depends-On:   #12  \nNot Depends-On: #9\nThis depends on #9.\n- Depends-On: #4, #5\n**Depends-On:** #6\n1. Depends-On: #7\n> Depends-On: #8\n`Depends-On: #10`\nDepends-On: #0\nDepends-On: 4\nDepends-On: #99999999999\nDepends on: #11\nDependsOn: #11\nDepends On #11\n- `Depends-On` lines are read when deciding.\nDepends on the API change landing first.\n"
	deps, bad := DependsOn(body)
	if !slices.Equal(deps, []int{12, 3, 4, 5, 6, 7, 8, 10}) {
		t.Errorf("deps = %v", deps)
	}
	if want := []string{"Depends-On: #0", "Depends-On: 4", "Depends-On: #99999999999", "Depends on: #11", "DependsOn: #11", "Depends On #11"}; !slices.Equal(bad, want) {
		t.Errorf("unreadable = %q, want %q", bad, want)
	}
}

func TestFilesMustBeOfTheHead(t *testing.T) {
	pr := ready()
	pr.FilesAt = "older"
	if _, err := newGate(t, nil).Decide(context.Background(), pr, nil); err == nil {
		t.Error("files of another commit were taken")
	}
}

func TestAProjectFileNamedLikeTheBuiltIn(t *testing.T) {
	g := newGate(t, &policy.Module{Name: "gate.rego", Source: project.Source})
	pr := ready()
	pr.Files = []string{".github/x"}
	if d := decide(t, g, pr); d.Pass {
		t.Error("a project file named gate.rego replaced the built-in rules")
	}
}

func TestABadPatternFailsAtStart(t *testing.T) {
	_, err := New(context.Background(), Who{User: user, Reviewer: reviewer}, &policy.Module{Name: "p.rego", Source: "package cage.project\n\nkey_paths := {\"docs/adr/[**\"}\n"})
	if err == nil {
		t.Error("a bad glob in key_paths was taken")
	}
}

func TestDismissalsByOthersDoNotLiftTheUsersRequest(t *testing.T) {
	g := newGate(t, project)
	for name, c := range map[string]struct {
		dismissals []Dismissal
		pass       bool
	}{
		"dismissed by the developer": {[]Dismissal{{Actor: dev, ReviewID: 41}}, false},
		"nobody knows by whom":       {nil, false},
		"another review dismissed":   {[]Dismissal{{Actor: user, ReviewID: 40}}, false},
		"dismissed by the user":      {[]Dismissal{{Actor: user, ReviewID: 41}}, true},
	} {
		pr := ready()
		pr.Reviews = append(pr.Reviews, Review{user, "DISMISSED", "old", 41, false})
		pr.Dismissals = c.dismissals
		d := decide(t, g, pr)
		if d.Pass != c.pass {
			t.Errorf("%s: pass = %v, want %v (%v)", name, d.Pass, c.pass, d.Missing)
		}
		if !c.pass && !slices.Contains(d.Missing, "the user requested changes") {
			t.Errorf("%s: missing = %v", name, d.Missing)
		}
	}
}

func TestEveryChangedFileMustBeListed(t *testing.T) {
	pr := ready()
	pr.ChangedFiles = 2
	if _, err := newGate(t, nil).Decide(context.Background(), pr, nil); err == nil {
		t.Error("a partial file list was decided on")
	}
	pr.ChangedFiles = 1
	if _, err := newGate(t, nil).Decide(context.Background(), pr, nil); err != nil {
		t.Errorf("a full list: %v", err)
	}
}

func TestAnUnknownBaseIsSaidSo(t *testing.T) {
	pr := ready()
	pr.Base = ""
	if d := decide(t, newGate(t, nil), pr); d.Pass || !slices.Contains(d.Missing, "the base branch is unknown") {
		t.Errorf("missing = %v", d.Missing)
	}
}

func TestAnAuditedPullRequestWaitsForTheUserAlone(t *testing.T) {
	g := newGate(t, project)
	audit := Review{Login: reviewer, State: "COMMENTED", CommitID: "old", ID: 9, Audit: true}
	pr := func(reviews ...Review) PullRequest {
		return PullRequest{Number: 3, Author: dev, Base: "main", DefaultBranch: "main", HeadSHA: head,
			Files: []string{"a.go"}, FilesAt: head, ChangedFiles: 1, CIOK: true, Reviews: reviews}
	}
	d, err := g.Decide(context.Background(), pr(audit), nil)
	if err != nil {
		t.Fatal(err)
	}
	if d.Pass || !d.NeedsUser || !slices.Contains(d.Missing, "the user has not approved the head commit") || slices.Contains(d.Missing, "the reviewer has not approved the head commit") {
		t.Errorf("audited, no approval: %+v", d)
	}
	d, _ = g.Decide(context.Background(), pr(audit, Review{Login: user, State: "APPROVED", CommitID: head, ID: 10}), nil)
	if !d.Pass {
		t.Errorf("audited, the user approved: %+v", d)
	}
	// A plain comment of the reviewer's is no audit.
	d, _ = g.Decide(context.Background(), pr(Review{Login: reviewer, State: "COMMENTED", CommitID: head, ID: 11}, Review{Login: user, State: "APPROVED", CommitID: head, ID: 12}), nil)
	if d.Pass || !slices.Contains(d.Missing, "the reviewer has not approved the head commit") {
		t.Errorf("not audited: %+v", d)
	}
	// Someone else's marked comment is no audit either.
	d, _ = g.Decide(context.Background(), pr(Review{Login: dev, State: "COMMENTED", CommitID: head, ID: 13, Audit: true}, Review{Login: user, State: "APPROVED", CommitID: head, ID: 14}), nil)
	if d.Pass {
		t.Errorf("the developer's marked comment made an audit: %+v", d)
	}
}

// Whatever the auditor posts can never stand for the reviewer's approval:
// a marked Approve is an audit, and the user's approval is needed.
func TestAMarkedApproveIsAnAudit(t *testing.T) {
	g := newGate(t, project)
	pr := PullRequest{Number: 3, Author: dev, Base: "main", DefaultBranch: "main", HeadSHA: head,
		Files: []string{"a.go"}, FilesAt: head, ChangedFiles: 1, CIOK: true,
		Reviews: []Review{{Login: reviewer, State: "APPROVED", CommitID: head, ID: 1, Audit: true}}}
	d, err := g.Decide(context.Background(), pr, nil)
	if err != nil {
		t.Fatal(err)
	}
	if d.Pass || !slices.Contains(d.Missing, "the user has not approved the head commit") {
		t.Errorf("%+v", d)
	}
}
