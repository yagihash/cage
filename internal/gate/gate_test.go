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

// release is tagpr's release pull request that may pass: CI passed, and the
// user approved its head.
func release() PullRequest {
	return PullRequest{
		Number: 9, Repo: "yagihash/cage", Author: "yagihash-ghmint[bot]", Base: "main", DefaultBranch: "main", HeadSHA: head,
		HeadRef: "tagpr-from-v1.2.3", HeadRepo: "yagihash/cage",
		Files: []string{"CHANGELOG.md"}, FilesAt: head,
		Changes: []FileChange{{Path: "CHANGELOG.md", Status: "modified", Additions: 900}},
		Reviews: []Review{{user, "APPROVED", head, 0}},
		CIOK:    true,
	}
}

func TestReleasePullRequest(t *testing.T) {
	g := newGate(t, &policy.Module{Name: "cage.rego", Source: `package cage.project

key_paths := {"docs/adr/**"}
key_paths_existing := {"CHANGELOG.md"}
max_code_lines := 10
`})
	for name, c := range map[string]struct {
		change  func(*PullRequest)
		pass    bool
		missing string
	}{
		"the user's Approve":         {func(*PullRequest) {}, true, ""},
		"no review":                  {func(p *PullRequest) { p.Reviews = nil }, false, "approved the head commit of tagpr's release"},
		"an older head's Approve":    {func(p *PullRequest) { p.Reviews = []Review{{user, "APPROVED", "old", 0}} }, false, "approved the head commit of tagpr's release"},
		"the user's +1 only":         {func(p *PullRequest) { p.Reviews, p.PlusOne = nil, true }, false, "approved the head commit of tagpr's release"},
		"reviewer requested changes": {func(p *PullRequest) { p.Reviews = append(p.Reviews, Review{reviewer, "CHANGES_REQUESTED", head, 0}) }, true, ""},
		"reviewer asked the user":    {func(p *PullRequest) { p.Requests = []ReviewRequest{{reviewer, user}} }, true, ""},
		"ci not passed":              {func(p *PullRequest) { p.CIOK = false }, false, "ci-ok"},
		"draft":                      {func(p *PullRequest) { p.Draft = true }, false, "draft"},
		"user requested changes":     {func(p *PullRequest) { p.Reviews = []Review{{user, "CHANGES_REQUESTED", head, 0}} }, false, "the user requested changes"},
		"a key place and code": {func(p *PullRequest) {
			p.Files = append(p.Files, "docs/adr/090.md", "main.go")
			p.Changes = append(p.Changes, FileChange{Path: "main.go", Status: "modified", Additions: 50})
		}, true, ""},
		"no file":               {func(p *PullRequest) { p.Files, p.Changes = []string{}, nil }, true, ""},
		"a fork's tagpr branch": {func(p *PullRequest) { p.HeadRepo = "someone/cage" }, false, "reviewer has not approved"},
		"another branch":        {func(p *PullRequest) { p.HeadRef = "feat/tagpr-from-v1" }, false, "reviewer has not approved"},
		"another author":        {func(p *PullRequest) { p.Author = dev }, true, ""},
		"the user's own":        {func(p *PullRequest) { p.Author, p.PlusOne = user, true }, false, "cannot approve it: let tagpr open"},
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
			if IsRelease(pr) && slices.ContainsFunc(d.Missing, func(m string) bool { return strings.Contains(m, "+1 its description") }) {
				t.Errorf("a release asks for a +1: %q", d.Missing)
			}
			if IsRelease(pr) && (len(d.KeyFiles) > 0 || !d.NeedsUser) {
				t.Errorf("a release names key places: %q, or needs no user %v", d.KeyFiles, d.NeedsUser)
			}
		})
	}
}

func TestAStopHoldsTheReleasePullRequest(t *testing.T) {
	g := newGate(t, nil)
	d, err := g.Decide(context.Background(), release(), []Stop{{Source: "the monitor", Reason: "stopped"}})
	if err != nil {
		t.Fatal(err)
	}
	if d.Pass {
		t.Fatalf("a stop did not hold the release pull request")
	}
}

