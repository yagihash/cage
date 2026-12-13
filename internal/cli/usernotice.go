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
// a pull request's head that waits for the user, once per head. The once is
// kept in the notices file (notice.WriteOnce, by the key of the pull
// request and its head), so that a restart, or the other of the two
// writers, does not write it again; done spares the file's read at every
// round of the same process.
type userReviews struct {
	path string
	// repo is the project's task repository: a branch of it names a task.
	repo string
	now  func() time.Time
	log  *slog.Logger

	mu   sync.Mutex
	done map[string]bool
}

func newUserReviews(ac agent.Config, log *slog.Logger) *userReviews {
	return &userReviews{path: filepath.Join(ac.StateDir(), notice.File), repo: ac.Tasks.Repository, now: time.Now, log: log, done: map[string]bool{}}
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
	key := fmt.Sprintf("%s %s %s#%d@%s", notice.UserReview, ask, strings.ToLower(repo), n, head)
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

// gate is the gate's Notify: the user's approval is needed, and why.
func (u *userReviews) gate(_ context.Context, repo string, pr gate.PullRequest, d gate.Decision) {
	why := "the gate waits for the user's approval of the head"
	if len(d.Missing) > 0 {
		why += "; waiting for: " + strings.Join(d.Missing, "; ")
	}
	if len(d.KeyFiles) > 0 {
		why += "; changed files that need the user's approval: " + strings.Join(d.KeyFiles, ", ")
	}
	u.notify(repo, pr.HeadRepo, pr.HeadRef, pr.Number, pr.HeadSHA, askApproval, why)
}

func shortSHA(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}
