package cli

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/yagihash/cage/internal/agent"
	"github.com/yagihash/cage/internal/gate"
	"github.com/yagihash/cage/internal/notice"
)

// userReviews writes the user_review notices of cage gate and cage review:
// a pull request's head that waits for the user, once per head (tagpr's
// release pull request once for all its heads until the user answers: see gate). The once is
// kept in the notices file (notice.WriteOnce, by the key of the pull
// request and its head), so that a restart, or the other of the two
// writers, does not write it again; done spares the file's read at every
// round of the same process.
type userReviews struct {
	path string
	// repo is the project's task repository: a branch of it names a task.
	repo string
	// user is the user's login, whose reviews the gate reads.
	user string
	now  func() time.Time
	log  *slog.Logger

	mu   sync.Mutex
	done map[string]bool
}

func newUserReviews(ac agent.Config, user string, log *slog.Logger) *userReviews {
	return &userReviews{user: user, path: filepath.Join(ac.StateDir(), notice.File), repo: ac.Tasks.Repository, now: time.Now, log: log, done: map[string]bool{}}
}

// What a user_review notice asks of the user, in its key: a head is told
// once for each. The gate's wait and cage review's ask again both ask for
// the user's approval of the head, so they are told once between them; a
// hand-over asks for the user's word, after which the reviewer may approve
// the same head and the gate then wait for the user's approval: told anew.
const (
	askApproval = "approval"
	askHandOver = "hand-over"
)

// notify writes that pull request n of repo, at head (on branch of
// headRepo), waits for the user (ask, one of the above), and why. A notice
// that cannot be written is said in the log and tried again at the next
// call.
func (u *userReviews) notify(repo, headRepo, branch string, n int, head, ask, why string) {
	u.notifyOnce(repo, headRepo, branch, n, head, head, ask, why)
}

// notifyOnce is notify, told once for once, which stands for the head or
// for what is told of whatever the head is.
func (u *userReviews) notifyOnce(repo, headRepo, branch string, n int, head, once, ask, why string) {
	key := fmt.Sprintf("%s %s", notice.UserReview, ask) + notice.HeadKey(repo, n, once)
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.done[key] {
		return
	}
	text := fmt.Sprintf("https://github.com/%s/pull/%d (head %s): %s", repo, n, shortSHA(head), why)
	wrote, err := notice.WriteOnce(u.path, u.now, notice.Notice{Task: u.task(repo, headRepo, branch, n), Kind: notice.UserReview, Text: text, Key: key})
	if err != nil {
		u.log.Warn("cannot write the notice to its file", "path", u.path, "err", err)
		return
	}
	u.done[key] = true
	if wrote {
		u.log.Info("told the operator that a pull request waits for the user", "pr", fmt.Sprintf("%s#%d", repo, n), "head", shortSHA(head))
	}
}

// task names the notice's task: the cage task of the pull request's
// branch, when it is one of the project's own repository, else the pull
// request (owner/repo#n).
func (u *userReviews) task(repo, headRepo, branch string, n int) string {
	if name, ok := agent.TaskOfBranch(branch); ok && strings.EqualFold(repo, u.repo) && strings.EqualFold(headRepo, repo) {
		return name
	}
	return fmt.Sprintf("%s#%d", repo, n)
}

// sinceAnswer is once of a pull request that is told of once for all its
// heads until the user answers it, and then once more: a head that moves
// after the user approved it takes the approval away.
func (u *userReviews) sinceAnswer(pr gate.PullRequest) string {
	last := int64(0)
	for _, r := range pr.Reviews {
		if strings.EqualFold(r.Login, u.user) && r.State != "COMMENTED" {
			last = max(last, r.ID)
		}
	}
	return fmt.Sprintf("any-after-%d", last)
}

// gate is the gate's Notify: the user's approval is needed, and why. Each
// merge into main moves the head of tagpr's release pull request, and it
// waits for the user at every one of them: that it waits is told once, and
// again only after the user reviewed it (sinceAnswer).
func (u *userReviews) gate(_ context.Context, repo string, pr gate.PullRequest, d gate.Decision) {
	why := "the gate waits for the user's approval of the head"
	if len(d.Missing) > 0 {
		why += "; waiting for: " + strings.Join(d.Missing, "; ")
	}
	if len(d.KeyFiles) > 0 {
		why += "; changed files that need the user's approval: " + strings.Join(d.KeyFiles, ", ")
	}
	once := pr.HeadSHA
	if gate.IsRelease(pr) {
		once = u.sinceAnswer(pr)
		why += "; this is the release pull request: it is told once until the user reviews it, not again each time its head moves"
	}
	u.notifyOnce(repo, pr.HeadRepo, pr.HeadRef, pr.Number, pr.HeadSHA, once, askApproval, why)
}

// released is the gate's Released: the release pull request merged, told
// once. cage does not watch what the merge starts. The title is left out: it
// is text from GitHub, and the operator acts on what a notice says.
func (u *userReviews) released(_ context.Context, repo string, n int) error {
	pr := fmt.Sprintf("%s#%d", repo, n)
	wrote, err := notice.WriteOnce(u.path, u.now, notice.Notice{
		Task: pr, Kind: notice.ReleaseMerged,
		Text: fmt.Sprintf("https://github.com/%s/pull/%d: the release pull request merged; cage does not see whether the release is published", repo, n),
		Key:  fmt.Sprintf("%s %s", notice.ReleaseMerged, strings.ToLower(pr)),
	})
	if err != nil {
		return fmt.Errorf("write the notice of the release: %w", err)
	}
	if wrote {
		u.log.Info("told the operator that the release pull request merged", "pr", pr)
	}
	return nil
}

func shortSHA(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}