func TestIsRelease(t *testing.T) {
	if !IsRelease(release()) {
		t.Error("tagpr's release pull request is not one")
	}
	pr := release()
	pr.Author = "github-actions[bot]"
	if !IsRelease(pr) {
		t.Error("a release pull request opened with GITHUB_TOKEN is not one")
	}
	pr = release()
	pr.Repo = ""
	if IsRelease(pr) {
		t.Error("a pull request of an unknown repository is one")
	}
}

// The guards mode asks the user only for ghmint's policies, the CI workflow,
// the project's own key places and tagpr's release pull request.
func TestGuardsMode(t *testing.T) {
	proj := &policy.Module{Name: "cage.rego", Source: `package cage.project

key_paths := {"docs/adr/**"}
key_paths_existing := {"CHANGELOG.md"}
`}
	guards := func(ci string) *Gate {
		g, err := New(context.Background(), Who{User: user, Reviewer: reviewer}, proj, WithUserReview(UserReviewGuards, ci))
		if err != nil {
			t.Fatal(err)
		}
		return g
	}
	for name, c := range map[string]struct {
		ci     string
		change func(*PullRequest)
		pass   bool
		needs  bool
	}{
		"ghmint's policy":                  {"", func(p *PullRequest) { p.Files = []string{".github/ghmint/cage-developer.rego"} }, false, true},
		"the CI workflow":                  {"", func(p *PullRequest) { p.Files = []string{".github/workflows/ci.yml"} }, false, true},
		"a CI workflow of another name":    {".github/workflows/test.yml", func(p *PullRequest) { p.Files = []string{".github/workflows/test.yml"} }, false, true},
		"the default CI name, once moved":  {".github/workflows/test.yml", func(p *PullRequest) { p.Files = []string{".github/workflows/ci.yml"} }, true, false},
		"auto-merge.yml":                   {"", func(p *PullRequest) { p.Files = []string{".github/workflows/auto-merge.yml"} }, true, false},
		"tagpr's workflow":                 {"", func(p *PullRequest) { p.Files = []string{".github/workflows/tagpr.yml"} }, true, false},
		"CLAUDE.md":                        {"", func(p *PullRequest) { p.Files = []string{"CLAUDE.md", ".claude/rules/a.md", "CODEOWNERS"} }, true, false},
		"tagpr's settings":                 {"", func(p *PullRequest) { p.Files = []string{".tagpr"} }, false, true},
		".github as one entry":             {"", func(p *PullRequest) { p.Files = []string{".github"} }, false, true},
		".claude as one entry":             {"", func(p *PullRequest) { p.Files = []string{".claude"} }, true, false},
		"the project's key_paths":          {"", func(p *PullRequest) { p.Files = []string{"docs/adr/1.md"} }, false, true},
		"the project's key_paths_existing": {"", func(p *PullRequest) { p.Files = []string{"CHANGELOG.md"} }, false, true},
		"the reviewer asks for the user": {"", func(p *PullRequest) {
			p.Requests = []ReviewRequest{{Actor: reviewer, Requested: user}}
		}, true, false},
	} {
		pr := ready()
		c.change(&pr)
		d := decide(t, guards(c.ci), pr)
		if d.Pass != c.pass || d.NeedsUser != c.needs {
			t.Errorf("%s: pass %v needs_user %v (%q)", name, d.Pass, d.NeedsUser, d.Missing)
		}
	}
	// The default mode is as it was.
	pr := ready()
	pr.Requests = []ReviewRequest{{Actor: reviewer, Requested: user}}
	if d := decide(t, newGate(t, proj), pr); d.Pass || !d.NeedsUser {
		t.Errorf("default mode: the reviewer's request needs the user: %+v", d)
	}
	// A release needs the user's approval of its head as in the default
	// mode, also when it changes no guard, and it is still not reviewed.
	rel := release()
	rel.Reviews = nil
	g := guards("")
	if d := decide(t, g, rel); d.Pass || !d.NeedsUser || !slices.Contains(d.Missing, "the user has not approved the head commit of tagpr's release pull request") {
		t.Errorf("release in guards mode without the user's approval: %+v", d)
	} else if !g.WaitsForUser(rel, d) {
		t.Errorf("release in guards mode does not wait for the user: %+v", d)
	}
	rel.PlusOne = true
	if d := decide(t, g, rel); d.Pass {
		t.Errorf("release in guards mode passed on a +1: %+v", d)
	}
	rel.PlusOne = false
	rel.Reviews = []Review{{Login: user, State: "APPROVED", CommitID: head}}
	if d := decide(t, g, rel); !d.Pass || len(d.Missing) > 0 {
		t.Errorf("release in guards mode with the user's approval: %+v", d)
	}
	rel.Reviews = []Review{{Login: user, State: "APPROVED", CommitID: "old"}}
	if d := decide(t, g, rel); d.Pass {
		t.Errorf("release in guards mode passed on an approval of an old head: %+v", d)
	}
	rel = release()
	rel.Author, rel.PlusOne = user, true
	if d := decide(t, g, rel); d.Pass || !slices.ContainsFunc(d.Missing, func(m string) bool { return strings.Contains(m, "cannot approve it: let tagpr open") }) {
		t.Errorf("the user's own release in guards mode: %+v", d)
	}
	rel = release()
	rel.Reviews = nil
	rel.Files = []string{".github/ghmint/cage-developer.rego"}
	rel.Changes = []FileChange{{Path: rel.Files[0], Status: "modified"}}
	if d := decide(t, g, rel); d.Pass || !d.NeedsUser {
		t.Errorf("release that changes a guard: %+v", d)
	}
	rel = release()
	rel.Reviews = nil
	rel.CIOK = false
	if d := decide(t, guards(""), rel); d.Pass {
		t.Errorf("release without CI passed: %+v", d)
	}
}

