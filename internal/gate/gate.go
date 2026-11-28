// Package gate decides whether a pull request may be merged, and says what
// is missing when it may not (ADR-009, ADR-029). It turns what GitHub says
// about a pull request into facts, and leaves the decision to Rego: the
// built-in rules in gate.rego, and the places a project adds.
package gate

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/yagihash/cage/internal/policy"
)

//go:embed gate.rego
var builtin string

// ProjectPackage is the package a project's policy must declare.
const ProjectPackage = "cage.project"

// Review is one review of a pull request, in the order GitHub gives them
// (oldest first).
type Review struct {
	// Login is the reviewer's login (an App's ends in [bot]).
	Login string
	// State is APPROVED, CHANGES_REQUESTED, COMMENTED or DISMISSED.
	State string
	// CommitID is the commit the review was made on.
	CommitID string
}

// ReviewRequest is a review_requested event in the pull request's timeline.
type ReviewRequest struct {
	// Actor is who asked for the review.
	Actor string
	// Requested is whom it was asked of.
	Requested string
}

// PullRequest is what the gate reads about one pull request.
type PullRequest struct {
	Number        int
	Draft         bool
	Author        string
	Base          string
	DefaultBranch string
	HeadSHA       string
	Body          string
	// Files are the paths the pull request changes (renames: both paths).
	Files    []string
	Reviews  []Review
	Requests []ReviewRequest
	// CIOK is whether the required CI check (ci-ok) passed on HeadSHA.
	CIOK bool
	// Merged reports whether pull request n is merged, for Depends-On.
	Merged func(n int) (bool, error)
}

// Who names the people and Apps the gate looks for.
type Who struct {
	// User is the login of the user, who approves key changes.
	User string
	// Reviewer is the reviewer App's login, such as yagihash-cage-reviewer[bot].
	Reviewer string
}

// Decision is the gate's answer for one head commit.
type Decision struct {
	Pass bool
	// Missing says what keeps it from passing.
	Missing []string
	// KeyFiles are the changed files in places that need the user's approval.
	KeyFiles []string
	// NeedsUser is whether the user's approval is needed.
	NeedsUser bool
}

// Stop is a signal that nothing may be merged: tests that run on the Mac
// failed, a scheduled workflow failed, the monitor (D) stopped the project.
// While any stop stands, no pull request passes.
type Stop struct {
	// Source names where it came from, such as "scheduled workflow nightly".
	Source string
	// Reason says why, in a line.
	Reason string
}

// StopSource reports the stops that stand now. Each kind of signal (the
// Mac's tests, scheduled workflows, the monitor) is one StopSource.
type StopSource interface {
	// Name names the source in a stop it could not check.
	Name() string
	Stops(ctx context.Context) ([]Stop, error)
}

// Stops asks every source. A source that cannot answer is a stop itself:
// what cannot be checked is not taken as fine.
func Stops(ctx context.Context, sources ...StopSource) []Stop {
	var out []Stop
	for _, src := range sources {
		got, err := src.Stops(ctx)
		if err != nil {
			out = append(out, Stop{Source: src.Name(), Reason: "could not be checked: " + err.Error()})
			continue
		}
		out = append(out, got...)
	}
	return out
}

// Gate decides with the built-in rules and a project's policy.
type Gate struct {
	who Who
	q   *policy.Query
}

// New prepares the gate. project is the project's policy (package
// cage.project), or nil for none.
func New(ctx context.Context, who Who, project *policy.Module) (*Gate, error) {
	if who.User == "" || who.Reviewer == "" {
		return nil, errors.New("gate: the user and the reviewer App must be named")
	}
	modules := []policy.Module{{Name: "gate.rego", Source: builtin}}
	if project != nil {
		// A project may only add data under cage.project: a module in
		// cage.gate could add or redefine the built-in rules.
		got, err := policy.Package(*project)
		if err != nil {
			return nil, fmt.Errorf("gate: %s: %w", project.Name, err)
		}
		if got != ProjectPackage {
			return nil, fmt.Errorf("gate: %s declares package %s, want %s", project.Name, got, ProjectPackage)
		}
		modules = append(modules, *project)
	}
	q, err := policy.Prepare(ctx, "data.cage.gate.decision", modules...)
	if err != nil {
		return nil, fmt.Errorf("gate: %w", err)
	}
	return &Gate{who: who, q: q}, nil
}

