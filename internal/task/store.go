// Package task is the task store (ADR-033, ADR-036): the one package that
// touches the SQLite database of the project's tasks. Every check of what
// goes in is here, in the transaction of the write, so that processes that
// write at once cannot get past it.
package task

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	_ "modernc.org/sqlite" // the only import of the SQL driver (internal/archtest)

	"github.com/yagihash/cage/internal/agent"
	"github.com/yagihash/cage/internal/layout"
)

// State is where a task is. The store keeps it as text, which Valid checks,
// so that a state added later (ADR-036: the design question) needs no change
// of the database's form.
type State string

const (
	Waiting   State = "waiting"
	Running   State = "running"
	PROpen    State = "pr_open"
	Merged    State = "merged"
	Closed    State = "closed"
	Cancelled State = "cancelled"
)

var states = []State{Waiting, Running, PROpen, Merged, Closed, Cancelled}

// Valid reports whether s is a state of a task.
func (s State) Valid() bool {
	for _, v := range states {
		if s == v {
			return true
		}
	}
	return false
}

// Ended reports whether a task in s has ended: nothing moves it again.
func (s State) Ended() bool { return s == Merged || s == Closed || s == Cancelled }

// moves are the moves a task may make, by the state it is in. Who makes
// which is decided where the move is asked for (ADR-036); this is what no
// one may do.
var moves = map[State][]State{
	Waiting: {Running, Cancelled},
	Running: {Running, PROpen, Merged, Closed},
	PROpen:  {Running, Merged, Closed},
}

func canMove(from, to State) bool {
	for _, v := range moves[from] {
		if v == to {
			return true
		}
	}
	return false
}

// Limits of what goes in. They are the store's, not the commands': the
// MCP server of ADR-033 asks the same store.
const (
	MaxTitle = 200
	MaxBody  = 64 << 10
)

// Task is one task as the store has it.
type Task struct {
	Number    int       `json:"number"`
	Name      string    `json:"name"`
	Title     string    `json:"title"`
	Body      string    `json:"body"`
	State     State     `json:"state"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

var (
	// ErrNotFound means the store has no task of that name.
	ErrNotFound = errors.New("no such task")
	// ErrMove means the task is in a state that does not allow the move.
	ErrMove = errors.New("the task cannot move so")
)

// DBFile is the database's name in the state directory. It is not "tasks",
// which is the directory of the claims (agent.Config.TaskClaims).
const DBFile = "task-store.sqlite"

const schemaVersion = 1

// Store is the open database. It is safe for use by many goroutines; many
// processes may have it open too.
type Store struct{ db *sql.DB }

// Open opens the store of the state directory (agent.Config.StateDir),
// making the database if it is not there. Making it imports the task
// claims already made (agent.Config.TaskClaims), so that their numbers are
// not given again (ADR-036).
func Open(stateDir, claimsDir string) (*Store, error) {
	if err := layout.EnsurePrivateDir(stateDir); err != nil {
		return nil, err
	}
	path := filepath.Join(stateDir, DBFile)
	// Make the file private before the driver makes it.
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	f.Close()
	q := "_txlock=immediate&_pragma=busy_timeout(15000)&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(1)"
	db, err := sql.Open("sqlite", "file:"+escapeURLPath(path)+"?"+q)
	if err != nil {
		return nil, err
	}
	// One connection: a transaction of this process never waits for
	// another of its own. The other processes wait on the file's lock.
	db.SetMaxOpenConns(1)
	s := &Store{db}
	if err := s.useWAL(); err != nil {
		db.Close()
		return nil, fmt.Errorf("task store %s: %w", path, err)
	}
	if err := s.migrate(context.Background(), claimsDir); err != nil {
		db.Close()
		return nil, fmt.Errorf("task store %s: %w", path, err)
	}
	return s, nil
}

// escapeURLPath escapes what a file: URL would take as syntax.
func escapeURLPath(p string) string {
	return strings.NewReplacer("%", "%25", "?", "%3f", "#", "%23").Replace(p)
}

// useWAL puts the database in WAL mode, which lets a reader (cage task list)
// go on while another process writes. Changing the mode needs a lock that
// SQLite does not wait for, so that two processes that make the database
// at once may be refused: it is tried again for a while. The mode stays
// with the file.
func (s *Store) useWAL() error {
	var err error
	for range 150 {
		var mode string
		if err = s.db.QueryRow("PRAGMA journal_mode = WAL").Scan(&mode); err == nil {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return err
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

func (s *Store) migrate(ctx context.Context, claimsDir string) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		var v int
		if err := tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&v); err != nil {
			return err
		}
		switch {
		case v > schemaVersion:
			return fmt.Errorf("the database is of form %d; this cage knows %d (use a newer cage)", v, schemaVersion)
		case v == schemaVersion:
			return nil
		}
		// number is never reused, also if a task is ever deleted
		// (AUTOINCREMENT): a name that comes back would reach an old
		// pull request's branch (ADR-035).
		if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS tasks (
			number     INTEGER PRIMARY KEY AUTOINCREMENT,
			name       TEXT NOT NULL UNIQUE,
			title      TEXT NOT NULL,
			body       TEXT NOT NULL,
			state      TEXT NOT NULL,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)`); err != nil {
			return err
		}
		if err := importClaims(ctx, tx, claimsDir); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "PRAGMA user_version = "+strconv.Itoa(schemaVersion))
		return err
	})
}