func TestValidateUserReview(t *testing.T) {
	for _, c := range []struct {
		mode, ci string
		ok       bool
	}{
		{"", "", true}, {"all", "", true}, {"guards", "", true}, {"guards", ".github/workflows/test.yml", true},
		{"all", ".github/workflows/ci.yml", true}, {"some", "", false}, {"guards", "/ci.yml", false}, {"guards", "./ci.yml", false}, {"guards", ".github/ci/", false},
	} {
		if err := ValidateUserReview(c.mode, c.ci); (err == nil) != c.ok {
			t.Errorf("%q %q: %v", c.mode, c.ci, err)
		}
	}
}

// The gate tells of a head that waits for the user only: one the user must
// approve, and that waits for nobody before them.
func TestWaitsForUser(t *testing.T) {
	g := newGate(t, project)
	key := func(pr *PullRequest) { pr.Files = []string{"docs/adr/1.md"} }
	for name, c := range map[string]struct {
		change func(*PullRequest)
		want   bool
	}{
		"a key file":  {key, true},
		"no key file": {func(*PullRequest) {}, false},
		"the user approved": {func(pr *PullRequest) {
			key(pr)
			pr.Reviews = append(pr.Reviews, Review{Login: user, State: "APPROVED", CommitID: head})
		}, false},
		"the user +1'd":                 {func(pr *PullRequest) { key(pr); pr.PlusOne = true }, false},
		"a draft":                       {func(pr *PullRequest) { key(pr); pr.Draft = true }, false},
		"CI has not passed":             {func(pr *PullRequest) { key(pr); pr.CIOK = false }, false},
		"the reviewer has not approved": {func(pr *PullRequest) { key(pr); pr.Reviews = nil }, false},
		"the reviewer approved an older head": {func(pr *PullRequest) {
			key(pr)
			pr.Reviews = []Review{{Login: reviewer, State: "APPROVED", CommitID: "old"}}
		}, false},
		"a task ready on the head":     {func(pr *PullRequest) { key(pr); pr.Task = &TaskState{Started: true, ReadyHead: head} }, true},
		"a task not ready on the head": {func(pr *PullRequest) { key(pr); pr.Task = &TaskState{Started: true, ReadyHead: "old"} }, false},
		"a task not started":           {func(pr *PullRequest) { key(pr); pr.Task = &TaskState{ReadyHead: head} }, false},
		"the reviewer asked for the user": {func(pr *PullRequest) {
			pr.Requests = []ReviewRequest{{Actor: reviewer, Requested: user}}
		}, true},
		"tagpr's release, not reviewed by the reviewer": {func(pr *PullRequest) {
			pr.HeadRef, pr.HeadRepo, pr.Reviews = "tagpr-from-v1.0.0", "o/r", nil
		}, true},
		"tagpr's release, +1'd: no approval there": {func(pr *PullRequest) {
			pr.HeadRef, pr.HeadRepo, pr.Reviews, pr.PlusOne = "tagpr-from-v1.0.0", "o/r", nil, true
		}, true},
	} {
		t.Run(name, func(t *testing.T) {
			pr := ready()
			pr.Repo, pr.HeadRepo = "o/r", "o/r"
			c.change(&pr)
			d := decide(t, g, pr)
			if got := g.WaitsForUser(pr, d); got != c.want {
				t.Errorf("WaitsForUser = %v, want %v (decision %+v)", got, c.want, d)
			}
		})
	}
}

