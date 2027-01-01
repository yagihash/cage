// Package state is the state store: the one package that touches the SQLite
// database of the project's running state: its tasks, and more. Every check of what
// goes in is here, in the transaction of the write, so that processes that
// write at once cannot get past it.
package state

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	sqlite "modernc.org/sqlite" // the only import of the SQL driver (internal/archtest)
	sqlite3 "modernc.org/sqlite/lib"

	"github.com/yagihash/cage/internal/agent"
	"github.com/yagihash/cage/internal/layout"
)

// State is where a task is. The store keeps it as text, which Valid checks,
// so that a state added later (the design question) needs no change
// of the database's form.
type State string

const (
	Waiting   State = "waiting"
	Running   State = "running"
	PROpen    State = "pr_open"
	Merged    State = "merged"
	Closed    State = "closed"
	Cancelled State = "cancelled"
	// DesignQuestion is a task that waits for a design decision:
	// no developer works on it until the decision is made.
	DesignQuestion State = "design_question"
	// ReviewStuck is a task whose pull request's head cage review gave up
	// on: it waits for the user's cage task
	// retry, or a new push.
	ReviewStuck State = "review_stuck"
)

var states = []State{Waiting, Running, PROpen, Merged, Closed, Cancelled, DesignQuestion, ReviewStuck}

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
// which is decided where the move is asked for; this is what no
// one may do.
var moves = map[State][]State{
	Waiting: {Running, Cancelled},
	Running: {Running, PROpen, Merged, Closed, DesignQuestion, ReviewStuck},
	PROpen:  {Running, Merged, Closed, DesignQuestion, ReviewStuck},
	// The reviewer is started again (cage task retry, or a new push), or
	// the pull request ends. The developer is not woken in it.
	ReviewStuck: {PROpen, Merged, Closed},
	// The decision comes: the task is revised and waits again (Waiting), or
	// it is cancelled (it was split, or dropped), or the pull request ends
	// while the task waits. It does not go straight to Running: it is
	// revised first.
	DesignQuestion: {Waiting, Cancelled, Merged, Closed},
}

func canMove(from, to State) bool {
	for _, v := range moves[from] {
		if v == to {
			return true
		}
	}
	return false
}

// reviewTitlePrefix started the title of every review task, before the
// review queue: the title tied a pull request to its
// task. Forms 5 and 14 tell the old review tasks by it.
const reviewTitlePrefix = "cage review: "

// oldBranchPrefix starts the branch of a task from before stacks,
// whose ready head form 16 keeps as number 0. It is not the agent package's,
// which may change: what form 16 kept stays as it was.
const oldBranchPrefix = "cage/"

// Limits of what goes in. They are the store's, not the commands': the
// planned MCP server asks the same store.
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
	// Position is the place among the tasks that wait, from 1; a task that
	// does not wait has none. The stored rank is not shown.
	Position int `json:"position,omitempty"`
	// DependsOn are the tasks this one waits for, in the order of the queue.
	DependsOn []Dependency `json:"depends_on"`
	// Session is the id of the developer's conversation, kept so that the
	// developer can be resumed. Empty until it is known.
	Session string `json:"session,omitempty"`
	// ReadyHeads are, by pull request number, the head commits of the
	// task's pull requests when the developer last ended as ready: what the
	// gate may pass. Empty while the developer works, after it asked a
	// question, and until it ends as ready. A task may have a
	// stack of pull requests.
	// Number 0 is the ready head of a task from before stacks, whose pull
	// request's number was not kept: ReadyHeadOf reads it.
	ReadyHeads map[int]string `json:"ready_heads,omitempty"`
	// CIHeads are, by pull request number, the heads the developer waits
	// for CI on: it ended while CI runs,
	// at CISince. Empty when it did not, and once a developer starts again.
	// With no CIHeads, CISince is since when CI has no result on the heads
	// the developer ended as ready on (SetCISince).
	CIHeads map[int]string `json:"ci_heads,omitempty"`
	CISince time.Time      `json:"ci_since,omitzero"`
	// Question is what the task waits for while it waits for a design
	// decision: the developer's question, or why cage stopped waking it.
	Question string `json:"question,omitempty"`
	// Starts counts the runs of a developer on the task (each cage agent
	// run --task). A ready head is kept only for the run that ended: one
	// that started since is still at work.
	Starts int `json:"starts,omitempty"`
	// Extra is set on the task that holds the extra place (GiveExtra): its
	// developer runs beyond the number the setting allows.
	Extra bool `json:"extra,omitempty"`
	// ExtraModel is the model its developer runs on while the task holds the
	// extra place; "" is the setting's.
	ExtraModel string `json:"extra_model,omitempty"`
	// Note is what the operator left for the developer, and no wake has
	// given it yet (SetNote).
	Note string `json:"note,omitempty"`
	// Label is which goal the task is for and where it came from.
	Label
}

// ReadyHeadOf is the ready head of the task's pull request number, whose
// head branch is branch: its own, or, for the branch of a task from before
// stacks, the one the task had (number 0), which was that branch's pull
// request's.
func (t Task) ReadyHeadOf(number int, branch string) string {
	if h, ok := t.ReadyHeads[number]; ok {
		return h
	}
	if branch == oldBranchPrefix+t.Name {
		return t.ReadyHeads[0]
	}
	return ""
}

// Dependency is a task another one depends on, as it is now.
type Dependency struct {
	Name  string `json:"name"`
	State State  `json:"state"`
	// Lost is set when the dependency ended without being merged: it will
	// not be, so the task that depends on it does not start.
	Lost bool `json:"lost,omitempty"`
}

// Blocked reports whether the task waits and some dependency is not merged.
func (t Task) Blocked() bool {
	if t.State != Waiting {
		return false
	}
	for _, d := range t.DependsOn {
		if d.State != Merged {
			return true
		}
	}
	return false
}

var (
	// ErrNotFound means the store has no task of that name.
	ErrNotFound = errors.New("no such task")
	// ErrMove means the task is in a state that does not allow the move.
	ErrMove = errors.New("the task cannot move so")
	// ErrBlocked means a task the task depends on is not merged.
	ErrBlocked = errors.New("the task depends on a task that is not merged")
	// ErrCycle means the dependency would make a task wait for itself.
	ErrCycle = errors.New("the dependency would make a cycle")
)

// DBFile is the state store's name in the state directory. It is not "tasks", which is the
// directory of the claims (agent.Config.TaskClaims).
const DBFile = "state.sqlite"

// oldDBFile is the name the store had when it held tasks only. Only cage
// up moves it to DBFile (MoveOld); until then every other opener uses it
// where it is.
const oldDBFile = "task-store.sqlite"

// backupFile is the copy of the old store MoveOld keeps: the store is
// moved from it, and the user can put it back.
const backupFile = oldDBFile + ".bak"

