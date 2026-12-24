// Package gate decides whether a pull request may be merged, and says what
// is missing when it may not. It turns what GitHub says
// about a pull request into facts, and leaves the decision to Rego: the
// built-in rules in gate.rego, and the places a project adds.
package gate

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gobwas/glob"

	"github.com/yagihash/cage/internal/policy"
)

//go:embed gate.rego
var builtin string

// builtinName is the built-in module's name, which no project file has:
// OPA keeps modules by name, and a second gate.rego would replace it.
const builtinName = "cage:builtin/gate.rego"

// ProjectPackage is the package a project's policy must declare.
const ProjectPackage = "cage.project"

// Review is one review of a pull request, in the order GitHub gives them
// (oldest first).
type Review struct {
	// Login is the reviewer's login (an App's ends in [bot]).
	Login string
	// State is APPROVED, CHANGES_REQUESTED, COMMENTED or DISMISSED.
	State string
	// CommitID is the commit the review was made on; empty for a review
	// made before the pull request's base was last changed, which is of
	// another diff and so of no commit of what the pull request is now.
	CommitID string
	// ID is GitHub's review ID, which a dismissal names.
	ID int64
}

// Talk is a review or a comment in the pull request's timeline.
type Talk struct {
	// Login is who reviewed or commented.
	Login string
	// State is the review's state (APPROVED, CHANGES_REQUESTED,
	// COMMENTED, DISMISSED), or empty for a comment.
	State string
	// CommitID is the commit a review was made on; empty as Review's is.
	CommitID string
	// Body is the review's or the comment's text.
	Body string
	// ReviewID is a review's ID, which its line comments are read by.
	ReviewID int64
}

// ReviewRequest is a review_requested event in the pull request's timeline.
type ReviewRequest struct {
	// Actor is who asked for the review.
	Actor string
	// Requested is whom it was asked of.
	Requested string
}

// Dismissal is a review_dismissed event in the pull request's timeline.
type Dismissal struct {
	// Actor is who dismissed the review.
	Actor string
	// ReviewID is the review that was dismissed.
	ReviewID int64
	// WasState is the state the review had before it was dismissed, in
	// lower case (approved, changes_requested, commented), or "" when the
	// event does not say.
	WasState string
}

// PullRequest is what the gate reads about one pull request.
type PullRequest struct {
	Number int
	// Repo is the repository the pull request is in (owner/name), as read.
	Repo string
	// State is StateOpen, StateMerged or StateClosed (closed without
	// merging), as read. Empty means it was not read.
	State         string
	Draft         bool
	Author        string
	Base          string
	DefaultBranch string
	HeadSHA       string
	// HeadRef is the head branch's name, and HeadRepo the repository it is
	// in (owner/name; another one for a fork).
	HeadRef  string
	HeadRepo string
	// HeadRewrites is how many times the head was force-pushed, as the
	// timeline says: a head that left and came back shows only here.
	HeadRewrites int
	Body         string
	// Files are the paths the pull request changes (renames: both paths),
	// as listed at FilesAt, which must be HeadSHA.
	Files   []string
	FilesAt string
	// Changes are the same files with their sizes, one per changed file
	// (a rename once), as listed at FilesAt. The gate refuses to decide
	// when it holds fewer than ChangedFiles of them.
	Changes []FileChange
	Reviews []Review
	// BaseChanges is how many times the base was changed, as the timeline
	// says, and OldApprovals how many approvals were made before the last
	// of them (they are on no commit: see Review.CommitID).
	BaseChanges, OldApprovals int
	// BaseChangedAt is when the base was last changed.
	BaseChangedAt time.Time
	Requests      []ReviewRequest
	Dismissals    []Dismissal
	// Talk is the reviews and comments in the timeline, in order: what
	// cage review reads to tell how the review is going. The
	// gate does not decide on it.
	Talk []Talk
	// ChangedFiles is GitHub's count of changed files: Files must hold at
	// least that many (the files API stops at 3000).
	ChangedFiles int
	// CIOK is whether the required CI check (ci-ok) passed on HeadSHA.
	CIOK bool
	// OldCI is, when CI did not pass, why a CI check that is on HeadSHA does
	// not count, if there is one: its run is not known to be of the merge
	// into Base.
	OldCI string
	// Merged reports whether pull request n is merged, for Depends-On.
	Merged func(n int) (bool, error)
	// Task is the cage task whose branch the pull request is from, as the
	// state store says; nil for a pull request that is not a task's.
	Task *TaskState
	// PlusOnes are the ids of the +1 reactions on the body, by login
	// (lower case).
	PlusOnes map[string][]int64
	// PlusOne: one of the user's +1s stands for HeadSHA, as the gate's
	// records say, which were looked at when PlusOneLooked (Runner).
	PlusOne, PlusOneLooked bool
}