// input is what gate.rego reads.
type input struct {
	Draft                 bool     `json:"draft"`
	Base                  string   `json:"base"`
	BaseIsDefault         bool     `json:"base_is_default"`
	CIOK                  bool     `json:"ci_ok"`
	ReviewerApproved      bool     `json:"reviewer_approved"`
	UserApproved          bool     `json:"user_approved"`
	ReviewerRequestedUser bool     `json:"reviewer_requested_user"`
	AuthorIsUser          bool     `json:"author_is_user"`
	Files                 []string `json:"files"`
	UnmergedDependencies  []int    `json:"unmerged_dependencies"`
	Stops                 []stop   `json:"stops"`
}

type stop struct {
	Source string `json:"source"`
	Reason string `json:"reason"`
}

// Decide decides for pr's head commit, while stops stand (see Stops).
func (g *Gate) Decide(ctx context.Context, pr PullRequest, stops []Stop) (Decision, error) {
	if pr.HeadSHA == "" {
		return Decision{}, errors.New("gate: the pull request has no head commit")
	}
	in := input{
		Draft:                 pr.Draft,
		Base:                  pr.Base,
		BaseIsDefault:         pr.Base != "" && pr.Base == pr.DefaultBranch,
		CIOK:                  pr.CIOK,
		ReviewerApproved:      ApprovedOn(pr.Reviews, g.who.Reviewer, pr.HeadSHA),
		UserApproved:          ApprovedOn(pr.Reviews, g.who.User, pr.HeadSHA),
		ReviewerRequestedUser: Requested(pr.Requests, g.who.Reviewer, g.who.User),
		AuthorIsUser:          strings.EqualFold(pr.Author, g.who.User),
		Files:                 append([]string{}, pr.Files...),
		UnmergedDependencies:  []int{},
		Stops:                 []stop{},
	}
	for _, st := range stops {
		in.Stops = append(in.Stops, stop(st))
	}
	for _, n := range DependsOn(pr.Body) {
		merged := false
		if pr.Merged != nil {
			var err error
			if merged, err = pr.Merged(n); err != nil {
				return Decision{}, fmt.Errorf("gate: is #%d merged: %w", n, err)
			}
		}
		if !merged {
			in.UnmergedDependencies = append(in.UnmergedDependencies, n)
		}
	}
	v, err := g.q.Eval(ctx, in)
	if err != nil {
		return Decision{}, err
	}
	return toDecision(v)
}

func toDecision(v any) (Decision, error) {
	m, ok := v.(map[string]any)
	if !ok {
		return Decision{}, fmt.Errorf("gate: the decision is %T, not an object", v)
	}
	var d Decision
	pass, ok1 := m["pass"].(bool)
	needs, ok2 := m["needs_user"].(bool)
	missing, ok3 := strings_(m["missing"])
	keys, ok4 := strings_(m["key_files"])
	if !ok1 || !ok2 || !ok3 || !ok4 {
		return Decision{}, fmt.Errorf("gate: the decision has the wrong shape: %v", m)
	}
	d.Pass, d.NeedsUser, d.Missing, d.KeyFiles = pass, needs, missing, keys
	// Fail closed: a pass with something missing is no pass.
	if d.Pass && len(d.Missing) > 0 {
		d.Pass = false
	}
	return d, nil
}

func strings_(v any) ([]string, bool) {
	a, ok := v.([]any)
	if !ok {
		return nil, false
	}
	out := make([]string, 0, len(a))
	for _, e := range a {
		s, ok := e.(string)
		if !ok {
			return nil, false
		}
		out = append(out, s)
	}
	return out, true
}

// ApprovedOn reports whether login's standing review approves commit head:
// the last review by login that is not only a comment must be an approval of
// head. A later push makes an approval of an older commit count for nothing.
func ApprovedOn(reviews []Review, login, head string) bool {
	var last *Review
	for i := range reviews {
		r := &reviews[i]
		if !strings.EqualFold(r.Login, login) || r.State == "COMMENTED" {
			continue
		}
		last = r
	}
	return last != nil && last.State == "APPROVED" && last.CommitID == head
}

// Requested reports whether actor asked requested for a review at any time
// in the pull request (the request leaves the list of requested reviewers
// once answered, but stays in the timeline).
func Requested(requests []ReviewRequest, actor, requested string) bool {
	return slices.ContainsFunc(requests, func(r ReviewRequest) bool {
		return strings.EqualFold(r.Actor, actor) && strings.EqualFold(r.Requested, requested)
	})
}

var dependsOn = regexp.MustCompile(`(?mi)^\s*Depends-On:\s*#(\d+)\s*$`)

// DependsOn returns the pull requests a body names in Depends-On: #N lines.
func DependsOn(body string) []int {
	var out []int
	for _, m := range dependsOn.FindAllStringSubmatch(body, -1) {
		if n, err := strconv.Atoi(m[1]); err == nil && n > 0 && !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}