// A pull request from another repository needs the user, whatever it
// changes and in both modes: anyone may open one.
func TestAPullRequestFromAnotherRepositoryNeedsTheUser(t *testing.T) {
	guards, err := New(context.Background(), Who{User: user, Reviewer: reviewer}, project, WithUserReview(UserReviewGuards, ""))
	if err != nil {
		t.Fatal(err)
	}
	for name, g := range map[string]*Gate{"all": newGate(t, project), "guards": guards} {
		fork := ready()
		fork.Repo, fork.HeadRepo, fork.HeadRef, fork.Author = "o/r", "x/r", "fix", "someone"
		d := decide(t, g, fork)
		if d.Pass || !d.NeedsUser || !slices.Contains(d.Missing, "the user has not approved the head commit (the pull request comes from another repository)") {
			t.Errorf("%s: a fork's pull request: %+v", name, d)
		}
		gone := fork
		gone.HeadRepo = "" // the fork was deleted
		if d := decide(t, g, gone); d.Pass || !d.NeedsUser {
			t.Errorf("%s: a pull request whose repository is gone: %+v", name, d)
		}
		approved := fork
		approved.Reviews = append(slices.Clone(fork.Reviews), Review{Login: user, State: "APPROVED", CommitID: head})
		if d := decide(t, g, approved); !d.Pass || !d.NeedsUser {
			t.Errorf("%s: approved by the user: %+v", name, d)
		}
		stale := fork
		stale.Reviews = append(slices.Clone(fork.Reviews), Review{Login: user, State: "APPROVED", CommitID: "old"})
		if d := decide(t, g, stale); d.Pass {
			t.Errorf("%s: approved on an earlier head: %+v", name, d)
		}
		plus := fork
		plus.PlusOne = true
		if d := decide(t, g, plus); !d.Pass {
			t.Errorf("%s: the user's +1: %+v", name, d)
		}
		own := fork
		own.HeadRepo = "O/R" // GitHub's names do not tell case
		if d := decide(t, g, own); !d.Pass || d.NeedsUser {
			t.Errorf("%s: the repository's own branch: %+v", name, d)
		}
	}
}

// The key places built in: a directory's name alone is that name as one
// entry of the tree (a symbolic link, a submodule), which replaces all
// that is under it, and .tagpr holds commands tagpr runs with its token.
func TestBuiltInKeyPlaces(t *testing.T) {
	g := newGate(t, project)
	for path, key := range map[string]bool{
		".github/workflows/ci.yml": true, ".github": true, ".claude/settings.json": true, ".claude": true,
		"CLAUDE.md": true, "CODEOWNERS": true, "docs/CODEOWNERS": true, ".tagpr": true,
		"sub/.tagpr": false, "sub/.github": false, ".githubx": false, ".tagpr.bak": false, "internal/cli/cli.go": false,
	} {
		pr := ready()
		pr.Files = []string{path}
		d := decide(t, g, pr)
		if d.NeedsUser != key || d.Pass == key || slices.Contains(d.KeyFiles, path) != key {
			t.Errorf("%s: needs_user %v pass %v key files %v, want a key place: %v", path, d.NeedsUser, d.Pass, d.KeyFiles, key)
		}
	}
}

