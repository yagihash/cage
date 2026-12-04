package state

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// OpenForGate opens the store for the gate, which writes its own tables
// only (ADR-066). It never makes the store, moves
// it nor upgrades its form: a store that is missing, still at the old
// name, or not of this cage's form is refused, and the gate then passes
// nothing.
func OpenForGate(stateDir string) (*Store, error) {
	path := filepath.Join(stateDir, DBFile)
	if ok, err := exists(path); err != nil {
		return nil, err
	} else if !ok {
		if ok, _ := exists(filepath.Join(stateDir, oldDBFile)); ok {
			return nil, fmt.Errorf("state store %s is still at its old name; cage up moves it", filepath.Join(stateDir, oldDBFile))
		}
		return nil, fmt.Errorf("state store %s: %w (the gate does not make it)", path, os.ErrNotExist)
	}
	db, err := sql.Open("sqlite", "file:"+escapeURLPath(path)+"?mode=rw&_txlock=immediate&_pragma=busy_timeout(15000)&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(1)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	var v int
	if err := db.QueryRow("PRAGMA user_version").Scan(&v); err != nil {
		db.Close()
		return nil, fmt.Errorf("state store %s: %w", path, err)
	}
	if v > schemaVersion {
		err := tooNew(context.Background(), db, v)
		db.Close()
		return nil, fmt.Errorf("state store %s: %w", path, err)
	}
	if v != schemaVersion {
		db.Close()
		return nil, fmt.Errorf("state store %s is of form %d; the gate reads form %d and does not upgrade it (any cage task command does)", path, v, schemaVersion)
	}
	return &Store{db: db}, nil
}

// gateTx is tx for the gate's writes: it refuses a store whose form
// changed since it was opened (a newer cage upgraded it), so that a gate
// left running never writes rows of its form into another.
func (s *Store) gateTx(ctx context.Context, f func(*sql.Tx) error) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		var v int
		if err := tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&v); err != nil {
			return err
		}
		if v != schemaVersion {
			return fmt.Errorf("the state store is now of form %d; this gate writes form %d: restart it with the cage that upgraded the store", v, schemaVersion)
		}
		return f(tx)
	})
}

// GateRound starts a round of the gate and returns its number: one more
// than the last, kept across restarts. The gate tells what came first by
// rounds, never by clocks (ADR-065).
func (s *Store) GateRound(ctx context.Context) (int64, error) {
	var n int64
	err := s.gateTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO gate_round (id, n) VALUES (1, 1)
			ON CONFLICT (id) DO UPDATE SET n = n + 1`); err != nil {
			return err
		}
		return tx.QueryRowContext(ctx, "SELECT n FROM gate_round WHERE id = 1").Scan(&n)
	})
	return n, err
}

// GateSee records what the gate read of pull request n of repo in round:
// its head, and the ids of the user's +1 reactions on its body. It reports
// whether one of those +1s stands for the head
// (ADR-065):
//
//   - A head is recorded with the round it was first seen in.
//   - A +1 is bound, when first seen, to the head then, if that head was
//     seen in an earlier round; else to none, for good: what the user saw
//     cannot be told.
//   - A +1 stands while the head it is bound to is the head. A new head
//     unbinds every +1: one never stands again, even if the head comes
//     back.
//
// The caller reads the head before the reactions, reads every reaction,
// and reads the head again after: a head that moved in between is not
// recorded (gate.GitHub.PullRequest does so). round is one GateRound gave.
func (s *Store) GateSee(ctx context.Context, repo string, n int, head string, plusOnes []int64, round int64) (bool, error) {
	if head == "" {
		return false, errors.New("no head")
	}
	repo = strings.ToLower(repo)
	stands := false
	err := s.gateTx(ctx, func(tx *sql.Tx) error {
		stands = false
		var last int64
		if err := tx.QueryRowContext(ctx, "SELECT n FROM gate_round WHERE id = 1").Scan(&last); err != nil {
			return fmt.Errorf("no round started: %w", err)
		}
		if round <= 0 || round > last {
			return fmt.Errorf("round %d was not started (the last is %d)", round, last)
		}
		var was string
		var since int64
		err := tx.QueryRowContext(ctx, "SELECT head, head_round FROM gate_pulls WHERE repo = ? AND number = ?", repo, n).Scan(&was, &since)
		switch {
		case errors.Is(err, sql.ErrNoRows) || (err == nil && was != head):
			since = round
			if _, err := tx.ExecContext(ctx, "UPDATE gate_plus_ones SET head = '' WHERE repo = ? AND number = ?", repo, n); err != nil {
				return err
			}
			// A new head forgets the decision on the one before: it is
			// never a decision on this head, even if the head comes back.
			if _, err := tx.ExecContext(ctx, `INSERT INTO gate_pulls (repo, number, head, head_round) VALUES (?, ?, ?, ?)
				ON CONFLICT (repo, number) DO UPDATE SET head = excluded.head, head_round = excluded.head_round,
					decided_head = '', decided_base = '', passed = 0, decided_round = 0`, repo, n, head, round); err != nil {
				return err
			}
		case err != nil:
			return err
		}
		for _, id := range plusOnes {
			bound := ""
			if since < round {
				bound = head
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO gate_plus_ones (repo, number, reaction, head) VALUES (?, ?, ?, ?)
				ON CONFLICT (repo, number, reaction) DO NOTHING`, repo, n, id, bound); err != nil {
				return err
			}
			var b string
			if err := tx.QueryRowContext(ctx, "SELECT head FROM gate_plus_ones WHERE repo = ? AND number = ? AND reaction = ?", repo, n, id).Scan(&b); err != nil {
				return err
			}
			if b == head {
				stands = true
			}
		}
		return nil
	})
	return stands, err
}

