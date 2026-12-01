package state

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// OpenForGate opens the store for the gate, which writes its own tables
// only (ADR-20261201T161802Z-f81354e5). It never makes the store, moves
// it nor upgrades its form: a store that is missing, still at the old
// name, or not of this cage's form is refused, and the gate then passes
// nothing.
func OpenForGate(stateDir string) (*Store, error) {
	path := filepath.Join(stateDir, DBFile)
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			if ok, _ := exists(filepath.Join(stateDir, oldDBFile)); ok {
				return nil, fmt.Errorf("state store %s is still at its old name; cage up moves it", filepath.Join(stateDir, oldDBFile))
			}
		}
		return nil, fmt.Errorf("state store %s: %w (the gate does not make it)", path, err)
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

// GateRound starts a round of the gate and returns its number: one more
// than the last, kept across restarts. The gate tells what came first by
// rounds, never by clocks (ADR-20261201T154554Z-ffddefed).
func (s *Store) GateRound(ctx context.Context) (int64, error) {
	var n int64
	err := s.tx(ctx, func(tx *sql.Tx) error {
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
// (ADR-20261201T154554Z-ffddefed):
//
//   - A head is recorded with the round it was first seen in.
//   - A +1 is bound, when first seen, to the head then, if that head was
//     seen in an earlier round; else to none, for good: what the user saw
//     cannot be told.
//   - A +1 stands while the head it is bound to is the head.
func (s *Store) GateSee(ctx context.Context, repo string, n int, head string, plusOnes []int64, round int64) (bool, error) {
	if head == "" {
		return false, errors.New("no head")
	}
	repo = strings.ToLower(repo)
	stands := false
	err := s.tx(ctx, func(tx *sql.Tx) error {
		stands = false
		var was string
		var since int64
		err := tx.QueryRowContext(ctx, "SELECT head, head_round FROM gate_pulls WHERE repo = ? AND number = ?", repo, n).Scan(&was, &since)
		switch {
		case errors.Is(err, sql.ErrNoRows) || (err == nil && was != head):
			since = round
			if _, err := tx.ExecContext(ctx, `INSERT INTO gate_pulls (repo, number, head, head_round) VALUES (?, ?, ?, ?)
				ON CONFLICT (repo, number) DO UPDATE SET head = excluded.head, head_round = excluded.head_round`, repo, n, head, round); err != nil {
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