// exists reports whether path is there; an error other than its absence
// is returned.
func exists(path string) (bool, error) {
	_, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// dbPath is the file of the store of stateDir: DBFile when it is there,
// whatever is at the old name (an older cage may make one after the move);
// else oldDBFile while cage up has not moved it.
func dbPath(stateDir string) (string, error) {
	path, old := filepath.Join(stateDir, DBFile), filepath.Join(stateDir, oldDBFile)
	if ok, err := exists(path); err != nil || ok {
		return path, err
	}
	if ok, err := exists(old); err != nil || ok {
		return old, err
	}
	return path, nil
}

// ErrNoStore means the project has no state store yet: nothing wrote one.
var ErrNoStore = fmt.Errorf("no state store yet: %w", os.ErrNotExist)

// ErrStoreInUse means MoveOld did not move the old store: another process
// has it open.
var ErrStoreInUse = errors.New("another process has the state store open")

// inUse reports whether err is SQLite's: the store is busy or locked.
func inUse(err error) bool {
	var e *sqlite.Error
	if !errors.As(err, &e) {
		return false
	}
	c := e.Code() & 0xff
	return c == sqlite3.SQLITE_BUSY || c == sqlite3.SQLITE_LOCKED
}

// moveWait is how long MoveOld waits for another connection to let go of
// the old store.
var moveWait = 5 * time.Second

// MoveOld moves the store of an older cage (oldDBFile) to DBFile, and
// reports whether it did. cage up calls it
// at its start, before any part runs; nothing else moves the store.
//
// It holds the move's lock, which no other cage up and no opener of the old
// store may hold with it: a write between the copy and the removal would be
// lost. It takes the old store out of WAL mode, which works only when no other connection
// has it open: otherwise it moves nothing and returns ErrStoreInUse. On
// the same connection, in one read of the store, it copies it to
// backupFile (VACUUM INTO: a write meanwhile waits, and the copy is never
// torn). Then it copies the backup to DBFile, never over a store there,
// syncs the directory, and removes the old store. The backup stays.
func MoveOld(stateDir string) (bool, error) {
	if ok, err := exists(filepath.Join(stateDir, oldDBFile)); err != nil || !ok {
		return false, err
	}
	lock, err := openMoveLock(stateDir)
	if err != nil {
		return false, err
	}
	defer lock.Close()
	for deadline := time.Now().Add(moveWait); ; time.Sleep(20 * time.Millisecond) {
		err := flock(lock, syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			return false, err
		}
		if time.Now().After(deadline) {
			return false, ErrStoreInUse
		}
	}
	// Again, under the lock: another cage up may have moved it.
	old := filepath.Join(stateDir, oldDBFile)
	if p, err := dbPath(stateDir); err != nil || p != old {
		return false, err
	}
	bak, path := filepath.Join(stateDir, backupFile), filepath.Join(stateDir, DBFile)
	if err := backUp(old, bak); err != nil {
		return false, err
	}
	// Nothing of a store may be at the new name: SQLite would apply a
	// stray -wal or -journal to the moved store. No store is there (dbPath
	// said so, under the lock), so nothing has them open.
	for _, f := range []string{"-wal", "-shm", "-journal"} {
		if err := os.Remove(path + f); err != nil && !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
	}
	if err := copyFile(bak, path); err != nil {
		return false, fmt.Errorf("move %s to %s: %w", bak, path, err)
	}
	for _, f := range []string{"", "-wal", "-shm"} {
		if err := os.Remove(old + f); err != nil && !errors.Is(err, os.ErrNotExist) {
			return true, fmt.Errorf("moved the state store to %s, but cannot remove %s: %w", path, old+f, err)
		}
	}
	return true, syncDir(stateDir)
}

// moveLock is the lock of the move: MoveOld holds it alone, and those who
// have the store open at its old name share it. A store at its new name
// needs no lock.
const moveLock = "move.lock"

func openMoveLock(stateDir string) (*os.File, error) {
	return os.OpenFile(filepath.Join(stateDir, moveLock), os.O_RDWR|os.O_CREATE, 0o600)
}

// flock is flock(2) on f, tried again when a signal interrupts it. Closing
// f gives the lock back.
func flock(f *os.File, how int) error {
	for {
		if err := syscall.Flock(int(f.Fd()), how); !errors.Is(err, syscall.EINTR) {
			return err
		}
	}
}

// pathToWrite is dbPath for an opener that writes. For a store at the old
// name it returns the move's lock too, held shared, which the opener keeps
// while it has the store open: it waits for a move under way, and then
// finds the store at its new name.
func pathToWrite(stateDir string) (string, *os.File, error) {
	path, err := dbPath(stateDir)
	if err != nil || filepath.Base(path) == DBFile {
		return path, nil, err
	}
	lock, err := openMoveLock(stateDir)
	if err != nil {
		return "", nil, err
	}
	if err := flock(lock, syscall.LOCK_SH); err != nil {
		lock.Close()
		return "", nil, err
	}
	path, err = dbPath(stateDir)
	if err != nil || filepath.Base(path) == DBFile {
		lock.Close()
		return path, nil, err
	}
	return path, lock, nil
}

// backUp takes the store at old out of WAL mode, which needs no other
// connection to have it open, and copies it to bak in one read.
func backUp(old, bak string) error {
	db, err := sql.Open("sqlite", fmt.Sprintf("file:%s?mode=rw&_pragma=busy_timeout(%d)", escapeURLPath(old), moveWait.Milliseconds()))
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	var mode string
	if err := db.QueryRow("PRAGMA journal_mode=DELETE").Scan(&mode); err != nil {
		if inUse(err) {
			return fmt.Errorf("%w: %v", ErrStoreInUse, err)
		}
		return err
	}
	if mode != "delete" {
		return ErrStoreInUse
	}
	tmp, err := tempName(bak)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	if _, err := db.Exec("VACUUM INTO ?", tmp); err != nil {
		return fmt.Errorf("back up %s: %w", old, err)
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		return err
	}
	if err := syncFile(tmp); err != nil {
		return err
	}
	if err := os.Rename(tmp, bak); err != nil {
		return err
	}
	return syncDir(filepath.Dir(bak))
}

// tempName is a free name next to path, for a file renamed into place.
func tempName(path string) (string, error) {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*")
	if err != nil {
		return "", err
	}
	name := f.Name()
	f.Close()
	// VACUUM INTO wants no file there.
	return name, os.Remove(name)
}

// copyFile copies from to to, private, through a file put into place
// whole; it never replaces a file at to.
func copyFile(from, to string) error {
	src, err := os.Open(from)
	if err != nil {
		return err
	}
	defer src.Close()
	tmp, err := os.CreateTemp(filepath.Dir(to), "."+filepath.Base(to)+"-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := io.Copy(tmp, src); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Link(tmp.Name(), to); err != nil {
		return err
	}
	return syncDir(filepath.Dir(to))
}

// syncFile flushes the file at path to the disk.
func syncFile(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

// syncDir flushes the directory's entries to the disk.
func syncDir(dir string) error { return syncFile(dir) }

const schemaVersion = 25

// CageVersion is the version of this cage, which a store keeps when this
// cage upgrades its form: a cage too old
// for the store's form can say which one is needed. cage sets it once, at
// start.
var CageVersion = "dev"

// releasePattern is a release's version: only such a version is named to
// the user as the cage to use.
var releasePattern = regexp.MustCompile(`^v?\d+\.\d+\.\d+$`)

// queryer is what upgradedBy reads through: a database or a transaction.
type queryer interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// upgradedBy is the version of the cage that last upgraded the store's
// form, or "" when the store does not say (a store of form 10 or older, or
// of a newer form that keeps it elsewhere).
func upgradedBy(ctx context.Context, q queryer) string {
	var v string
	if err := q.QueryRowContext(ctx, "SELECT cage_version FROM meta WHERE id = 1").Scan(&v); err != nil {
		return ""
	}
	return v
}

// tooNew is the error for a store of a form newer than this cage knows.
// It names the cage that upgraded the form when that was a release.
func tooNew(ctx context.Context, q queryer, v int) error {
	if by := upgradedBy(ctx, q); releasePattern.MatchString(by) {
		return fmt.Errorf("the database is of form %d, from cage %s; this cage knows %d (use cage %s or newer)", v, by, schemaVersion, by)
	}
	return fmt.Errorf("the database is of form %d; this cage knows %d (use a newer cage)", v, schemaVersion)
}

// Store is the open database. It is safe for use by many goroutines; many
// processes may have it open too.
type Store struct {
	db   *sql.DB
	dir  string   // the state directory
	held *os.File // the move's lock, held shared, of a store at its old name; else nil
}

// Dir is the state directory the store is in.
func (s *Store) Dir() string { return s.dir }

// Open opens the store of the state directory (agent.Config.StateDir),
// making the database if it is not there. Making it imports the task
// claims already made (agent.Config.TaskClaims), so that their numbers are
// not given again.
func Open(stateDir, claimsDir string) (*Store, error) {
	if err := layout.EnsurePrivateDir(stateDir); err != nil {
		return nil, err
	}
	path, move, err := pathToWrite(stateDir)
	if err != nil {
		return nil, err
	}
	s, err := openAt(path, claimsDir)
	if err != nil {
		if move != nil {
			move.Close()
		}
		return nil, err
	}
	s.held = move
	return s, nil
}

func openAt(path, claimsDir string) (*Store, error) {
	q := "_txlock=immediate&_pragma=busy_timeout(15000)&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(1)"
	if filepath.Base(path) == DBFile {
		// Make the file private before the driver makes it. Only a missing
		// file is made: opening and closing a store this process may have
		// open would drop the process's locks on it, which SQLite's
		// connections count on.
		f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil && !errors.Is(err, os.ErrExist) {
			return nil, err
		}
		if err == nil {
			f.Close()
		}
	} else {
		// The old name is never made: a store there is only opened.
		q += "&mode=rw"
	}
	db, err := sql.Open("sqlite", "file:"+escapeURLPath(path)+"?"+q)
	if err != nil {
		return nil, err
	}
	// One connection: a transaction of this process never waits for
	// another of its own. The other processes wait on the file's lock.
	db.SetMaxOpenConns(1)
	s := &Store{db: db, dir: filepath.Dir(path)}
	if err := s.useWAL(); err != nil {
		db.Close()
		return nil, fmt.Errorf("state store %s: %w", path, err)
	}
	if err := s.migrate(context.Background(), claimsDir); err != nil {
		db.Close()
		return nil, fmt.Errorf("state store %s: %w", path, err)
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

// OpenReadOnly opens the store of the state directory to read it, and
// changes nothing: it makes no file and does not upgrade the form. A store that is missing or not
// of this cage's form is refused. It is what a dry run reads, and the
// commands that only show what the store holds: an older cage may be
// running on it.
func OpenReadOnly(stateDir string) (*Store, error) {
	path, err := dbPath(stateDir)
	if err != nil {
		return nil, err
	}
	return openReadOnly(path, "only a command that writes makes it")
}

// OpenCurrentReadOnly is OpenReadOnly of the store under its current name
// (DBFile) only: a store not yet moved from its old name is missing. It is
// what a reader that runs beside cage up opens, for each read: cage up
// moves the old store only while no other connection has it open.
func OpenCurrentReadOnly(stateDir string) (*Store, error) {
	return openReadOnly(filepath.Join(stateDir, DBFile), "cage makes it, and cage up moves an older one to it")
}

// openReadOnly opens the store at path to read it; hint says, of a store
// that is not there, what makes it.
func openReadOnly(path, hint string) (*Store, error) {
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("state store %s: %w (%s)", path, ErrNoStore, hint)
	} else if err != nil {
		return nil, fmt.Errorf("state store %s: %w", path, err)
	}
	db, err := sql.Open("sqlite", "file:"+escapeURLPath(path)+"?mode=ro&_pragma=busy_timeout(15000)")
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
		return nil, fmt.Errorf("state store %s is of form %d; this cage reads form %d, and does not upgrade it to read it (cage up does, and any cage task command that changes a task)", path, v, schemaVersion)
	}
	return &Store{db: db, dir: filepath.Dir(path)}, nil
}

// Close closes the database, and then lets cage up move it.
func (s *Store) Close() error {
	err := s.db.Close()
	if s.held != nil {
		err = errors.Join(err, s.held.Close())
	}
	return err
}

func (s *Store) migrate(ctx context.Context, claimsDir string) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		var v int
		if err := tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&v); err != nil {
			return err
		}
		if v > schemaVersion {
			return tooNew(ctx, tx, v)
		}
		if v == schemaVersion {
			return nil
		}
		// Each step takes the database from the form before it; a database
		// is taken through the steps it has not had.
		if v < 1 {
			// number is never reused, also if a task is ever deleted
			// (AUTOINCREMENT): a name that comes back would reach an old
			// pull request's branch.
			if _, err := tx.ExecContext(ctx, `CREATE TABLE tasks (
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
		}
		if v < 2 {
			// Form 2 adds the wakes.
			if _, err := tx.ExecContext(ctx, `CREATE TABLE wakes (
				task  TEXT NOT NULL REFERENCES tasks(name),
				cause TEXT NOT NULL,
				n     INTEGER NOT NULL,
				PRIMARY KEY (task, cause)
			)`); err != nil {
				return err
			}
		}
		if v < 3 {
			// Form 3 adds the order and the dependencies.
			if err := addOrder(ctx, tx); err != nil {
				return err
			}
		}
		if v < 4 {
			// Form 4 adds the developer's session.
			if _, err := tx.ExecContext(ctx, "ALTER TABLE tasks ADD COLUMN session TEXT NOT NULL DEFAULT ''"); err != nil {
				return err
			}
		}
		if v < 5 {
			// Form 5 adds the kind.
			if err := addKind(ctx, tx); err != nil {
				return err
			}
		}
		if v < 6 {
			// Form 6 adds the head commit of the last wake. A wake
			// made before it has none (''), which matches no head.
			if _, err := tx.ExecContext(ctx, "ALTER TABLE wakes ADD COLUMN head TEXT NOT NULL DEFAULT ''"); err != nil {
				return err
			}
		}
		if v < 7 {
			// Form 7 counts the wakes per
			// task, not per cause.
			if err := wakesPerTask(ctx, tx); err != nil {
				return err
			}
		}
		if v < 8 {
			// Form 8 adds the head the
			// developer ended as ready on, the design question, and the
			// count of the developer's starts.
			for _, q := range []string{
				"ALTER TABLE tasks ADD COLUMN ready_head TEXT NOT NULL DEFAULT ''",
				"ALTER TABLE tasks ADD COLUMN question TEXT NOT NULL DEFAULT ''",
				"ALTER TABLE tasks ADD COLUMN starts INTEGER NOT NULL DEFAULT 0",
			} {
				if _, err := tx.ExecContext(ctx, q); err != nil {
					return err
				}
			}
		}
		if v < 9 {
			// Form 9 adds the head cage
			// review gave up on.
			if _, err := tx.ExecContext(ctx, "ALTER TABLE tasks ADD COLUMN gave_up_head TEXT NOT NULL DEFAULT ''"); err != nil {
				return err
			}
		}
		if v < 10 {
			// Form 10 keeps the planner's
			// state: one row.
			if _, err := tx.ExecContext(ctx, `CREATE TABLE planner (
				id       INTEGER PRIMARY KEY CHECK (id = 1),
				answer   TEXT NOT NULL DEFAULT '',
				goals    TEXT NOT NULL DEFAULT '',
				seen     TEXT NOT NULL DEFAULT '',
				failures INTEGER NOT NULL DEFAULT 0,
				report   TEXT NOT NULL DEFAULT '',
				at       TEXT NOT NULL DEFAULT ''
			)`); err != nil {
				return err
			}
		}
		if v < 11 {
			// Form 11 keeps the version of
			// the cage that last upgraded the form: one row.
			if _, err := tx.ExecContext(ctx, `CREATE TABLE meta (
				id           INTEGER PRIMARY KEY CHECK (id = 1),
				cage_version TEXT NOT NULL
			)`); err != nil {
				return err
			}
		}
		if v < 12 {
			// Form 12 holds the gate's records: its
			// round, each pull request's head and when it was first seen,
			// the head each of the user's +1s was bound to, and the stop
			// commands' results. Only the gate writes them.
			for _, q := range []string{
				`CREATE TABLE gate_round (
					id INTEGER PRIMARY KEY CHECK (id = 1),
					n  INTEGER NOT NULL
				)`,
				`CREATE TABLE gate_pulls (
					repo       TEXT NOT NULL,
					number     INTEGER NOT NULL,
					head       TEXT NOT NULL,
					head_round INTEGER NOT NULL,
					PRIMARY KEY (repo, number)
				)`,
				`CREATE TABLE gate_plus_ones (
					repo     TEXT NOT NULL,
					number   INTEGER NOT NULL,
					reaction INTEGER NOT NULL,
					head     TEXT NOT NULL,
					PRIMARY KEY (repo, number, reaction)
				)`,
				// The last result of each stop command, by its name.
				`CREATE TABLE gate_stops (
					name     TEXT PRIMARY KEY,
					def_hash TEXT NOT NULL,
					main_sha TEXT NOT NULL,
					ok       INTEGER NOT NULL,
					reason   TEXT NOT NULL,
					at       TEXT NOT NULL
				)`,
			} {
				if _, err := tx.ExecContext(ctx, q); err != nil {
					return err
				}
			}
		}
		if v < 13 {
			// Form 13 holds the review queue:
			// one row per life of a pull request (a pull request opened again
			// gets a new row), apart from the tasks. A pull request has one
			// open row at most.
			for _, q := range []string{
				`CREATE TABLE reviews (
					id           INTEGER PRIMARY KEY AUTOINCREMENT,
					name         TEXT NOT NULL UNIQUE,
					repo         TEXT NOT NULL,
					number       INTEGER NOT NULL,
					state        TEXT NOT NULL,
					gave_up_head TEXT NOT NULL DEFAULT '',
					created_at   TEXT NOT NULL,
					updated_at   TEXT NOT NULL
				)`,
				"CREATE UNIQUE INDEX reviews_open ON reviews (repo COLLATE NOCASE, number) WHERE state = 'open'",
			} {
				if _, err := tx.ExecContext(ctx, q); err != nil {
					return err
				}
			}
		}
		if v < 14 {
			// Form 14 moves the review tasks to
			// the review queue: the tasks are the developers' only.
			if err := moveReviewTasks(ctx, tx); err != nil {
				return err
			}
		}
		if v < 15 {
			// Form 15 drops the kind and the
			// head cage review gave up on from the tasks: every task is a
			// developer's, in the order, and the review queue keeps the
			// give-ups.
			for _, q := range []string{
				"DROP INDEX tasks_rank",
				"ALTER TABLE tasks DROP COLUMN kind",
				"ALTER TABLE tasks DROP COLUMN gave_up_head",
				"CREATE UNIQUE INDEX tasks_rank ON tasks (rank)",
			} {
				if _, err := tx.ExecContext(ctx, q); err != nil {
					return err
				}
			}
		}
		if v < 16 {
			// Form 16
			// keeps the task's pull requests: those seen open, and the
			// ready head of each the developer ended as ready on. The ready
			// head of before is kept as number 0: its pull request's number
			// is not known, and the task had one (Task.ReadyHeadOf).
			for _, q := range []string{
				`CREATE TABLE task_pulls (
					task       TEXT NOT NULL REFERENCES tasks(name),
					number     INTEGER NOT NULL CHECK (number >= 0),
					branch     TEXT NOT NULL,
					ready_head TEXT NOT NULL DEFAULT '',
					PRIMARY KEY (task, number)
				)`,
				"INSERT INTO task_pulls (task, number, branch, ready_head) SELECT name, 0, '" + oldBranchPrefix + "' || name, ready_head FROM tasks WHERE ready_head <> ''",
				"ALTER TABLE tasks DROP COLUMN ready_head",
			} {
				if _, err := tx.ExecContext(ctx, q); err != nil {
					return err
				}
			}
		}
		if v < 17 {
			// Form 17 keeps
			// whether cage stopped the developer's last run.
			if _, err := tx.ExecContext(ctx, "ALTER TABLE wakes ADD COLUMN stopped INTEGER NOT NULL DEFAULT 0"); err != nil {
				return err
			}
		}
		if v < 18 {
			// Form 18 keeps the heads a
			// developer that ended while CI runs waits on, and when it
			// ended.
			for _, q := range []string{
				"ALTER TABLE task_pulls ADD COLUMN ci_head TEXT NOT NULL DEFAULT ''",
				"ALTER TABLE tasks ADD COLUMN ci_since TEXT NOT NULL DEFAULT ''",
			} {
				if _, err := tx.ExecContext(ctx, q); err != nil {
					return err
				}
			}
		}
		if v < 19 {
			// Form 19 keeps the timers: what the dispatcher does at a
			// time (see Timer). A task that is review_stuck from before
			// has none; the dispatcher makes its first.
			if _, err := tx.ExecContext(ctx, timersTable); err != nil {
				return err
			}
		}
		if v < 20 {
			// Form 20 keeps, for the gate, the base branch each pull
			// request was last seen with and whether it changed since
			// the gate first saw it, and the commits whose check the gate
			// set to a pass and has not taken back: a gate that starts
			// again takes them back from the commits a pull request left.
			for _, q := range []string{
				"ALTER TABLE gate_pulls ADD COLUMN base TEXT NOT NULL DEFAULT ''",
				"ALTER TABLE gate_pulls ADD COLUMN base_moved INTEGER NOT NULL DEFAULT 0",
				`CREATE TABLE gate_passes (
					repo   TEXT NOT NULL,
					number INTEGER NOT NULL,
					sha    TEXT NOT NULL,
					PRIMARY KEY (repo, number, sha)
				)`,
			} {
				if _, err := tx.ExecContext(ctx, q); err != nil {
					return err
				}
			}
		}
		if v < 21 {
			// Form 21 keeps the goals, and which one each task is for
			// (see Goal). The tasks from before are for none that is known.
			for _, q := range []string{goalsTable, taskGoalsTable} {
				if _, err := tx.ExecContext(ctx, q); err != nil {
					return err
				}
			}
		}
		if v < 22 {
			// Form 22 keeps what the operator was told of each goal, and
			// what they chose.
			for _, q := range []string{
				"ALTER TABLE goals ADD COLUMN told_open INTEGER NOT NULL DEFAULT 0",
				"ALTER TABLE goals ADD COLUMN told_growing INTEGER NOT NULL DEFAULT 0",
				"ALTER TABLE goals ADD COLUMN told_at TEXT NOT NULL DEFAULT ''",
				"ALTER TABLE goals ADD COLUMN reopened_at TEXT NOT NULL DEFAULT ''",
				goalDecisionsTable,
			} {
				if _, err := tx.ExecContext(ctx, q); err != nil {
					return err
				}
			}
		}
		if v < 23 {
			// Form 23 keeps how far past its plan a goal was told to be,
			// in place of whether it was told to grow in a day.
			for _, q := range []string{
				"ALTER TABLE goals ADD COLUMN told_over INTEGER NOT NULL DEFAULT 0",
				"ALTER TABLE goals DROP COLUMN told_growing",
			} {
				if _, err := tx.ExecContext(ctx, q); err != nil {
					return err
				}
			}
		}
		if v < 24 {
			// Form 24 keeps the promises: what the user decided, and which
			// goals and tasks it goes with (see Promise).
			for _, q := range promiseTables {
				if _, err := tx.ExecContext(ctx, q); err != nil {
					return err
				}
			}
		}
		if v < 25 {
			// Form 25 keeps what the operator was told of each promise
			// (see PromiseTold), and when its goals or links last changed.
			for _, q := range promiseToldColumns {
				if _, err := tx.ExecContext(ctx, q); err != nil {
					return err
				}
			}
		}
		// Written only on an upgrade: a store opened at its form keeps who
		// upgraded it.
		if _, err := tx.ExecContext(ctx, `INSERT INTO meta (id, cage_version) VALUES (1, ?)
			ON CONFLICT (id) DO UPDATE SET cage_version = excluded.cage_version`, CageVersion); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "PRAGMA user_version = "+strconv.Itoa(schemaVersion))
		return err
	})
}

// wakesPerTask is form 7: one count of wakes per task. A task keeps the
// largest of its counts by cause: under form 6 each stayed below its limit,
// so no task goes to the user on the upgrade alone. The head of the last
// wake is dropped, because the causes' heads need not agree, and the empty
// string matches no head.
func wakesPerTask(ctx context.Context, tx *sql.Tx) error {
	for _, q := range []string{
		`CREATE TABLE task_wakes (
			task TEXT NOT NULL PRIMARY KEY REFERENCES tasks(name),
			n    INTEGER NOT NULL,
			head TEXT NOT NULL DEFAULT ''
		)`,
		"INSERT INTO task_wakes (task, n) SELECT task, MAX(n) FROM wakes GROUP BY task",
		"DROP TABLE wakes",
		"ALTER TABLE task_wakes RENAME TO wakes",
	} {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	return nil
}

// addOrder is form 3: every task gets a rank, in the order of
// its number, and the dependencies get their table. The rank is UNIQUE, so
// that no write can leave two tasks with one.
func addOrder(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, "ALTER TABLE tasks ADD COLUMN rank TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, "SELECT number FROM tasks ORDER BY number")
	if err != nil {
		return err
	}
	var numbers []int
	for rows.Next() {
		var n int
		if err := rows.Scan(&n); err != nil {
			rows.Close()
			return err
		}
		numbers = append(numbers, n)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()
	last := ""
	for _, n := range numbers {
		r, err := rankBetween(last, "")
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE tasks SET rank = ? WHERE number = ?", r, n); err != nil {
			return err
		}
		last = r
	}
	if _, err := tx.ExecContext(ctx, "CREATE UNIQUE INDEX tasks_rank ON tasks (rank)"); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `CREATE TABLE task_deps (
		task TEXT NOT NULL REFERENCES tasks(name),
		dep  TEXT NOT NULL REFERENCES tasks(name),
		PRIMARY KEY (task, dep),
		CHECK (task <> dep)
	)`)
	return err
}

// addKind is form 5: every task has a kind. The tasks that cage
// review made (by their titles) are review tasks, which are not in the
// order: they lose their rank and their dependencies, and the rank is UNIQUE
// among the dev tasks only.
func addKind(ctx context.Context, tx *sql.Tx) error {
	for _, q := range []string{
		// Dropped first: the review tasks' empty ranks would collide.
		"DROP INDEX tasks_rank",
		"ALTER TABLE tasks ADD COLUMN kind TEXT NOT NULL DEFAULT 'dev'",
		"UPDATE tasks SET kind = 'review', rank = '' WHERE substr(title, 1, " + strconv.Itoa(len(reviewTitlePrefix)) + ") = '" + reviewTitlePrefix + "'",
		"DELETE FROM task_deps WHERE task IN (SELECT name FROM tasks WHERE kind = 'review') OR dep IN (SELECT name FROM tasks WHERE kind = 'review')",
		"CREATE UNIQUE INDEX tasks_rank ON tasks (rank) WHERE kind = 'dev'",
	} {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	return nil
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
			n, e.Name(), "(made before the state store)", Running, now, now); err != nil {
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
	return checkBody("body", body)
}

// checkBody checks a text of many lines, which the error calls what.
func checkBody(what, text string) error {
	if len(text) > MaxBody {
		return fmt.Errorf("the %s is %d bytes; the most is %d", what, len(text), MaxBody)
	}
	if !utf8.ValidString(text) || strings.ContainsRune(text, 0) {
		return fmt.Errorf("the %s is not UTF-8 text", what)
	}
	return nil
}

// Place is where a task goes in the order. Set at most one field;
// none means the bottom. The names are tasks that wait.
type Place struct {
	Before, After string
	Top, Bottom   bool
}

func (p Place) check() error {
	n := 0
	for _, set := range []bool{p.Before != "", p.After != "", p.Top, p.Bottom} {
		if set {
			n++
		}
	}
	if n > 1 {
		return errors.New("give one place: before a task, after a task, the top or the bottom")
	}
	return nil
}

// nextNumber is the number the next task gets: above every number the store
// has had, deleted or not. The review tasks of before the review queue had numbers too, so the numbers have gaps.
func nextNumber(ctx context.Context, tx *sql.Tx) (int, error) {
	var n int
	err := tx.QueryRowContext(ctx, "SELECT COALESCE(MAX(seq), 0) + 1 FROM sqlite_sequence WHERE name = 'tasks'").Scan(&n)
	return n, err
}

// Add adds a dev task that waits to be started, at the bottom of the order,
// and gives it its number and name. The number is above every number the
// store has had.
func (s *Store) Add(ctx context.Context, title, body string) (Task, error) {
	return s.AddAt(ctx, title, body, Place{}, nil)
}

// AddAt is Add with a place in the order, and the tasks the new one depends
// on. The dependencies are checked in the transaction that adds the task.
func (s *Store) AddAt(ctx context.Context, title, body string, at Place, dependsOn []string) (Task, error) {
	return s.add(ctx, title, body, at, dependsOn, func(*sql.Tx, string) error { return nil })
}

// AddFor is AddAt for the goal and with the origin of l, which it needs once
// the project has an open goal (ErrLabel).
func (s *Store) AddFor(ctx context.Context, title, body string, at Place, dependsOn []string, l Label) (Task, error) {
	return s.add(ctx, title, body, at, dependsOn, func(tx *sql.Tx, name string) error {
		if err := checkLabel(ctx, tx, l, true); err != nil {
			return err
		}
		return setLabel(ctx, tx, name, l)
	})
}

func (s *Store) add(ctx context.Context, title, body string, at Place, dependsOn []string, label func(tx *sql.Tx, name string) error) (Task, error) {
	if err := CheckText(title, body); err != nil {
		return Task{}, err
	}
	if err := at.check(); err != nil {
		return Task{}, err
	}
	var name string
	err := s.tx(ctx, func(tx *sql.Tx) error {
		n, err := nextNumber(ctx, tx)
		if err != nil {
			return err
		}
		rank, err := placeRank(ctx, tx, "", at)
		if err != nil {
			return err
		}
		now := stamp(time.Now())
		name = agent.TaskName(n)
		if _, err := tx.ExecContext(ctx, "INSERT INTO tasks (number, name, title, body, state, created_at, updated_at, rank) VALUES (?, ?, ?, ?, ?, ?, ?, ?)",
			n, name, title, body, Waiting, now, now, rank); err != nil {
			return err
		}
		if err := label(tx, name); err != nil {
			return err
		}
		// A new task has no task that depends on it, so it cannot make a
		// cycle; the dependencies need only be there.
		return addDeps(ctx, tx, name, dependsOn)
	})
	if err != nil {
		return Task{}, err
	}
	return s.Get(ctx, name)
}

// placeRank returns the rank for a task at "at". moving is the task that
// is moved, whose own rank is not counted ("" for a task being added).
func placeRank(ctx context.Context, tx *sql.Tx, moving string, at Place) (string, error) {
	neighbour := func(query string, args ...any) (string, error) {
		var r string
		err := tx.QueryRowContext(ctx, query, args...).Scan(&r)
		if errors.Is(err, sql.ErrNoRows) {
			return "", nil
		}
		return r, err
	}
	anchor := func(name string) (string, error) {
		if name == moving {
			return "", fmt.Errorf("%s cannot be placed against itself", name)
		}
		var r string
		var st State
		err := tx.QueryRowContext(ctx, "SELECT rank, state FROM tasks WHERE name = ?", name).Scan(&r, &st)
		if errors.Is(err, sql.ErrNoRows) {
			return "", fmt.Errorf("%s: %w", name, ErrNotFound)
		}
		if err != nil {
			return "", err
		}
		if st != Waiting {
			return "", fmt.Errorf("%s is %s: a task is placed against a task that waits: %w", name, st, ErrMove)
		}
		return r, nil
	}
	var lo, hi string
	switch {
	case at.Before != "":
		r, err := anchor(at.Before)
		if err != nil {
			return "", err
		}
		hi = r
		if lo, err = neighbour("SELECT rank FROM tasks WHERE rank < ? AND name <> ? ORDER BY rank DESC LIMIT 1", r, moving); err != nil {
			return "", err
		}
	case at.After != "":
		r, err := anchor(at.After)
		if err != nil {
			return "", err
		}
		lo = r
		if hi, err = neighbour("SELECT rank FROM tasks WHERE rank > ? AND name <> ? ORDER BY rank LIMIT 1", r, moving); err != nil {
			return "", err
		}
	case at.Top:
		var err error
		if hi, err = neighbour("SELECT rank FROM tasks WHERE name <> ? ORDER BY rank LIMIT 1", moving); err != nil {
			return "", err
		}
	default:
		var err error
		if lo, err = neighbour("SELECT rank FROM tasks WHERE name <> ? ORDER BY rank DESC LIMIT 1", moving); err != nil {
			return "", err
		}
	}
	return rankBetween(lo, hi)
}

// Move puts the task, which waits, at a place in the order. It writes the
// rank of that task only, so that two moves made at once cannot leave two
// tasks with one rank (the rank is UNIQUE, and each move is one transaction).
func (s *Store) Move(ctx context.Context, name string, to Place) error {
	if err := to.check(); err != nil {
		return err
	}
	if to == (Place{}) {
		return errors.New("give a place: before a task, after a task, the top or the bottom")
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		if err := mustWait(ctx, tx, name); err != nil {
			return err
		}
		rank, err := placeRank(ctx, tx, name, to)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "UPDATE tasks SET rank = ?, updated_at = ? WHERE name = ?", rank, stamp(time.Now()), name)
		return err
	})
}

// Revise rewrites the task, which waits for a design decision or waits to be
// started (a design question is answered by revising the
// task). A nil title or body is kept. A task that waits for a design decision
// goes back to waiting in the same transaction, at the place it had in the
// queue or at "at", and its wakes are forgotten, so that the counts start
// again. A note not given yet goes too: it was for the text before, and the
// new one is where the answer is. For a task that waits, only the text
// changes, and "at" must be empty (cage task move moves it). The session and the dependencies stay.
func (s *Store) Revise(ctx context.Context, name string, title, body *string, at Place) error {
	if err := at.check(); err != nil {
		return err
	}
	if title == nil && body == nil {
		return errors.New("give a new title or a new body")
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		var t, b string
		var st State
		err := tx.QueryRowContext(ctx, "SELECT title, body, state FROM tasks WHERE name = ?", name).Scan(&t, &b, &st)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%s: %w", name, ErrNotFound)
		}
		if err != nil {
			return err
		}
		if st != Waiting && st != DesignQuestion {
			return fmt.Errorf("%s is %s: only a task that waits, or waits for a design decision, is revised: %w", name, st, ErrMove)
		}
		if title != nil {
			t = *title
		}
		if body != nil {
			b = *body
		}
		if err := CheckText(t, b); err != nil {
			return err
		}
		now := stamp(time.Now())
		if st == Waiting {
			if at != (Place{}) {
				return fmt.Errorf("%s waits: its place is changed with cage task move", name)
			}
			_, err := tx.ExecContext(ctx, "UPDATE tasks SET title = ?, body = ?, updated_at = ? WHERE name = ?", t, b, now, name)
			return err
		}
		if !canMove(st, Waiting) {
			return fmt.Errorf("%s is %s, and cannot become %s: %w", name, st, Waiting, ErrMove)
		}
		// The rank is the place it had; it is written only if asked for.
		if at == (Place{}) {
			_, err = tx.ExecContext(ctx, "UPDATE tasks SET title = ?, body = ?, state = ?, question = '', updated_at = ? WHERE name = ?", t, b, Waiting, now, name)
		} else {
			var rank string
			if rank, err = placeRank(ctx, tx, name, at); err != nil {
				return err
			}
			_, err = tx.ExecContext(ctx, "UPDATE tasks SET title = ?, body = ?, state = ?, rank = ?, question = '', updated_at = ? WHERE name = ?", t, b, Waiting, rank, now, name)
		}
		if err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, "DELETE FROM wakes WHERE task = ?", name); err != nil {
			return err
		}
		if err := dropNote(ctx, tx, name); err != nil {
			return err
		}
		return forgetReady(ctx, tx, name)
	})
}

// mustWait checks that the task is there and waits.
func mustWait(ctx context.Context, tx *sql.Tx, name string) error {
	var st State
	err := tx.QueryRowContext(ctx, "SELECT state FROM tasks WHERE name = ?", name).Scan(&st)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%s: %w", name, ErrNotFound)
	}
	if err != nil {
		return err
	}
	if st != Waiting {
		return fmt.Errorf("%s is %s: only a task that waits has a place or dependencies: %w", name, st, ErrMove)
	}
	return nil
}

// Depend adds the tasks "on" to the dependencies of the task, and takes the
// tasks "remove" off. The task must wait. A dependency that would make a
// cycle (a task that waits for itself, however far round) is refused, and
// then nothing is changed.
func (s *Store) Depend(ctx context.Context, name string, on, remove []string) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		if err := mustWait(ctx, tx, name); err != nil {
			return err
		}
		for _, d := range remove {
			if _, err := tx.ExecContext(ctx, "DELETE FROM task_deps WHERE task = ? AND dep = ?", name, d); err != nil {
				return err
			}
		}
		if err := addDeps(ctx, tx, name, on); err != nil {
			return err
		}
		return nil
	})
}

// addDeps adds dependencies of the task name, in the transaction tx.
func addDeps(ctx context.Context, tx *sql.Tx, name string, on []string) error {
	if len(on) == 0 {
		return nil
	}
	edges, err := loadEdges(ctx, tx)
	if err != nil {
		return err
	}
	for _, d := range on {
		var found int
		err := tx.QueryRowContext(ctx, "SELECT 1 FROM tasks WHERE name = ?", d).Scan(&found)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%s: %w", d, ErrNotFound)
		}
		if err != nil {
			return err
		}
		// The task would wait for d, and d for it, if d reaches the task.
		if reaches(edges, d, name) {
			return fmt.Errorf("%s cannot depend on %s: %w", name, d, ErrCycle)
		}
		if _, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO task_deps (task, dep) VALUES (?, ?)", name, d); err != nil {
			return err
		}
		edges[name] = append(edges[name], d)
	}
	return nil
}

func loadEdges(ctx context.Context, tx *sql.Tx) (map[string][]string, error) {
	rows, err := tx.QueryContext(ctx, "SELECT task, dep FROM task_deps")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	edges := map[string][]string{}
	for rows.Next() {
		var a, b string
		if err := rows.Scan(&a, &b); err != nil {
			return nil, err
		}
		edges[a] = append(edges[a], b)
	}
	return edges, rows.Err()
}

// reaches reports whether "to" is "from", or is reached from it by following
// dependencies.
func reaches(edges map[string][]string, from, to string) bool {
	seen := map[string]bool{}
	stack := []string{from}
	for len(stack) > 0 {
		n := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if n == to {
			return true
		}
		if seen[n] {
			continue
		}
		seen[n] = true
		stack = append(stack, edges[n]...)
	}
	return false
}

// listQuery reads the tasks in the order of their ranks. The position is
// the count of the tasks that wait up to and including the row.
const listQuery = "SELECT number, name, title, body, state, created_at, updated_at, " +
	"CASE WHEN state = 'waiting' THEN SUM(state = 'waiting') OVER (ORDER BY rank) ELSE 0 END, rank, session, question, starts, " +
	// The ready heads, in the same statement as the state, so that the two
	// are read as one.
	"(SELECT COALESCE(group_concat(number || ' ' || ready_head, ','), '') FROM task_pulls WHERE task = tasks.name AND ready_head <> ''), " +
	// The heads waited for CI on, the same way.
	"(SELECT COALESCE(group_concat(number || ' ' || ci_head, ','), '') FROM task_pulls WHERE task = tasks.name AND ci_head <> ''), ci_since FROM tasks"

type scanner interface{ Scan(...any) error }

func scan(r scanner) (Task, error) {
	var t Task
	var c, u string
	var rank, ready, ci, since string
	if err := r.Scan(&t.Number, &t.Name, &t.Title, &t.Body, &t.State, &c, &u, &t.Position, &rank, &t.Session, &t.Question, &t.Starts, &ready, &ci, &since); err != nil {
		return Task{}, err
	}
	var err error
	if t.CreatedAt, err = time.Parse(time.RFC3339, c); err != nil {
		return Task{}, err
	}
	if t.UpdatedAt, err = time.Parse(time.RFC3339, u); err != nil {
		return Task{}, err
	}
	t.DependsOn = []Dependency{}
	if t.ReadyHeads, err = headsOf(ready); err != nil {
		return Task{}, fmt.Errorf("ready heads: %w", err)
	}
	if t.CIHeads, err = headsOf(ci); err != nil {
		return Task{}, fmt.Errorf("heads waited for CI on: %w", err)
	}
	if since != "" {
		if t.CISince, err = time.Parse(time.RFC3339Nano, since); err != nil {
			return Task{}, err
		}
	}
	return t, nil
}

// headsOf reads heads by pull request, as "number head,number head"; none
// is nil.
func headsOf(s string) (map[int]string, error) {
	if s == "" {
		return nil, nil
	}
	out := map[int]string{}
	for _, p := range strings.Split(s, ",") {
		n, h, _ := strings.Cut(p, " ")
		k, err := strconv.Atoi(n)
		if err != nil {
			return nil, fmt.Errorf("%q: %w", p, err)
		}
		out[k] = h
	}
	return out, nil
}

// withDeps fills in what is kept of the tasks in other tables: their
// dependencies, which of them holds the extra place, the notes that wait
// for their developers, and their labels.
func (s *Store) withDeps(ctx context.Context, ts []Task) error {
	rows, err := s.db.QueryContext(ctx, "SELECT d.task, d.dep, t.state FROM task_deps d JOIN tasks t ON t.name = d.dep ORDER BY d.task, t.rank")
	if err != nil {
		return err
	}
	defer rows.Close()
	by := map[string][]Dependency{}
	for rows.Next() {
		var task string
		var d Dependency
		if err := rows.Scan(&task, &d.Name, &d.State); err != nil {
			return err
		}
		d.Lost = d.State == Closed || d.State == Cancelled
		by[task] = append(by[task], d)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for i := range ts {
		if d := by[ts[i].Name]; d != nil {
			ts[i].DependsOn = d
		}
	}
	rows.Close()
	extra, model, err := extraOf(ctx, s.db)
	if err != nil {
		return err
	}
	for i := range ts {
		if extra != "" && ts[i].Name == extra {
			ts[i].Extra, ts[i].ExtraModel = true, model
		}
	}
	notes, err := notesOf(ctx, s.db)
	if err != nil {
		return err
	}
	for i := range ts {
		ts[i].Note = notes[ts[i].Name]
	}
	return s.withLabels(ctx, ts)
}

// Get returns the task name, or ErrNotFound.
func (s *Store) Get(ctx context.Context, name string) (Task, error) {
	t, err := scan(s.db.QueryRowContext(ctx, "SELECT * FROM ("+listQuery+") WHERE name = ?", name))
	if errors.Is(err, sql.ErrNoRows) {
		return Task{}, fmt.Errorf("%s: %w", name, ErrNotFound)
	}
	if err != nil {
		return Task{}, err
	}
	ts := []Task{t}
	if err := s.withDeps(ctx, ts); err != nil {
		return Task{}, err
	}
	return ts[0], nil
}

func (s *Store) read(ctx context.Context, where string, args ...any) ([]Task, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT * FROM ("+listQuery+") "+where+" ORDER BY rank, number", args...)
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
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	return out, s.withDeps(ctx, out)
}

// List returns the tasks in the order of the queue. Each task that
// waits has its position. The reviews are not tasks.
func (s *Store) List(ctx context.Context) ([]Task, error) { return s.read(ctx, "") }

// Startable returns the tasks that may be started now, in the order of the
// queue: they wait, and every task they depend on is merged. It is what the
// dispatcher asks for. A task whose dependency ended without a
// merge is not in it.
func (s *Store) Startable(ctx context.Context) ([]Task, error) {
	ts, err := s.read(ctx, "WHERE state = 'waiting'")
	if err != nil {
		return nil, err
	}
	out := ts[:0]
	for _, t := range ts {
		if !t.Blocked() {
			out = append(out, t)
		}
	}
	return out, nil
}

// move changes the state of the task name to "to" when its state now allows
// it. The check and the change are one transaction: of two moves made at
// once, such as a cancel and a start, only the one that comes first is made.
func (s *Store) move(ctx context.Context, name string, to State, also ...func(*sql.Tx) error) error {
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
		if from == Waiting && to == Running {
			if err := mustBeStartable(ctx, tx, name); err != nil {
				return err
			}
		}
		if _, err = tx.ExecContext(ctx, "UPDATE tasks SET state = ?, updated_at = ? WHERE name = ?", to, stamp(time.Now()), name); err != nil {
			return err
		}
		if to.Ended() {
			if err := dropNote(ctx, tx, name); err != nil {
				return err
			}
		}
		for _, f := range also {
			if err := f(tx); err != nil {
				return err
			}
		}
		return nil
	})
}

// mustBeStartable checks, in the transaction of the start, that every task
// the task depends on is merged.
func mustBeStartable(ctx context.Context, tx *sql.Tx, name string) error {
	rows, err := tx.QueryContext(ctx, "SELECT d.dep, t.state FROM task_deps d JOIN tasks t ON t.name = d.dep WHERE d.task = ? AND t.state <> ? ORDER BY t.rank", name, Merged)
	if err != nil {
		return err
	}
	defer rows.Close()
	var not []string
	for rows.Next() {
		var d string
		var st State
		if err := rows.Scan(&d, &st); err != nil {
			return err
		}
		not = append(not, d+" ("+string(st)+")")
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(not) > 0 {
		return fmt.Errorf("%s depends on %s: %w", name, strings.Join(not, ", "), ErrBlocked)
	}
	return nil
}

// SetSession records the id of the developer's conversation on the task.
func (s *Store) SetSession(ctx context.Context, name, session string) error {
	if session == "" || len(session) > MaxTitle || strings.ContainsFunc(session, unicode.IsControl) {
		return errors.New("the session id is empty, too long, or has control characters")
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, "UPDATE tasks SET session = ?, updated_at = ? WHERE name = ?", session, stamp(time.Now()), name)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return fmt.Errorf("%s: %w", name, ErrNotFound)
		}
		return nil
	})
}

// Start moves the task to running: cage agent run makes it, for a task that
// waits, or one whose agent is started again.
func (s *Store) Start(ctx context.Context, name string) error {
	return s.move(ctx, name, Running, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "UPDATE tasks SET starts = starts + 1 WHERE name = ?", name); err != nil {
			return err
		}
		return forgetReady(ctx, tx, name)
	})
}

// Cancel stops the task from being started. Only a task that waits, or
// waits for a design decision (it was split or dropped), can be
// cancelled: one that was started has work, a worktree and maybe a pull
// request, which a state cannot undo.
func (s *Store) Cancel(ctx context.Context, name string) error { return s.move(ctx, name, Cancelled) }

// ForceCancel ends the task as cancelled whatever it is doing, for cage
// task cancel --force, and returns the state it was in. Its timers and the
// heads the developer ended as ready on are dropped with it, so nothing
// wakes it and the gate passes none of its heads. Stopping its developer,
// closing its pull requests and removing its worktree are the caller's: a
// task already cancelled stays so (from is Cancelled), so that a force
// cancel cut short can be run again. A merged or closed task cannot be
// cancelled.
func (s *Store) ForceCancel(ctx context.Context, name string) (from State, err error) {
	err = s.tx(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx, "SELECT state FROM tasks WHERE name = ?", name).Scan(&from)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%s: %w", name, ErrNotFound)
		}
		if err != nil {
			return err
		}
		switch from {
		case Cancelled:
			return nil
		case Merged, Closed:
			return fmt.Errorf("%s is %s, and cannot become %s: %w", name, from, Cancelled, ErrMove)
		}
		if _, err := tx.ExecContext(ctx, "UPDATE tasks SET state = ?, updated_at = ? WHERE name = ?", Cancelled, stamp(time.Now()), name); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM timers WHERE task = ?", name); err != nil {
			return err
		}
		if err := dropNote(ctx, tx, name); err != nil {
			return err
		}
		return forgetReady(ctx, tx, name)
	})
	return from, err
}

// End moves the task to merged or closed: its pull request has ended, which
// cage agent clean has read.
func (s *Store) End(ctx context.Context, name string, to State) error {
	if to != Merged && to != Closed {
		return fmt.Errorf("a task ends as %s or %s, not %s", Merged, Closed, to)
	}
	return s.move(ctx, name, to)
}

// StuckOnReview moves the task to review_stuck: cage review gave up on its
// pull request's head.
func (s *Store) StuckOnReview(ctx context.Context, name string) error {
	return s.move(ctx, name, ReviewStuck)
}

// Retry forgets the give-up of cage review that holds the task name: the task, in review_stuck, is pr_open
// again, and every open review that gave up on one of its ready heads (the
// heads of its pull requests, while it is stuck) forgets it, in one
// transaction: the store does not know which pull request is the task's,
// and a head given up on twice is retried on both. heads are the ready
// heads, in the order of their pull requests; forgot counts the give-ups
// forgotten, and none means the heads had moved already. A pull request
// with no task is retried with Reviews.Retry.
func (s *Store) Retry(ctx context.Context, name string) (heads []string, forgot int, err error) {
	return s.retry(ctx, name, true)
}

// RetryByTimer is Retry for the dispatcher's own retry, which keeps the
// task's timers: they count the retries made without the user.
func (s *Store) RetryByTimer(ctx context.Context, name string) (heads []string, forgot int, err error) {
	return s.retry(ctx, name, false)
}

// retry is Retry. The user's retry (dropTimers) starts the count of the
// automatic ones again.
func (s *Store) retry(ctx context.Context, name string, dropTimers bool) (heads []string, forgot int, err error) {
	err = s.tx(ctx, func(tx *sql.Tx) error {
		var st State
		err := tx.QueryRowContext(ctx, "SELECT state FROM tasks WHERE name = ?", name).Scan(&st)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%s: %w", name, ErrNotFound)
		}
		if err != nil {
			return err
		}
		ready, err := readyHeads(ctx, tx, name)
		if err != nil {
			return err
		}
		if st != ReviewStuck || len(ready) == 0 {
			return fmt.Errorf("%s: %w", name, ErrNotGivenUp)
		}
		now := stamp(time.Now())
		if _, err := tx.ExecContext(ctx, "UPDATE tasks SET state = ?, updated_at = ? WHERE name = ?", PROpen, now, name); err != nil {
			return err
		}
		if dropTimers {
			if _, err := tx.ExecContext(ctx, "DELETE FROM timers WHERE task = ?", name); err != nil {
				return err
			}
		}
		for _, n := range slices.Sorted(maps.Keys(ready)) {
			heads = append(heads, ready[n])
			r, err := tx.ExecContext(ctx, "UPDATE reviews SET gave_up_head = '', updated_at = ? WHERE gave_up_head = ? AND state = 'open'", now, ready[n])
			if err != nil {
				return err
			}
			k, err := r.RowsAffected()
			if err != nil {
				return err
			}
			forgot += int(k)
		}
		return nil
	})
	return heads, forgot, err
}

// readyHeads reads the task's ready heads, by pull request.
func readyHeads(ctx context.Context, tx *sql.Tx, name string) (map[int]string, error) {
	rows, err := tx.QueryContext(ctx, "SELECT number, ready_head FROM task_pulls WHERE task = ? AND ready_head <> ''", name)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out map[int]string
	for rows.Next() {
		var n int
		var h string
		if err := rows.Scan(&n, &h); err != nil {
			return nil, err
		}
		if out == nil {
			out = map[int]string{}
		}
		out[n] = h
	}
	return out, rows.Err()
}

// PROpened moves the task to pr_open: its pull request is open and no
// developer runs in it. A developer that starts again makes it running.
func (s *Store) PROpened(ctx context.Context, name string) error { return s.move(ctx, name, PROpen) }

// AskDesign moves the task to design_question, with what it waits for: the
// developer's question, or why the dispatcher stopped waking it, as Question cuts it. The counts of wakes
// are forgotten, so that they start again when the decision has been made,
// and so is the ready head: nothing of the task is ready until the
// developer ends as ready again.
func (s *Store) AskDesign(ctx context.Context, name, question string) error {
	return s.move(ctx, name, DesignQuestion, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "UPDATE tasks SET question = ? WHERE name = ?", Question(question), name); err != nil {
			return err
		}
		if err := forgetReady(ctx, tx, name); err != nil {
			return err
		}
		// A wait the developer asked for ends with the question: the
		// task is the user's now (a revise or a cancel only follows it).
		if _, err := tx.ExecContext(ctx, "DELETE FROM timers WHERE task = ?", name); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "DELETE FROM wakes WHERE task = ?", name)
		return err
	})
}

// Question is a design question as the store keeps it: trimmed, and cut to
// MaxBody bytes.
func Question(q string) string {
	q = strings.TrimSpace(q)
	if len(q) > MaxBody {
		q = strings.ToValidUTF8(q[:MaxBody], "")
	}
	return q
}

// ErrStale means a developer started on the task again since the run whose
// end was being recorded.
var ErrStale = errors.New("a developer started on the task again")

// Pull is one of a task's pull requests, as the store keeps it.
type Pull struct {
	Number int
	Branch string
	Head   string
}

// SetReadyHeads keeps the heads of pulls as those the developer of a
// started task ended as ready on, in the run that was the task's
// starts-th: if another has started since, it is ErrStale, and nothing is
// kept. They replace every ready head of before: a pull request not in
// pulls is not ready. A task that is not started is refused: its pull
// requests are not to be passed.
func (s *Store) SetReadyHeads(ctx context.Context, name string, pulls []Pull, starts int) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		var st State
		var n int
		err := tx.QueryRowContext(ctx, "SELECT state, starts FROM tasks WHERE name = ?", name).Scan(&st, &n)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%s: %w", name, ErrNotFound)
		}
		if err != nil {
			return err
		}
		if st != Running && st != PROpen {
			return fmt.Errorf("%s is %s: only a started task ends as ready: %w", name, st, ErrMove)
		}
		if n != starts {
			return fmt.Errorf("%s: %w", name, ErrStale)
		}
		if err := forgetReady(ctx, tx, name); err != nil {
			return err
		}
		for _, p := range pulls {
			if p.Number <= 0 || p.Branch == "" || p.Head == "" {
				return fmt.Errorf("%s: a ready head needs a pull request, its branch and a commit", name)
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO task_pulls (task, number, branch, ready_head) VALUES (?, ?, ?, ?)
				ON CONFLICT (task, number) DO UPDATE SET branch = excluded.branch, ready_head = excluded.ready_head`, name, p.Number, p.Branch, p.Head); err != nil {
				return err
			}
		}
		return nil
	})
}

