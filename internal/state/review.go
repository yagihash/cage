package state

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// The review queue (ADR-062): one row per life of a pull
// request that cage review reviews, apart from the tasks. A row has no
// number in the tasks' sequence, no place in the order, no dependencies and
// no task state: it is open while its pull request is, and ends merged or
// closed.

// ReviewState is the state of a review row: its pull request's.
type ReviewState string

const (
	ReviewOpen   ReviewState = "open"
	ReviewMerged ReviewState = "merged"
	ReviewClosed ReviewState = "closed"
)

// PullReview is one row of the review queue.
type PullReview struct {
	// Name names the row's worktree, generated files and lock, as a task's
	// name does a task's: review-NNNNN, or the name of the review task it
	// was before the queue (ADR-062).
	Name   string      `json:"name"`
	Repo   string      `json:"repo"`
	Number int         `json:"number"`
	State  ReviewState `json:"state"`
	// GaveUpHead is the head cage review gave up on (ADR-059), or "".
	GaveUpHead string    `json:"gave_up_head,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// String is the row's pull request, as owner/name#n.
func (v PullReview) String() string { return fmt.Sprintf("%s#%d", v.Repo, v.Number) }

var (
	// ErrNoReview means there is no such review row, or it is not open.
	ErrNoReview = errors.New("no such review")
	// ErrReviewOpen means the pull request has an open row already.
	ErrReviewOpen = errors.New("the pull request has an open review already")
)

var reviewRepoPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9._-]+$`)

// ReviewName is the name of the review row with id.
func ReviewName(id int64) string { return fmt.Sprintf("review-%05d", id) }

// Reviews is the review queue of a store.
type Reviews struct{ s *Store }

// Reviews returns the store's review queue.
func (s *Store) Reviews() Reviews { return Reviews{s} }

const reviewColumns = "SELECT name, repo, number, state, gave_up_head, created_at, updated_at FROM reviews "

func scanReview(r scanner) (PullReview, error) {
	var v PullReview
	var created, updated string
	if err := r.Scan(&v.Name, &v.Repo, &v.Number, &v.State, &v.GaveUpHead, &created, &updated); err != nil {
		return v, err
	}
	var err error
	if v.CreatedAt, err = time.Parse(time.RFC3339, created); err != nil {
		return v, err
	}
	v.UpdatedAt, err = time.Parse(time.RFC3339, updated)
	return v, err
}

// Add adds an open row for pull request n of repo, and names it by its id.
// A pull request has one open row at most.
func (q Reviews) Add(ctx context.Context, repo string, n int) (PullReview, error) {
	if !reviewRepoPattern.MatchString(repo) || n <= 0 {
		return PullReview{}, fmt.Errorf("%s#%d is not a pull request", repo, n)
	}
	var name string
	err := q.s.tx(ctx, func(tx *sql.Tx) error {
		if _, ok, err := reviewOf(ctx, tx, repo, n); err != nil || ok {
			if err == nil {
				err = fmt.Errorf("%s#%d: %w", repo, n, ErrReviewOpen)
			}
			return err
		}
		var id int64
		if err := tx.QueryRowContext(ctx, "SELECT COALESCE(MAX(seq), 0) + 1 FROM sqlite_sequence WHERE name = 'reviews'").Scan(&id); err != nil {
			return err
		}
		name = ReviewName(id)
		now := stamp(time.Now())
		_, err := tx.ExecContext(ctx, "INSERT INTO reviews (id, name, repo, number, state, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?)",
			id, name, repo, n, ReviewOpen, now, now)
		return err
	})
	if err != nil {
		return PullReview{}, err
	}
	return q.Get(ctx, name)
}

// Get returns the row name, open or ended.
func (q Reviews) Get(ctx context.Context, name string) (PullReview, error) {
	v, err := scanReview(q.s.db.QueryRowContext(ctx, reviewColumns+"WHERE name = ?", name))
	if errors.Is(err, sql.ErrNoRows) {
		return v, fmt.Errorf("%s: %w", name, ErrNoReview)
	}
	return v, err
}

// Of returns the open row of pull request n of repo, and false if there is
// none. The repository's name is matched without case, as GitHub matches
// it.
func (q Reviews) Of(ctx context.Context, repo string, n int) (PullReview, bool, error) {
	return reviewOf(ctx, q.s.db, repo, n)
}

// reviewOf is Of in db or a transaction. The state is written out, so that
// the index of the open rows serves it.
func reviewOf(ctx context.Context, db queryer, repo string, n int) (PullReview, bool, error) {
	v, err := scanReview(db.QueryRowContext(ctx, reviewColumns+"WHERE repo = ? COLLATE NOCASE AND number = ? AND state = 'open'", repo, n))
	if errors.Is(err, sql.ErrNoRows) {
		return PullReview{}, false, nil
	}
	return v, err == nil, err
}