// GateDecided records the gate's decision on pull request n of repo in
// round: the head and the base it decided on, and whether it passed. The
// merger merges only a pull request whose decision in the gate's latest
// round passed its head and base as they are
// (ADR-20261204T130554Z-5e016af8): a check left passed while the base moved
// or a stop came up is not enough, nor a decision of a round in which the
// gate could not decide on it. A decision is made only on the head GateSee
// recorded in the same round.
func (s *Store) GateDecided(ctx context.Context, repo string, n int, head, base string, pass bool, round int64) error {
	if head == "" || (pass && base == "") {
		return errors.New("no head, or a pass with no base")
	}
	repo = strings.ToLower(repo)
	return s.gateTx(ctx, func(tx *sql.Tx) error {
		var last int64
		if err := tx.QueryRowContext(ctx, "SELECT n FROM gate_round WHERE id = 1").Scan(&last); err != nil {
			return fmt.Errorf("no round started: %w", err)
		}
		if round <= 0 || round > last {
			return fmt.Errorf("round %d was not started (the last is %d)", round, last)
		}
		res, err := tx.ExecContext(ctx, `UPDATE gate_pulls SET decided_head = ?, decided_base = ?, passed = ?, decided_round = ?
			WHERE repo = ? AND number = ? AND head = ?`, head, base, pass, round, repo, n, head)
		if err != nil {
			return err
		}
		if k, err := res.RowsAffected(); err != nil {
			return err
		} else if k == 0 {
			return fmt.Errorf("%s#%d: head %s was not seen", repo, n, head)
		}
		return nil
	})
}

// GateDecision is the gate's decision on a pull request in its latest
// round.
type GateDecision struct {
	Head, Base string
	Passed     bool
}