// SetCIHeads keeps pulls' heads as those the developer waits for CI on, from
// at: it ended while CI runs. As with
// SetReadyHeads, a developer started since (starts moved) decides instead.
func (s *Store) SetCIHeads(ctx context.Context, name string, pulls []Pull, starts int, at time.Time) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		var st State
		var n int
		err := tx.QueryRowContext(ctx, "SELECT state, starts FROM tasks WHERE name = ?", name).Scan(&st, &n)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%s: %w", name, ErrNotFound)
		}
		if err != nil {
			return err
		}
		if st != Running && st != PROpen {
			return fmt.Errorf("%s is %s: only a started task waits for CI: %w", name, st, ErrMove)
		}
		if n != starts {
			return fmt.Errorf("%s: %w", name, ErrStale)
		}
		if len(pulls) == 0 {
			return fmt.Errorf("%s: waiting for CI needs a pull request", name)
		}
		if err := forgetReady(ctx, tx, name); err != nil {
			return err
		}
		for _, p := range pulls {
			if p.Number <= 0 || p.Branch == "" || p.Head == "" {
				return fmt.Errorf("%s: a head waited for CI on needs a pull request, its branch and a commit", name)
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO task_pulls (task, number, branch, ci_head) VALUES (?, ?, ?, ?)
				ON CONFLICT (task, number) DO UPDATE SET branch = excluded.branch, ci_head = excluded.ci_head`, name, p.Number, p.Branch, p.Head); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, "UPDATE tasks SET ci_since = ? WHERE name = ?", at.UTC().Format(time.RFC3339Nano), name)
		return err
	})
}

// SetCISince keeps at as since when the task waits for CI on heads its
// developer ended as ready on; the zero time is not at all. It changes
// nothing of a task whose developer ended to wait for CI (SetCIHeads has the
// time), or on which one started since the run starts.
func (s *Store) SetCISince(ctx context.Context, name string, starts int, at time.Time) error {
	since := ""
	if !at.IsZero() {
		since = at.UTC().Format(time.RFC3339Nano)
	}
	_, err := s.db.ExecContext(ctx, `UPDATE tasks SET ci_since = ? WHERE name = ? AND starts = ?
		AND NOT EXISTS (SELECT 1 FROM task_pulls WHERE task = tasks.name AND ci_head <> '')`, since, name, starts)
	return err
}

// SawPulls keeps pulls as pull requests of the task that were seen open,
// so that the task's end can read them after their branches are gone. Each must be of one of the task's
// branches. Their ready heads are not touched, and their heads are not
// kept, but for one of the branch of before stacks: the ready head form 16
// kept as number 0 becomes its own.
func (s *Store) SawPulls(ctx context.Context, name string, pulls []Pull) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM tasks WHERE name = ?", name).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			return fmt.Errorf("%s: %w", name, ErrNotFound)
		}
		for _, p := range pulls {
			if p.Number <= 0 || !agent.IsTaskBranch(name, p.Branch) {
				return fmt.Errorf("%s: pull request #%d of %q is not the task's", name, p.Number, p.Branch)
			}
			ready := ""
			if p.Branch == oldBranchPrefix+name {
				err := tx.QueryRowContext(ctx, "DELETE FROM task_pulls WHERE task = ? AND number = 0 RETURNING ready_head", name).Scan(&ready)
				if err != nil && !errors.Is(err, sql.ErrNoRows) {
					return err
				}
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO task_pulls (task, number, branch, ready_head) VALUES (?, ?, ?, ?)
				ON CONFLICT (task, number) DO UPDATE SET branch = excluded.branch,
					ready_head = CASE WHEN excluded.ready_head <> '' THEN excluded.ready_head ELSE ready_head END`, name, p.Number, p.Branch, ready); err != nil {
				return err
			}
		}
		return nil
	})
}