// List returns the rows, only the open ones if open, oldest first.
func (q Reviews) List(ctx context.Context, open bool) ([]PullReview, error) {
	query, args := reviewColumns, []any{}
	if open {
		query += "WHERE state = 'open' "
	}
	rows, err := q.s.db.QueryContext(ctx, query+"ORDER BY id", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PullReview
	for rows.Next() {
		v, err := scanReview(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// End ends the open row name as merged or closed: its pull request ended.
func (q Reviews) End(ctx context.Context, name string, to ReviewState) error {
	if to != ReviewMerged && to != ReviewClosed {
		return fmt.Errorf("a review ends as %s or %s, not %s", ReviewMerged, ReviewClosed, to)
	}
	return q.update(ctx, name, "state = ?", to)
}

// Abandon removes the open row name whose worktree could not be made: it
// has no work, so it is not kept.
func (q Reviews) Abandon(ctx context.Context, name string) error {
	r, err := q.s.db.ExecContext(ctx, "DELETE FROM reviews WHERE name = ? AND state = ?", name, ReviewOpen)
	if err != nil {
		return err
	}
	return oneRow(r, name)
}

// SetGaveUp keeps head as the head cage review gave up on, for the open
// row name (ADR-059).
func (q Reviews) SetGaveUp(ctx context.Context, name, head string) error {
	if head == "" {
		return errors.New("no head")
	}
	return q.update(ctx, name, "gave_up_head = ?", head)
}

// ForgetGaveUp forgets that cage review gave up on head, for the open row
// name: the reviewer may be started on it again. It is ErrNotGivenUp if
// the row does not keep head, and ErrNoReview if there is no open row name.
func (q Reviews) ForgetGaveUp(ctx context.Context, name, head string) error {
	return q.s.tx(ctx, func(tx *sql.Tx) error {
		var kept string
		err := tx.QueryRowContext(ctx, "SELECT gave_up_head FROM reviews WHERE name = ? AND state = 'open'", name).Scan(&kept)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return fmt.Errorf("%s: %w", name, ErrNoReview)
		case err != nil:
			return err
		case kept == "" || kept != head:
			return fmt.Errorf("%s: %w", name, ErrNotGivenUp)
		}
		_, err = tx.ExecContext(ctx, "UPDATE reviews SET gave_up_head = '', updated_at = ? WHERE name = ?", stamp(time.Now()), name)
		return err
	})
}

// Retry forgets the give-up of the open row of pull request n of repo
// (cage review retry), and returns the head it held.
func (q Reviews) Retry(ctx context.Context, repo string, n int) (string, error) {
	var head string
	err := q.s.tx(ctx, func(tx *sql.Tx) error {
		v, ok, err := reviewOf(ctx, tx, repo, n)
		switch {
		case err != nil:
			return err
		case !ok:
			return fmt.Errorf("%s#%d: %w", repo, n, ErrNoReview)
		case v.GaveUpHead == "":
			return fmt.Errorf("%s#%d: %w", repo, n, ErrNotGivenUp)
		}
		head = v.GaveUpHead
		_, err = tx.ExecContext(ctx, "UPDATE reviews SET gave_up_head = '', updated_at = ? WHERE name = ?", stamp(time.Now()), v.Name)
		return err
	})
	return head, err
}

// update sets a column of the open row name.
func (q Reviews) update(ctx context.Context, name, set string, arg any) error {
	r, err := q.s.db.ExecContext(ctx, "UPDATE reviews SET "+set+", updated_at = ? WHERE name = ? AND state = ?", arg, stamp(time.Now()), name, ReviewOpen)
	if err != nil {
		return err
	}
	return oneRow(r, name)
}

// oneRow is an error unless r changed a row: name is not an open review.
func oneRow(r sql.Result, name string) error {
	n, err := r.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("%s: %w", name, ErrNoReview)
	}
	return nil
}

// moveReviewTasks is form 14 (ADR-062): each review task
// becomes a row of the review queue, with its name, so that its worktree,
// generated files and lock stay its own, and leaves the tasks. One never
// started (cancelled) is dropped. One that has not ended is open, unless
// its pull request has a newer one (then it is closed: a pull request has
// one open row). The tasks' numbers stay as they are.
func moveReviewTasks(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, "SELECT name, title, state, gave_up_head, created_at, updated_at FROM tasks WHERE kind = 'review' ORDER BY number DESC")
	if err != nil {
		return err
	}
	type old struct{ name, title, state, gaveUp, created, updated string }
	var olds []old
	for rows.Next() {
		var o old
		if err := rows.Scan(&o.name, &o.title, &o.state, &o.gaveUp, &o.created, &o.updated); err != nil {
			rows.Close()
			return err
		}
		olds = append(olds, o)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	open := map[string]bool{}
	for _, o := range olds {
		pull, ok := strings.CutPrefix(o.title, reviewTitlePrefix)
		repo, num, cut := strings.Cut(pull, "#")
		n, nerr := strconv.Atoi(num)
		if !ok || !cut || nerr != nil || n <= 0 || !reviewRepoPattern.MatchString(repo) {
			// Not a pull request's: nothing reviews it. Its files, if any,
			// are left for cage agent clean --task.
			continue
		}
		var st ReviewState
		switch State(o.state) {
		case Cancelled:
			continue
		case Merged:
			st = ReviewMerged
		case Closed:
			st = ReviewClosed
		default:
			st = ReviewOpen
			// The pull request as the index of the open rows tells them
			// apart.
			if key := fmt.Sprintf("%s#%d", strings.ToLower(repo), n); open[key] {
				st = ReviewClosed
			} else {
				open[key] = true
			}
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO reviews (name, repo, number, state, gave_up_head, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?)",
			o.name, repo, n, st, o.gaveUp, o.created, o.updated); err != nil {
			return err
		}
	}
	for _, q := range []string{
		"DELETE FROM wakes WHERE task IN (SELECT name FROM tasks WHERE kind = 'review')",
		"DELETE FROM task_deps WHERE task IN (SELECT name FROM tasks WHERE kind = 'review') OR dep IN (SELECT name FROM tasks WHERE kind = 'review')",
		"DELETE FROM tasks WHERE kind = 'review'",
	} {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	return nil
}