// TaskState is what the gate reads of a cage task.
type TaskState struct {
	// Started: the task is running or pr_open, the states in which its
	// pull request may be passed.
	Started bool
	// ReadyHead is the head the developer last ended as ready on.
	ReadyHead string
}

// FileChange is one changed file of a pull request, as GitHub lists it.
type FileChange struct {
	Path string
	// Previous is the old path of a rename, else empty.
	Previous string
	// Status is GitHub's: added, removed, modified, renamed, and so on.
	Status string
	// Additions and Deletions are GitHub's line counts for the file
	// (0 and 0 for a rename with no change).
	Additions, Deletions int
}

// States of a pull request.
const (
	StateOpen   = "open"
	StateMerged = "merged"
	StateClosed = "closed"
)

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
	// PlusOne: the user's +1 stood for their approval of the head, and
	// IgnoredStops are the stops it lifted for this pull request.
	PlusOne      bool
	IgnoredStops []Stop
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
	who  Who
	q    *policy.Query
	mode string
	ci   string
}

// Option changes how the gate decides.
type Option func(*Gate)

// User review modes (cage.yaml's gate.user_review).
const (
	// UserReviewAll is the default: key places, the reviewer's request and
	// tagpr's release pull request need the user's approval.
	UserReviewAll = "all"
	// UserReviewGuards asks the user only for a change to ghmint's policies
	// and the CI workflow (and the project's own key places), and for
	// tagpr's release pull request.
	UserReviewGuards = "guards"
	// DefaultCIWorkflow is the CI workflow when gate.ci_workflow names none:
	// the one whose job the CI check must be, the one the guards mode
	// guards, and whose runs dispatch waits for.
	DefaultCIWorkflow = ".github/workflows/ci.yml"
)