// Pulls returns the task's pull requests that were seen open or ended as
// ready, in the order of their numbers, or ErrNotFound. Head is the ready
// head, empty if the pull request is not ready. The ready head form 16 kept
// as number 0 is not one: its pull request is not known.
func (s *Store) Pulls(ctx context.Context, name string) ([]Pull, error) {
	var out []Pull
	err := s.tx(ctx, func(tx *sql.Tx) error {
		out = nil
		var n int
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM tasks WHERE name = ?", name).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			return fmt.Errorf("%s: %w", name, ErrNotFound)
		}
		rows, err := tx.QueryContext(ctx, "SELECT number, branch, ready_head FROM task_pulls WHERE task = ? AND number > 0 ORDER BY number", name)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var p Pull
			if err := rows.Scan(&p.Number, &p.Branch, &p.Head); err != nil {
				return err
			}
			out = append(out, p)
		}
		return rows.Err()
	})
	return out, err
}

// ErrNotGivenUp means cage review has not given up on the head: not at
// all, or on another head since.
var ErrNotGivenUp = errors.New("cage review has not given up on that head")

// ForgetReadyHead forgets the task's ready heads: its developer works again.
func (s *Store) ForgetReadyHead(ctx context.Context, name string) error {
	return s.tx(ctx, func(tx *sql.Tx) error { return forgetReady(ctx, tx, name) })
}