// GateLastDecision returns the gate's decision on pull request n of repo
// in its latest round; ok is false when it made none in that round. The
// latest round is the one the gate started last, so a pull request the gate
// has not yet come to in a round under way has none: the merger waits for
// it.
func (s *Store) GateLastDecision(ctx context.Context, repo string, n int) (d GateDecision, ok bool, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT p.decided_head, p.decided_base, p.passed FROM gate_pulls p, gate_round r
		WHERE p.repo = ? AND p.number = ? AND p.decided_head <> '' AND r.id = 1 AND p.decided_round = r.n`,
		strings.ToLower(repo), n).Scan(&d.Head, &d.Base, &d.Passed)
	if errors.Is(err, sql.ErrNoRows) {
		return GateDecision{}, false, nil
	}
	return d, err == nil, err
}

// GateForget removes the gate's records of the pull requests of repo that
// are not in open: closed or merged ones no longer need them.
func (s *Store) GateForget(ctx context.Context, repo string, open []int) error {
	repo = strings.ToLower(repo)
	return s.gateTx(ctx, func(tx *sql.Tx) error {
		keep := map[int]bool{}
		for _, n := range open {
			keep[n] = true
		}
		rows, err := tx.QueryContext(ctx, "SELECT number FROM gate_pulls WHERE repo = ?", repo)
		if err != nil {
			return err
		}
		var gone []int
		for rows.Next() {
			var n int
			if err := rows.Scan(&n); err != nil {
				rows.Close()
				return err
			}
			if !keep[n] {
				gone = append(gone, n)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, n := range gone {
			for _, q := range []string{"DELETE FROM gate_plus_ones WHERE repo = ? AND number = ?", "DELETE FROM gate_pulls WHERE repo = ? AND number = ?"} {
				if _, err := tx.ExecContext(ctx, q, repo, n); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// GateForgetRepos removes the gate's records of the repositories not in
// keep: ones the gate no longer watches.
func (s *Store) GateForgetRepos(ctx context.Context, keep []string) error {
	k := map[string]bool{}
	for _, r := range keep {
		k[strings.ToLower(r)] = true
	}
	return s.gateTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, "SELECT DISTINCT repo FROM gate_pulls UNION SELECT DISTINCT repo FROM gate_plus_ones")
		if err != nil {
			return err
		}
		var gone []string
		for rows.Next() {
			var r string
			if err := rows.Scan(&r); err != nil {
				rows.Close()
				return err
			}
			if !k[r] {
				gone = append(gone, r)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, r := range gone {
			for _, q := range []string{"DELETE FROM gate_plus_ones WHERE repo = ?", "DELETE FROM gate_pulls WHERE repo = ?"} {
				if _, err := tx.ExecContext(ctx, q, r); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// StopResult is the last result of one of the gate's stop commands
// (ADR-064).
type StopResult struct {
	// Name is the command's name in cage.yaml.
	Name string
	// DefHash is the hash of the command's definition when it ran: a
	// result of another definition is not reused.
	DefHash string
	// MainSHA is the head of main it ran on.
	MainSHA string
	// OK: it passed. Otherwise it stops every pull request, for Reason.
	OK     bool
	Reason string
	At     time.Time
}

// GateStopResults are the stop commands' last results, by name. Anyone may
// read them (cage task list shows the stops).
func (s *Store) GateStopResults(ctx context.Context) ([]StopResult, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT name, def_hash, main_sha, ok, reason, at FROM gate_stops ORDER BY name")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []StopResult
	for rows.Next() {
		var r StopResult
		var at string
		if err := rows.Scan(&r.Name, &r.DefHash, &r.MainSHA, &r.OK, &r.Reason, &at); err != nil {
			return nil, err
		}
		r.At, _ = time.Parse(time.RFC3339Nano, at)
		out = append(out, r)
	}
	return out, rows.Err()
}

// GateRecordStop keeps r as its command's last result. Only the gate
// writes it.
func (s *Store) GateRecordStop(ctx context.Context, r StopResult) error {
	if r.Name == "" {
		return errors.New("a stop result with no name")
	}
	return s.gateTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO gate_stops (name, def_hash, main_sha, ok, reason, at) VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT (name) DO UPDATE SET def_hash = excluded.def_hash, main_sha = excluded.main_sha, ok = excluded.ok,
				reason = excluded.reason, at = excluded.at`,
			r.Name, r.DefHash, r.MainSHA, r.OK, r.Reason, r.At.UTC().Format(time.RFC3339Nano))
		return err
	})
}

// GateForgetStops removes the results of the commands not in keep: ones
// cage.yaml no longer has.
func (s *Store) GateForgetStops(ctx context.Context, keep []string) error {
	return s.gateTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, "SELECT name FROM gate_stops")
		if err != nil {
			return err
		}
		k := map[string]bool{}
		for _, n := range keep {
			k[n] = true
		}
		var gone []string
		for rows.Next() {
			var n string
			if err := rows.Scan(&n); err != nil {
				rows.Close()
				return err
			}
			if !k[n] {
				gone = append(gone, n)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, n := range gone {
			if _, err := tx.ExecContext(ctx, "DELETE FROM gate_stops WHERE name = ?", n); err != nil {
				return err
			}
		}
		return nil
	})
}