// ValidateUserReview checks gate.user_review and gate.ci_workflow.
func ValidateUserReview(mode, ciWorkflow string) error {
	switch mode {
	case "", UserReviewAll, UserReviewGuards:
	default:
		return fmt.Errorf("user_review %q must be %q or %q", mode, UserReviewAll, UserReviewGuards)
	}
	// The value is a glob matched against the paths GitHub lists: a form
	// that never matches one would switch the guard off.
	if ciWorkflow != path.Clean(ciWorkflow) && ciWorkflow != "" || strings.HasPrefix(ciWorkflow, "/") || strings.HasPrefix(ciWorkflow, "../") || strings.Contains(ciWorkflow, `\`) || strings.TrimSpace(ciWorkflow) != ciWorkflow {
		return fmt.Errorf("ci_workflow %q must be a clean path in the repository (no leading / or ./, no trailing /, no ..)", ciWorkflow)
	}
	return nil
}

// CIWorkflowGlob compiles a ci_workflow (empty means DefaultCIWorkflow) as
// gate.rego matches it, glob.match with "/" as the delimiter, for the reads
// outside the gate that look for the CI workflow's runs.
func CIWorkflowGlob(ciWorkflow string) (*glob.Pattern, error) {
	if ciWorkflow == "" {
		ciWorkflow = DefaultCIWorkflow
	}
	g, err := glob.Compile(ciWorkflow, '/')
	if err != nil {
		return nil, fmt.Errorf("ci_workflow %q: %w", ciWorkflow, err)
	}
	return g, nil
}

// WithUserReview sets the user review mode and, for the guards mode, the
// CI workflow it guards (a glob; empty means DefaultCIWorkflow).
func WithUserReview(mode, ciWorkflow string) Option {
	return func(g *Gate) {
		g.mode, g.ci = mode, ciWorkflow
	}
}

// New prepares the gate. project is the project's policy (package
// cage.project), or nil for none.
func New(ctx context.Context, who Who, project *policy.Module, opts ...Option) (*Gate, error) {
	if who.User == "" || who.Reviewer == "" {
		return nil, errors.New("gate: the user and the reviewer App must be named")
	}
	modules := []policy.Module{{Name: builtinName, Source: builtin}}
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
	g := &Gate{who: who, mode: UserReviewAll, ci: DefaultCIWorkflow}
	for _, o := range opts {
		o(g)
	}
	if err := ValidateUserReview(g.mode, ""); err != nil {
		return nil, fmt.Errorf("gate: %w", err)
	}
	if g.mode == "" {
		g.mode = UserReviewAll
	}
	if g.ci == "" {
		g.ci = DefaultCIWorkflow
	}
	q, err := policy.Prepare(ctx, "data.cage.gate.decision", modules...)
	if err != nil {
		return nil, fmt.Errorf("gate: %w", err)
	}
	// Patterns are checked only when they are matched: match each once now,
	// so that a bad one fails here and not in every decision.
	if _, err := q.Eval(ctx, input{Files: []string{"x"}, Changes: []change{{Path: "x"}}, UnmergedDependencies: []int{}, UnreadableDependencies: []string{}, Stops: []stop{}, UserReview: g.mode, CIWorkflow: g.ci}); err != nil {
		return nil, fmt.Errorf("gate: a trial decision failed (the project's policy, its key_paths or key_paths_existing patterns?): %w", err)
	}
	g.q = q
	return g, nil
}

// input is what gate.rego reads.
type input struct {
	Draft                  bool     `json:"draft"`
	Base                   string   `json:"base"`
	BaseIsDefault          bool     `json:"base_is_default"`
	CIOK                   bool     `json:"ci_ok"`
	ReviewerApproved       bool     `json:"reviewer_approved"`
	UserApproved           bool     `json:"user_approved"`
	UserRequestedChanges   bool     `json:"user_requested_changes"`
	ReviewerRequestedUser  bool     `json:"reviewer_requested_user"`
	CageTask               bool     `json:"cage_task"`
	TaskStarted            bool     `json:"task_started"`
	TaskReady              bool     `json:"task_ready"`
	AuthorIsUser           bool     `json:"author_is_user"`
	UserPlusOne            bool     `json:"user_plus_one"`
	UserPlusOneUnbound     bool     `json:"user_plus_one_unbound"`
	Release                bool     `json:"release"`
	Outside                bool     `json:"outside"`
	Files                  []string `json:"files"`
	Changes                []change `json:"changes"`
	UnmergedDependencies   []int    `json:"unmerged_dependencies"`
	UnreadableDependencies []string `json:"unreadable_dependencies"`
	Stops                  []stop   `json:"stops"`
	UserReview             string   `json:"user_review"`
	CIWorkflow             string   `json:"ci_workflow"`
}

// change is one element of input.changes.
type change struct {
	Path         string `json:"path"`
	PreviousPath string `json:"previous_path"`
	Status       string `json:"status"`
	Additions    int    `json:"additions"`
	Deletions    int    `json:"deletions"`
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
	if len(pr.Files) < pr.ChangedFiles {
		// Some changed files are missing: a key place could be among them.
		return Decision{}, fmt.Errorf("gate: %d changed files were listed of %d", len(pr.Files), pr.ChangedFiles)
	}
	if len(pr.Changes) < pr.ChangedFiles {
		// The size of the change would be too small.
		return Decision{}, fmt.Errorf("gate: %d changed files were listed with their sizes of %d", len(pr.Changes), pr.ChangedFiles)
	}
	if pr.FilesAt != pr.HeadSHA {
		// Approvals and CI are of HeadSHA: the files must be too.
		return Decision{}, fmt.Errorf("gate: the files were listed at %q, not at the head commit %q", pr.FilesAt, pr.HeadSHA)
	}
	in := input{
		Draft:                  pr.Draft,
		Base:                   pr.Base,
		BaseIsDefault:          pr.Base != "" && pr.Base == pr.DefaultBranch,
		CIOK:                   pr.CIOK,
		ReviewerApproved:       ApprovedOn(pr.Reviews, g.who.Reviewer, pr.HeadSHA),
		UserApproved:           ApprovedOn(pr.Reviews, g.who.User, pr.HeadSHA),
		UserRequestedChanges:   UserHolds(pr.Reviews, pr.Dismissals, g.who.User),
		ReviewerRequestedUser:  Requested(pr.Requests, g.who.Reviewer, g.who.User),
		CageTask:               pr.Task != nil,
		TaskStarted:            pr.Task != nil && pr.Task.Started,
		TaskReady:              pr.Task != nil && pr.Task.ReadyHead == pr.HeadSHA,
		AuthorIsUser:           strings.EqualFold(pr.Author, g.who.User),
		UserPlusOne:            pr.PlusOne,
		UserPlusOneUnbound:     pr.PlusOneLooked && !pr.PlusOne && len(pr.PlusOnes[strings.ToLower(g.who.User)]) > 0,
		Release:                IsRelease(pr),
		Outside:                IsOutside(pr),
		Files:                  append([]string{}, pr.Files...),
		Changes:                []change{},
		UnmergedDependencies:   []int{},
		UnreadableDependencies: []string{},
		Stops:                  []stop{},
		UserReview:             g.mode,
		CIWorkflow:             g.ci,
	}
	for _, c := range pr.Changes {
		in.Changes = append(in.Changes, change{c.Path, c.Previous, c.Status, c.Additions, c.Deletions})
	}
	for _, st := range stops {
		in.Stops = append(in.Stops, stop(st))
	}
	deps, unreadable := DependsOn(pr.Body)
	in.UnreadableDependencies = append(in.UnreadableDependencies, unreadable...)
	for _, n := range deps {
		if n == pr.Number {
			continue // itself: it would wait for ever
		}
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
	d, err := toDecision(v)
	if err != nil {
		return Decision{}, err
	}
	if pr.PlusOne {
		d.PlusOne, d.IgnoredStops = true, append([]Stop(nil), stops...)
	}
	if !d.Pass && pr.OldApprovals > 0 {
		// Else the check would say that an approval is missing beside
		// one that GitHub shows on the head.
		d.Missing = append(d.Missing, fmt.Sprintf("the base was changed to %s after an approval: an approval made before the change is of another diff and does not count", pr.Base))
	}
	if !d.Pass && pr.OldCI != "" {
		// Else the check would say that CI has not passed beside a CI
		// check that GitHub shows as passed.
		d.Missing = append(d.Missing, pr.OldCI)
	}
	return d, nil
}

// WaitsForUser reports whether pr's head, decided d, waits for the user:
// the user's approval is needed and not given (by a review of the head or
// a +1 that stands for it), and the rest is done that the user would
// review after: the pull request is ready (not a draft, and a cage task's
// developer ended as ready on the head), CI passed on the head, and the
// reviewer approved it (tagpr's release pull request is not reviewed by the
// reviewer). A pull request that waits for the developer or the reviewer
// does not, so that the user is not asked about a head that will move.
func (g *Gate) WaitsForUser(pr PullRequest, d Decision) bool {
	// The +1 does not stand for the approval of tagpr's release pull request.
	if d.Pass || !d.NeedsUser || pr.Draft || !pr.CIOK || pr.HeadSHA == "" || pr.PlusOne && !IsRelease(pr) {
		return false
	}
	if pr.Task != nil && (!pr.Task.Started || pr.Task.ReadyHead != pr.HeadSHA) {
		return false
	}
	if ApprovedOn(pr.Reviews, g.who.User, pr.HeadSHA) {
		return false
	}
	return IsRelease(pr) || ApprovedOn(pr.Reviews, g.who.Reviewer, pr.HeadSHA)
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

// releaseBranch begins the name of tagpr's release branch (tagpr-from-v1.2.3).
const releaseBranch = "tagpr-from-"

// IsRelease reports whether pr is tagpr's release pull request: its head
// is a tagpr-from-* branch of the repository itself (a fork's is not),
// whoever opened it. The reviewer does not review it, and the gate passes
// it on CI and the user's GitHub approval of its head, whatever it changes
// (the user's +1 does not stand for that approval).
func IsRelease(pr PullRequest) bool {
	return strings.HasPrefix(pr.HeadRef, releaseBranch) && pr.Repo != "" && strings.EqualFold(pr.HeadRepo, pr.Repo)
}

// IsOutside reports whether pr comes from another repository than the one
// it goes into (a fork's, or one whose repository is gone): anyone may
// open such a pull request. The gate asks the user for it whatever it
// changes, and the reviewer is not started on it before the user approved
// its head (review.Watcher), since a review runs what the head holds.
func IsOutside(pr PullRequest) bool {
	return !strings.EqualFold(pr.HeadRepo, pr.Repo)
}

// Standing returns the state of login's standing review: its last review
// that is not only a comment (APPROVED, CHANGES_REQUESTED, DISMISSED), or ""
// for none.
func Standing(reviews []Review, login string) string {
	st, _ := standing(reviews, login)
	return st
}

func standing(reviews []Review, login string) (string, string) {
	state, commit := "", ""
	for _, r := range reviews {
		if strings.EqualFold(r.Login, login) && r.State != "COMMENTED" {
			state, commit = r.State, r.CommitID
		}
	}
	return state, commit
}

// ApprovedOn reports whether login's standing review approves commit head.
// A later push makes an approval of an older commit count for nothing.
func ApprovedOn(reviews []Review, login, head string) bool {
	state, commit := standing(reviews, login)
	return state == "APPROVED" && commit == head
}

// UserHolds reports whether login's change request stands. A review that
// was dismissed by login is no hold. One dismissed by someone else is a hold
// unless the dismissal's event says it was an approval or a comment (a push
// makes the ruleset dismiss a stale Approve, which is no objection). When
// the event does not say, or says changes_requested, it stands: an agent
// with write access can dismiss reviews, and must not lift the user's
// objection.
func UserHolds(reviews []Review, dismissals []Dismissal, login string) bool {
	state := ""
	for _, r := range reviews {
		if !strings.EqualFold(r.Login, login) {
			continue
		}
		switch r.State {
		case "COMMENTED":
			continue
		case "DISMISSED":
			switch {
			case dismissedBy(dismissals, r.ID, login):
				state = "DISMISSED"
			case wasNoObjection(dismissals, r.ID):
				state = "DISMISSED"
			default:
				// GitHub keeps no state but DISMISSED: what was dismissed
				// may have been a change request, so it stands.
				state = "CHANGES_REQUESTED"
			}
		default:
			state = r.State
		}
	}
	return state == "CHANGES_REQUESTED"
}

// wasNoObjection reports whether a dismissal event of review id says the
// review was an approval or a comment.
func wasNoObjection(dismissals []Dismissal, id int64) bool {
	return id != 0 && slices.ContainsFunc(dismissals, func(d Dismissal) bool {
		return d.ReviewID == id && (strings.EqualFold(d.WasState, "approved") || strings.EqualFold(d.WasState, "commented"))
	})
}

func dismissedBy(dismissals []Dismissal, id int64, login string) bool {
	return id != 0 && slices.ContainsFunc(dismissals, func(d Dismissal) bool {
		return d.ReviewID == id && strings.EqualFold(d.Actor, login)
	})
}

// Requested reports whether actor asked requested for a review at any time
// in the pull request (the request leaves the list of requested reviewers
// once answered, but stays in the timeline).
func Requested(requests []ReviewRequest, actor, requested string) bool {
	return slices.ContainsFunc(requests, func(r ReviewRequest) bool {
		return strings.EqualFold(r.Actor, actor) && strings.EqualFold(r.Requested, requested)
	})
}

var (
	// Markup that may come before a line's words: quotes, list items
	// (numbered too), a heading's marks, bold, inline code.
	lineMarkup = regexp.MustCompile("^(?:\\s|>|[-*+]\\s|#{1,6}\\s|[0-9]+[.)]\\s|\\*\\*|__|`)+")
	// A line that means to name dependencies, however it is spelled: the
	// word (with any dash, or none), then a colon (a full-width one too),
	// an equals sign or a #, or a dash before a #. Prose that only
	// mentions Depends-On is not one.
	dependsOnWord = regexp.MustCompile("(?i)^depends[\\s_\\p{Pd}]*on(?:\\*\\*|__|`)*\\s*(?:[:#=\uff1a]|\\p{Pd}\\s*#)")
	// The one form that is read.
	dependsOnLine = regexp.MustCompile("(?i)^depends-on(?:\\*\\*|__)?:(?:\\*\\*|__)?\\s*(.*?)[\\s`*_]*$")
	dependsOnRef  = regexp.MustCompile(`^#([1-9][0-9]{0,8})$`)
)