// importClaims makes a task of each claim from before the store. Nothing
// is known of them, so they are running: cage agent clean moves the ones
// whose pull request has ended.
func importClaims(ctx context.Context, tx *sql.Tx, dir string) error {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	now := stamp(time.Now())
	for _, e := range entries {
		if !e.IsDir() || !agent.ValidTaskName(e.Name()) {
			continue
		}
		n, err := strconv.Atoi(e.Name()[:strings.IndexByte(e.Name(), '-')])
		if err != nil {
			continue
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO tasks (number, name, title, body, state, created_at, updated_at) VALUES (?, ?, ?, '', ?, ?, ?)",
			n, e.Name(), "(made before the task store)", Running, now, now); err != nil {
			return err
		}
	}
	return nil
}

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// tx runs f in a transaction that takes the write lock at the start, so
// that a check and the write that follows it are one step.
func (s *Store) tx(ctx context.Context, f func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := f(tx); err != nil {
		tx.Rollback()
		return err
	}
	return tx.Commit()
}

// CheckText checks a title and a body: what the store takes, whoever asks.
func CheckText(title, body string) error {
	if strings.TrimSpace(title) == "" {
		return errors.New("the title is empty")
	}
	if n := utf8.RuneCountInString(title); n > MaxTitle {
		return fmt.Errorf("the title is %d characters; the most is %d", n, MaxTitle)
	}
	if !utf8.ValidString(title) || strings.IndexFunc(title, unicode.IsControl) >= 0 {
		return errors.New("the title has a control character or is not UTF-8")
	}
	if len(body) > MaxBody {
		return fmt.Errorf("the body is %d bytes; the most is %d", len(body), MaxBody)
	}
	if !utf8.ValidString(body) || strings.ContainsRune(body, 0) {
		return errors.New("the body is not UTF-8 text")
	}
	return nil
}

// Add adds a task that waits to be started, and gives it its number and
// name. The number is above every number the store has had.
func (s *Store) Add(ctx context.Context, title, body string) (Task, error) {
	if err := CheckText(title, body); err != nil {
		return Task{}, err
	}
	var t Task
	err := s.tx(ctx, func(tx *sql.Tx) error {
		var n int
		// sqlite_sequence has the highest number given, deleted or not.
		if err := tx.QueryRowContext(ctx, "SELECT COALESCE(MAX(seq), 0) + 1 FROM sqlite_sequence WHERE name = 'tasks'").Scan(&n); err != nil {
			return err
		}
		now := time.Now().UTC().Truncate(time.Second)
		t = Task{Number: n, Name: agent.TaskName(n), Title: title, Body: body, State: Waiting, CreatedAt: now, UpdatedAt: now}
		_, err := tx.ExecContext(ctx, "INSERT INTO tasks (number, name, title, body, state, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?)",
			t.Number, t.Name, t.Title, t.Body, t.State, stamp(now), stamp(now))
		return err
	})
	return t, err
}

const cols = "number, name, title, body, state, created_at, updated_at"

type scanner interface{ Scan(...any) error }

func scan(r scanner) (Task, error) {
	var t Task
	var c, u string
	if err := r.Scan(&t.Number, &t.Name, &t.Title, &t.Body, &t.State, &c, &u); err != nil {
		return Task{}, err
	}
	var err error
	if t.CreatedAt, err = time.Parse(time.RFC3339, c); err != nil {
		return Task{}, err
	}
	if t.UpdatedAt, err = time.Parse(time.RFC3339, u); err != nil {
		return Task{}, err
	}
	return t, nil
}

// Get returns the task name, or ErrNotFound.
func (s *Store) Get(ctx context.Context, name string) (Task, error) {
	t, err := scan(s.db.QueryRowContext(ctx, "SELECT "+cols+" FROM tasks WHERE name = ?", name))
	if errors.Is(err, sql.ErrNoRows) {
		return Task{}, fmt.Errorf("%s: %w", name, ErrNotFound)
	}
	return t, err
}

// List returns every task, the oldest first.
func (s *Store) List(ctx context.Context) ([]Task, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+cols+" FROM tasks ORDER BY number")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Task
	for rows.Next() {
		t, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// move changes the state of the task name to "to" when its state now allows
// it. The check and the change are one transaction: of two moves made at
// once, such as a cancel and a start, only the one that comes first is made.
func (s *Store) move(ctx context.Context, name string, to State) error {
	if !to.Valid() {
		return fmt.Errorf("%q is not a state", to)
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		var from State
		err := tx.QueryRowContext(ctx, "SELECT state FROM tasks WHERE name = ?", name).Scan(&from)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%s: %w", name, ErrNotFound)
		}
		if err != nil {
			return err
		}
		if !canMove(from, to) {
			return fmt.Errorf("%s is %s, and cannot become %s: %w", name, from, to, ErrMove)
		}
		_, err = tx.ExecContext(ctx, "UPDATE tasks SET state = ?, updated_at = ? WHERE name = ?", to, stamp(time.Now()), name)
		return err
	})
}

// Start moves the task to running: cage agent run makes it, for a task that
// waits, or one whose agent is started again.
func (s *Store) Start(ctx context.Context, name string) error { return s.move(ctx, name, Running) }

// Cancel stops the task from being started. Only a task that waits can be
// cancelled: one that was started has work, a worktree and maybe a pull
// request, which a state cannot undo.
func (s *Store) Cancel(ctx context.Context, name string) error { return s.move(ctx, name, Cancelled) }

// End moves the task to merged or closed: its pull request has ended, which
// cage agent clean has read.
func (s *Store) End(ctx context.Context, name string, to State) error {
	if to != Merged && to != Closed {
		return fmt.Errorf("a task ends as %s or %s, not %s", Merged, Closed, to)
	}
	return s.move(ctx, name, to)
}