// A line that means to name a dependency is read, or told as unreadable,
// in the spellings people and agents write: in a heading, with a
// full-width colon, another dash, an equals sign or a dash before the
// number. Skipped in silence, the gate would not wait for the dependency.
func TestDependsOnSpellings(t *testing.T) {
	deps, bad := DependsOn("## Depends-On: #5\n### Depends-On #6\nDepends-On\uff1a#7\nDepends\u2011On: #8\nDepends-On= #9\nDepends-On - #10\nThis depends on #11 being merged.\nIt depends-on-nothing: really.\n")
	if !slices.Equal(deps, []int{5}) {
		t.Errorf("deps = %v", deps)
	}
	if want := []string{"### Depends-On #6", "Depends-On\uff1a#7", "Depends\u2011On: #8", "Depends-On= #9", "Depends-On - #10"}; !slices.Equal(bad, want) {
		t.Errorf("unreadable = %q, want %q", bad, want)
	}
}

// The user's Mac does not tell the case of a file's name: a key place is
// one in any case, the project's own too. What lets a file off (added at
// an existing-only place, not code) holds only as written.
func TestKeyPlacesInAnotherCase(t *testing.T) {
	const project = "package cage.project\n\nkey_paths := {\"docs/ADR/**\", \"x/[!A]*\"}\nkey_paths_existing := {\"decisions/**\"}\n" +
		"not_code := {\"docs/**\"}\nmax_code_lines := 10\n"
	for _, c := range []struct {
		mode, file, status string
		user               bool
	}{
		{UserReviewAll, "CLAUDE.md", "added", true},
		{UserReviewAll, "claude.md", "added", true},
		{UserReviewAll, ".Claude/settings.json", "added", true},
		{UserReviewAll, ".GitHub", "added", true},
		{UserReviewAll, ".github/wor\u212aflows/ci.yml", "added", true},
		{UserReviewAll, "docs/claude.md", "added", false},
		{UserReviewGuards, ".github/GHMINT/cage-developer.rego", "added", true},
		{UserReviewGuards, ".github/worKflowS/CI.yml", "modified", true},
		{UserReviewGuards, ".github/workflow\u017f/ci.yml", "modified", true},
		{UserReviewGuards, "claude.md", "added", false},
		{UserReviewAll, "docs/adr/1.md", "added", true},
		// Folded, this pattern leaves out a file that it names as written.
		{UserReviewAll, "x/apple", "added", true},
		{UserReviewAll, "decisions/1.md", "added", false},
		{UserReviewAll, "decisions/1.md", "modified", true},
		{UserReviewAll, "Decisions/1.md", "added", true},
		{UserReviewAll, "Decisions/1.md", "removed", true},
	} {
		g, err := New(context.Background(), Who{User: user, Reviewer: reviewer}, &policy.Module{Name: "p.rego", Source: project}, WithUserReview(c.mode, ""))
		if err != nil {
			t.Fatal(err)
		}
		pr := ready()
		pr.Files, pr.Changes, pr.ChangedFiles = []string{c.file}, []FileChange{{Path: c.file, Status: c.status}}, 1
		if d := decide(t, g, pr); d.NeedsUser != c.user || d.Pass == c.user {
			t.Errorf("%s: %s %s: needs_user %v pass %v (%v), want needs_user %v", c.mode, c.status, c.file, d.NeedsUser, d.Pass, d.Missing, c.user)
		}
	}
	pr := ready()
	pr.Files, pr.Changes, pr.ChangedFiles = []string{"DOCS/a.go"}, []FileChange{{Path: "DOCS/a.go", Status: "added", Additions: 11}}, 1
	if d := decide(t, newGate(t, &policy.Module{Name: "p.rego", Source: project}), pr); d.Pass {
		t.Error("not_code let off a file in another case")
	}
}
