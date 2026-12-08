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
		"ready":                     {func(*PullRequest) {}, true, ""},
		"task ended ready on head":  {func(p *PullRequest) { p.Task = &TaskState{Started: true, ReadyHead: head} }, true, ""},
		"task not ended ready":      {func(p *PullRequest) { p.Task = &TaskState{Started: true} }, false, "has not ended as ready"},
		"task ready on old head":    {func(p *PullRequest) { p.Task = &TaskState{Started: true, ReadyHead: "old"} }, false, "has not ended as ready"},
		"task not started":          {func(p *PullRequest) { p.Task = &TaskState{ReadyHead: head} }, false, "the task is not started"},
		"draft":                     {func(p *PullRequest) { p.Draft = true }, false, "draft"},
		"base is a parent branch":   {func(p *PullRequest) { p.Base = "feat/parent" }, false, "not the default branch"},
		"ci not passed":             {func(p *PullRequest) { p.CIOK = false }, false, "ci-ok"},
		"no review":                 {func(p *PullRequest) { p.Reviews = nil }, false, "reviewer has not approved"},
		"review of an old commit":   {func(p *PullRequest) { p.Reviews[0].CommitID = "old" }, false, "reviewer has not approved"},
		"changes requested after":   {func(p *PullRequest) { p.Reviews = append(p.Reviews, Review{reviewer, "CHANGES_REQUESTED", head, 0}) }, false, "reviewer has not approved"},
		"a comment after approval":  {func(p *PullRequest) { p.Reviews = append(p.Reviews, Review{reviewer, "COMMENTED", head, 0}) }, true, ""},
		"another app approves":      {func(p *PullRequest) { p.Reviews = []Review{{"someone[bot]", "APPROVED", head, 0}} }, false, "reviewer has not approved"},
		"built-in key place":        {func(p *PullRequest) { p.Files = []string{".github/ghmint/cage-developer.rego"} }, false, "user has not approved"},
		"workflow":                  {func(p *PullRequest) { p.Files = []string{"README.md", ".github/workflows/ci.yml"} }, false, "user has not approved"},
		"repository memory":         {func(p *PullRequest) { p.Files = []string{"CLAUDE.md"} }, false, "user has not approved"},
		"a rule of the memory":      {func(p *PullRequest) { p.Files = []string{".claude/rules/size.md"} }, false, "user has not approved"},
		"a CLAUDE.md below the top": {func(p *PullRequest) { p.Files = []string{"docs/CLAUDE.md"} }, true, ""},
		"project key place":         {func(p *PullRequest) { p.Files = []string{"docs/adr/030-x.md"} }, false, "user has not approved"},
		"gate's own code":           {func(p *PullRequest) { p.Files = []string{"internal/gate/gate.rego"} }, false, "user has not approved"},
		"key place, user approved":  {func(p *PullRequest) { p.Files = []string{".github/x"}; p.Reviews = append(p.Reviews, userApproves) }, true, ""},
		"key place, user approved an old commit": {func(p *PullRequest) {
			p.Files = []string{".github/x"}
			p.Reviews = append(p.Reviews, Review{user, "APPROVED", "old", 0})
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
		"user's own PR, key place":         {func(p *PullRequest) { p.Author = user; p.Files = []string{"docs/adr/030-x.md"} }, false, "+1 its description"},
		"user's own PR, key place, +1":     {func(p *PullRequest) { p.Author = user; p.Files = []string{"docs/adr/030-x.md"}; p.PlusOne = true }, true, ""},
		"key place, +1":                    {func(p *PullRequest) { p.Files = []string{".github/x"}; p.PlusOne = true }, true, ""},
		"the user asked for changes, +1": {func(p *PullRequest) {
			p.Reviews = append(p.Reviews, Review{user, "CHANGES_REQUESTED", head, 0})
			p.PlusOne = true
		}, true, ""},
		"+1, no review":      {func(p *PullRequest) { p.Reviews = nil; p.PlusOne = true }, false, "reviewer has not approved"},
		"+1, ci not passed":  {func(p *PullRequest) { p.CIOK = false; p.PlusOne = true }, false, "ci-ok"},
		"+1, draft":          {func(p *PullRequest) { p.Draft = true; p.PlusOne = true }, false, "draft"},
		"+1, task not ready": {func(p *PullRequest) { p.Task = &TaskState{Started: true}; p.PlusOne = true }, false, "has not ended as ready"},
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
		"approved":                {[]Review{{reviewer, "APPROVED", head, 0}}, true},
		"case of the login":       {[]Review{{"Yagihash-Cage-Reviewer[bot]", "APPROVED", head, 0}}, true},
		"dismissed":               {[]Review{{reviewer, "APPROVED", head, 0}, {reviewer, "DISMISSED", head, 0}}, false},
		"approved again":          {[]Review{{reviewer, "CHANGES_REQUESTED", head, 0}, {reviewer, "APPROVED", head, 0}}, true},
		"only comments":           {[]Review{{reviewer, "COMMENTED", head, 0}}, false},
		"approval of a later one": {[]Review{{reviewer, "APPROVED", head, 0}, {reviewer, "APPROVED", "newer", 0}}, false},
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
		"a stale approval dismissed": {[]Dismissal{{Actor: "github-actions", ReviewID: 41, WasState: "approved"}}, true},
		"a comment dismissed":        {[]Dismissal{{Actor: dev, ReviewID: 41, WasState: "commented"}}, true},
		"a change request dismissed": {[]Dismissal{{Actor: dev, ReviewID: 41, WasState: "changes_requested"}}, false},
		"approval of another review": {[]Dismissal{{Actor: dev, ReviewID: 40, WasState: "approved"}}, false},
	} {
		pr := ready()
		pr.Reviews = append(pr.Reviews, Review{user, "DISMISSED", "old", 41})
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
	pr.Changes = []FileChange{{Path: "internal/cli/cli.go", Status: "modified", Additions: 1}}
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

const sizeLimit = `package cage.project

max_code_lines := 400
not_code := {"*_test.go", "**/*_test.go", "testdata/**", "**/testdata/**", "docs/**", "*.md", "**/*.md", "go.sum", "CHANGELOG.md"}
`

func TestSizeOfTheCode(t *testing.T) {
	big := func(path string, n int) FileChange {
		return FileChange{Path: path, Status: "modified", Additions: n - 1, Deletions: 1}
	}
	for name, c := range map[string]struct {
		changes []FileChange
		limit   bool // the project sets a limit
		reason  string
	}{
		"at the limit":            {[]FileChange{big("a.go", 400)}, true, ""},
		"over the limit":          {[]FileChange{big("a.go", 300), big("b/c.go", 512)}, true, "the code changes 812 lines; the limit is 400"},
		"tests are not code":      {[]FileChange{big("a.go", 100), big("a_test.go", 900), big("x/y/b_test.go", 900), big("x/testdata/f.json", 900)}, true, ""},
		"docs are not code":       {[]FileChange{big("docs/adr/041.md", 900), big("README.md", 900), big("docs/x.txt", 900), big("go.sum", 900), big("CHANGELOG.md", 900)}, true, ""},
		"a rename with no change": {[]FileChange{{Path: "b.go", Previous: "a.go", Status: "renamed"}, big("c.go", 400)}, true, ""},
		"a removed file counts":   {[]FileChange{{Path: "a.go", Status: "removed", Deletions: 500}}, true, "the code changes 500 lines; the limit is 400"},
		"no limit in the project": {[]FileChange{big("a.go", 5000)}, false, ""},
	} {
		src := sizeLimit
		if !c.limit {
			src = "package cage.project\n\nkey_paths := set()\n"
		}
		pr := ready()
		pr.Changes, pr.Files, pr.ChangedFiles = c.changes, nil, len(c.changes)
		for _, ch := range c.changes {
			pr.Files = append(pr.Files, ch.Path)
		}
		d := decide(t, newGate(t, &policy.Module{Name: "p.rego", Source: src}), pr)
		got := ""
		for _, m := range d.Missing {
			if strings.HasPrefix(m, "the code changes") {
				got = m
			}
		}
		if got != c.reason || d.Pass != (c.reason == "") {
			t.Errorf("%s: missing = %v, want %q (pass %v)", name, d.Missing, c.reason, d.Pass)
		}
	}
}

func TestSizeAppliesToTheUsersPullRequest(t *testing.T) {
	pr := ready()
	pr.Author = user
	pr.Changes, pr.Files, pr.ChangedFiles = []FileChange{{Path: "a.go", Status: "added", Additions: 401}}, []string{"a.go"}, 1
	d := decide(t, newGate(t, &policy.Module{Name: "p.rego", Source: sizeLimit}), pr)
	if d.Pass || !slices.Contains(d.Missing, "the code changes 401 lines; the limit is 400") {
		t.Errorf("missing = %v", d.Missing)
	}
}

const existingOnly = `package cage.project

key_paths_existing := {"docs/adr/**"}
`

func TestAddingToAnExistingOnlyPlaceNeedsNoUser(t *testing.T) {
	for name, c := range map[string]struct {
		changes []FileChange
		user    bool // the user is needed
		reason  string
	}{
		"a new ADR":           {[]FileChange{{Path: "docs/adr/036.md", Status: "added"}}, false, ""},
		"a new ADR and code":  {[]FileChange{{Path: "docs/adr/036.md", Status: "added"}, {Path: "a.go", Status: "modified"}}, false, ""},
		"a modified ADR":      {[]FileChange{{Path: "docs/adr/029.md", Status: "modified"}}, true, "docs/adr/029.md changes an existing decision"},
		"a removed ADR":       {[]FileChange{{Path: "docs/adr/029.md", Status: "removed"}}, true, "docs/adr/029.md changes an existing decision"},
		"a new and an old":    {[]FileChange{{Path: "docs/adr/036.md", Status: "added"}, {Path: "docs/adr/029.md", Status: "modified"}}, true, "docs/adr/029.md changes an existing decision"},
		"a rename out":        {[]FileChange{{Path: "docs/other/29.md", Previous: "docs/adr/029.md", Status: "renamed"}}, true, "docs/adr/029.md changes an existing decision"},
		"a rename in":         {[]FileChange{{Path: "docs/adr/030.md", Previous: "docs/old/30.md", Status: "renamed"}}, true, "docs/adr/030.md changes an existing decision"},
		"a file with no size": {nil, true, "docs/adr/029.md changes an existing decision"},
	} {
		pr := ready()
		pr.Files = []string{"docs/adr/029.md"}
		if c.changes != nil {
			pr.Files = nil
			for _, ch := range c.changes {
				pr.Files = append(pr.Files, ch.Path)
				if ch.Previous != "" {
					pr.Files = append(pr.Files, ch.Previous)
				}
			}
			pr.Changes, pr.ChangedFiles = c.changes, len(c.changes)
		}
		d := decide(t, newGate(t, &policy.Module{Name: "p.rego", Source: existingOnly}), pr)
		if d.NeedsUser != c.user || d.Pass == c.user {
			t.Errorf("%s: needs user %v, pass %v (missing %v)", name, d.NeedsUser, d.Pass, d.Missing)
		}
		if c.reason != "" && !slices.ContainsFunc(d.Missing, func(m string) bool { return strings.Contains(m, c.reason) }) {
			t.Errorf("%s: missing = %v, want one with %q", name, d.Missing, c.reason)
		}
	}
}

func TestKeyPathsStillMeansAnyChange(t *testing.T) {
	pr := ready()
	pr.Files = []string{"docs/adr/036.md"}
	pr.Changes, pr.ChangedFiles = []FileChange{{Path: "docs/adr/036.md", Status: "added"}}, 1
	src := existingOnly + "\nkey_paths := {\"docs/adr/**\"}\n"
	d := decide(t, newGate(t, &policy.Module{Name: "p.rego", Source: src}), pr)
	if !d.NeedsUser || !slices.ContainsFunc(d.Missing, func(m string) bool { return strings.Contains(m, "any change needs the user") }) {
		t.Errorf("needs user %v, missing %v", d.NeedsUser, d.Missing)
	}
}

// release is tagpr's release pull request that may pass: CI passed, and it
// changes CHANGELOG.md alone.
func release() PullRequest {
	return PullRequest{
		Number: 9, Repo: "yagihash/cage", Author: "yagihash-ghmint[bot]", Base: "main", DefaultBranch: "main", HeadSHA: head,
		HeadRef: "tagpr-from-v1.2.3", HeadRepo: "yagihash/cage",
		Files: []string{"CHANGELOG.md"}, FilesAt: head,
		Changes: []FileChange{{Path: "CHANGELOG.md", Status: "modified", Additions: 900}},
		CIOK:    true,
	}
}

const tagpr = "yagihash-ghmint[bot]"

func newReleaseGate(t *testing.T, p *policy.Module) *Gate {
	t.Helper()
	g, err := New(context.Background(), Who{User: user, Reviewer: reviewer, Tagpr: tagpr}, p)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func TestReleasePullRequest(t *testing.T) {
	g := newReleaseGate(t, &policy.Module{Name: "cage.rego", Source: `package cage.project

key_paths := {"docs/adr/**"}
key_paths_existing := {"CHANGELOG.md"}
max_code_lines := 10
`})
	for name, c := range map[string]struct {
		change  func(*PullRequest)
		pass    bool
		missing string
	}{
		"changelog only":             {func(*PullRequest) {}, true, ""},
		"no review asked":            {func(p *PullRequest) { p.Reviews = nil }, true, ""},
		"reviewer requested changes": {func(p *PullRequest) { p.Reviews = []Review{{reviewer, "CHANGES_REQUESTED", head, 0}} }, true, ""},
		"reviewer asked the user":    {func(p *PullRequest) { p.Requests = []ReviewRequest{{reviewer, user}} }, true, ""},
		"ci not passed":              {func(p *PullRequest) { p.CIOK = false }, false, "ci-ok"},
		"draft":                      {func(p *PullRequest) { p.Draft = true }, false, "draft"},
		"user requested changes":     {func(p *PullRequest) { p.Reviews = []Review{{user, "CHANGES_REQUESTED", head, 0}} }, false, "the user requested changes"},
		"more than the changelog":    {func(p *PullRequest) { p.Files = append(p.Files, "docs/adr/090.md") }, false, "changes more than CHANGELOG.md"},
		"more, with the user's +1":   {func(p *PullRequest) { p.Files = append(p.Files, "docs/adr/090.md"); p.PlusOne = true }, true, ""},
		"more, with the user's Approve": {func(p *PullRequest) {
			p.Files = append(p.Files, "main.go")
			p.Reviews = []Review{{user, "APPROVED", head, 0}}
		}, false, "changes more than CHANGELOG.md"},
		"more, an unbound +1": {func(p *PullRequest) {
			p.Files = append(p.Files, "main.go")
			p.PlusOneLooked, p.PlusOnes = true, map[string][]int64{user: {1}}
		}, false, "does not count for this head"},
		"no file":               {func(p *PullRequest) { p.Files, p.Changes = []string{}, nil }, false, "changes no file"},
		"the changelog removed": {func(p *PullRequest) { p.Changes[0].Status = "removed" }, false, "changes more than CHANGELOG.md"},
		"a changelog below the top": {func(p *PullRequest) {
			p.Files, p.Changes[0].Path = []string{"docs/CHANGELOG.md"}, "docs/CHANGELOG.md"
		}, false, "changes more than CHANGELOG.md"},
		"another file only": {func(p *PullRequest) {
			p.Files, p.Changes[0].Path = []string{"main.go"}, "main.go"
		}, false, "changes more than CHANGELOG.md"},
		"a fork's tagpr branch": {func(p *PullRequest) { p.HeadRepo = "someone/cage" }, false, "reviewer has not approved"},
		"another branch":        {func(p *PullRequest) { p.HeadRef = "feat/tagpr-from-v1" }, false, "reviewer has not approved"},
		"another author":        {func(p *PullRequest) { p.Author = dev }, false, "reviewer has not approved"},
	} {
		t.Run(name, func(t *testing.T) {
			pr := release()
			c.change(&pr)
			d := decide(t, g, pr)
			if d.Pass != c.pass {
				t.Fatalf("pass = %v, want %v (missing %q)", d.Pass, c.pass, d.Missing)
			}
			if c.missing != "" && !slices.ContainsFunc(d.Missing, func(m string) bool { return strings.Contains(m, c.missing) }) {
				t.Errorf("missing = %q, want one with %q", d.Missing, c.missing)
			}
			if IsRelease(pr, tagpr) && (len(d.KeyFiles) > 0 || d.NeedsUser) {
				t.Errorf("a release names key places: %q, needs the user %v", d.KeyFiles, d.NeedsUser)
			}
		})
	}
}

func TestAStopHoldsTheReleasePullRequest(t *testing.T) {
	g := newReleaseGate(t, nil)
	d, err := g.Decide(context.Background(), release(), []Stop{{Source: "the monitor", Reason: "stopped"}})
	if err != nil {
		t.Fatal(err)
	}
	if d.Pass {
		t.Fatalf("a stop did not hold the release pull request")
	}
}

func TestIsRelease(t *testing.T) {
	if !IsRelease(release(), tagpr) {
		t.Error("tagpr's release pull request is not one")
	}
	if IsRelease(release(), "") {
		t.Error("with no tagpr App, a pull request is one")
	}
	pr := release()
	pr.Repo = ""
	if IsRelease(pr, tagpr) {
		t.Error("a pull request of an unknown repository is one")
	}
}

func TestWithoutATagprAppTheReleaseIsReviewed(t *testing.T) {
	d := decide(t, newGate(t, nil), release())
	if d.Pass || !slices.Contains(d.Missing, "the reviewer has not approved the head commit") {
		t.Fatalf("missing = %q, want the reviewer's approval", d.Missing)
	}
}