// forgetReady forgets every ready head of the task, and every head waited
// for CI on: what the developer's last end said. It keeps the branches.
func forgetReady(ctx context.Context, tx *sql.Tx, name string) error {
	if _, err := tx.ExecContext(ctx, "UPDATE task_pulls SET ready_head = '', ci_head = '' WHERE task = ? AND (ready_head <> '' OR ci_head <> '')", name); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, "UPDATE tasks SET ci_since = '' WHERE name = ? AND ci_since <> ''", name)
	return err
}

// WakeCount is what the store keeps of the wakes of a task's developer:
// one count per task, not per cause.
type WakeCount struct {
	// N is how many times the developer was woken over the task's life,
	// until the task goes to a design question.
	N int
	// Head is the head commit at the last wake in which the developer ran;
	// empty if not known, or forgotten. Empty matches no head.
	Head string
	// Stopped is set when the developer's last run was cut off: cage paused
	// it, or stopped it at cage's stop, or the usage limit of the extra
	// place's model was used up. The next wake goes on with that run, and
	// is not a new one.
	Stopped bool
}

// ForgetWakeHead forgets the head commit of the task's last wake, and keeps
// its count: the task is someone else's turn now, so a later turn of the
// developer on the same head is a new event, not a developer that ended
// without a push.
//
// It forgets a run cage stopped too: the developer's next turn is new work,
// not that run to go on with.
func (s *Store) ForgetWakeHead(ctx context.Context, name string) error {
	_, err := s.db.ExecContext(ctx, "UPDATE wakes SET head = '', stopped = 0 WHERE task = ? AND (head != '' OR stopped != 0)", name)
	return err
}