// DependsOn returns the pull requests a body names in Depends-On lines
// (Depends-On: #5, or a list: #5, #6), and the Depends-On lines it cannot
// read: those must not be skipped in silence, or the gate would not wait.
func DependsOn(body string) (deps []int, unreadable []string) {
	for _, line := range strings.Split(body, "\n") {
		text := lineMarkup.ReplaceAllString(strings.TrimRight(line, "\r"), "")
		if !dependsOnWord.MatchString(text) {
			continue
		}
		m := dependsOnLine.FindStringSubmatch(text)
		if m == nil {
			unreadable = append(unreadable, strings.TrimSpace(line))
			continue
		}
		refs := strings.FieldsFunc(m[1], func(r rune) bool { return r == ',' || r == ' ' || r == '\t' })
		var got []int
		ok := len(refs) > 0
		for _, ref := range refs {
			rm := dependsOnRef.FindStringSubmatch(ref)
			if rm == nil {
				ok = false
				break
			}
			n, _ := strconv.Atoi(rm[1])
			got = append(got, n)
		}
		if !ok {
			unreadable = append(unreadable, strings.TrimSpace(line))
			continue
		}
		for _, n := range got {
			if !slices.Contains(deps, n) {
				deps = append(deps, n)
			}
		}
	}
	return deps, unreadable
}