// Wakes returns how many times the dispatcher has woken the task's
// developer, and at which head commit it did last. It is
// the store's, not the dispatcher's memory, so that a restart loses nothing.
func (s *Store) Wakes(ctx context.Context, name string) (WakeCount, error) {
	var w WakeCount
	err := s.db.QueryRowContext(ctx, "SELECT n, head, stopped FROM wakes WHERE task = ?", name).Scan(&w.N, &w.Head, &w.Stopped)
	if errors.Is(err, sql.ErrNoRows) {
		return WakeCount{}, nil
	}
	return w, err
}

// RecordWake counts one more wake of the task's developer, in which it ran,
// and keeps the head commit it was at (empty if not known). A wake that goes
// on with a run cage stopped is not counted: it forgets the stop instead.
//
// A wake that is not counted (CI passed on the heads the developer waited
// on) keeps the count as it is, as a wake
// that goes on with a stopped run does.
func (s *Store) RecordWake(ctx context.Context, name, head string, counted bool) error {
	c := 0
	if counted {
		c = 1
	}
	return s.countWake(ctx, name, "INSERT INTO wakes (task, n, head) VALUES (?, ?, ?) ON CONFLICT (task) DO UPDATE SET n = n + CASE WHEN stopped = 1 THEN 0 ELSE excluded.n END, head = excluded.head, stopped = 0", name, c, head)
}

// RecordStopped keeps that the task's developer's last run was cut off
// (WakeCount.Stopped): its end said nothing of the task, and the next wake
// goes on with it. It must come after RecordWake of that run's wake, which
// forgets a stop: the actor waits for that (dispatch.Wake.Recorded).
func (s *Store) RecordStopped(ctx context.Context, name string) error {
	return s.countWake(ctx, name, "INSERT INTO wakes (task, n, stopped) VALUES (?, 0, 1) ON CONFLICT (task) DO UPDATE SET stopped = 1", name)
}

// RecordWakeNotStarted counts one more wake of the task's developer, in which
// it did not run (it ended before it took the task). The head of the last
// wake in which it ran is kept: this one could not have pushed.
func (s *Store) RecordWakeNotStarted(ctx context.Context, name string) error {
	return s.countWake(ctx, name, "INSERT INTO wakes (task, n) VALUES (?, 1) ON CONFLICT (task) DO UPDATE SET n = n + 1", name)
}

func (s *Store) countWake(ctx context.Context, name, q string, args ...any) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM tasks WHERE name = ?", name).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			return fmt.Errorf("%s: %w", name, ErrNotFound)
		}
		_, err := tx.ExecContext(ctx, q, args...)
		return err
	})
}
