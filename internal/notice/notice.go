// Package notice is the file where cage puts what the user (the operator)
// has to be told: a design question, a review that gave up, a planner that
// says the goals are reached, is stopped or asks for something (cage dispatch), a pull request
// that waits for the user's review (cage gate and cage review), a reminder
// the operator set (cage remind), a promise that nothing carries on (cage
// promise). The operator reads
// it with cage notices, and with --next or --follow gets each new one at once, where
// the log is only read at a fixed interval.
//
// The file is JSON lines, appended to by several processes (or, under cage
// up, goroutines of one) and read by any number. A writer holds a lock on
// notices.jsonl.lock, beside it, for its write: the writes, and the
// rotations, take turns. It is kept small: past MaxSize it becomes
// notices.jsonl.1, and the one before that is dropped.
package notice

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
)

// File is the file's name, in the project's state directory.
const File = "notices.jsonl"

// MaxSize is the size past which the file is rotated. Notices are rare and
// short, so this holds thousands of them.
const MaxSize = 1 << 20

// MaxText is the longest text a notice keeps, in bytes.
const MaxText = 32 << 10

// Kind says what the notice is about, for a reader who acts on it.
type Kind string

const (
	DesignQuestion Kind = "design_question"
	ReviewStuck    Kind = "review_stuck"
	GoalsReached   Kind = "goals_reached"
	PlannerStopped Kind = "planner_stopped"
	// PlannerAsk is what the planner asks of the operator or the user: its
	// Text is the ask alone, which the planner is shown again.
	PlannerAsk Kind = "planner_ask"
	// UserReview is a pull request that waits for the user to review or
	// approve its head.
	UserReview Kind = "user_review"
	// TaskBlocked is a task that waits on one that ended without being
	// merged, a cancelled one too: it does not start until the user changes what it waits on.
	TaskBlocked Kind = "task_blocked"
	// Reminder is what the operator asked to be told at a time, or when a
	// task has ended (cage remind).
	Reminder Kind = "reminder"
	// TaskStalled is a task that has stayed as it is for long: its
	// developer runs on, nobody has brought it on, or it could start and
	// others of its goal wait behind it.
	TaskStalled Kind = "task_stalled"
	// GoalTasks is a goal with many tasks, or far more than planned. The
	// notice's task is the goal's name.
	GoalTasks Kind = "goal_tasks"
	// PromiseAdrift is an open promise (cage promise) that nothing carries
	// on: no goal takes it, or its tasks all ended and not all merged.
	PromiseAdrift Kind = "promise_adrift"
	// ReleaseMerged is tagpr's release pull request that merged.
	ReleaseMerged Kind = "release_merged"
)

// Notice is one line of the file.
type Notice struct {
	Time time.Time `json:"time"`
	Task string    `json:"task"`
	Kind Kind      `json:"kind"`
	Text string    `json:"text"`
	// Key, when set, names what the notice is about (a pull request's
	// head), for WriteOnce: a notice with the same key is written once.
	Key string `json:"key,omitempty"`
}

// HeadKey ends the Key of a notice about the head of a pull request.
func HeadKey(repo string, n int, head string) string {
	return fmt.Sprintf(" %s#%d@%s", strings.ToLower(repo), n, head)
}

// Line is the notice as one line, for a person or a background command to read: the
// time, the kind, the task, and the text with its line breaks folded and
// its control characters replaced.
func (n Notice) Line() string {
	return fmt.Sprintf("%s %s %s: %s", n.Time.Local().Format(time.RFC3339), oneLine(string(n.Kind)), oneLine(n.Task), oneLine(n.Text))
}

// oneLine is s on one line, for a terminal: its line breaks folded, and
// every other control character replaced. The text is an agent's, or a
// pull request's: an escape sequence in it would rewrite the screen of
// whoever reads the notices.
func oneLine(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return '?'
	}, strings.Join(strings.Fields(s), " "))
}

// Cursor points at one notice in the file: its time, and which of the
// notices with that time (in file order, from 1) it is, so that notices
// written in the same instant tell apart. The zero Cursor is before all.
// Notices are told apart by time: cage writes them with Write, whose times
// rise in file order across processes, so a reader that holds a cursor sees
// each later one.
type Cursor struct {
	Time time.Time
	N    int
}

// String is the cursor as one word that ParseCursor reads back, safe in a
// shell: the time in UTC with nanoseconds, an underscore, the number.
func (c Cursor) String() string {
	return c.Time.UTC().Format(time.RFC3339Nano) + "_" + strconv.Itoa(c.N)
}

// ParseCursor reads what Cursor.String wrote.
func ParseCursor(s string) (Cursor, error) {
	i := strings.LastIndexByte(s, '_')
	if i < 0 {
		return Cursor{}, fmt.Errorf("cursor %q: want TIME_NUMBER, as cage notices --next prints it", s)
	}
	t, err := time.Parse(time.RFC3339Nano, s[:i])
	if err != nil {
		return Cursor{}, fmt.Errorf("cursor %q: %w", s, err)
	}
	n, err := strconv.Atoi(s[i+1:])
	if err != nil || n < 1 {
		return Cursor{}, fmt.Errorf("cursor %q: the number after _ must be 1 or more", s)
	}
	return Cursor{Time: t, N: n}, nil
}

// after reports whether c is after o.
func (c Cursor) after(o Cursor) bool {
	if !c.Time.Equal(o.Time) {
		return c.Time.After(o.Time)
	}
	return c.N > o.N
}

// Stamped is a notice with its cursor.
type Stamped struct {
	Notice
	Cursor Cursor
}

// Stamp gives each of the notices (oldest first, as Read returns them) its
// cursor.
func Stamp(ns []Notice) []Stamped {
	seen := map[int64]int{}
	out := make([]Stamped, len(ns))
	for i, n := range ns {
		k := n.Time.UnixNano()
		seen[k]++
		out[i] = Stamped{Notice: n, Cursor: Cursor{Time: n.Time, N: seen[k]}}
	}
	return out
}

// After returns the stamped notices whose cursor is after c, in order.
func After(all []Stamped, c Cursor) []Stamped {
	var out []Stamped
	for _, s := range all {
		if s.Cursor.after(c) {
			out = append(out, s)
		}
	}
	return out
}

// Last returns the cursor of the newest notice at path: the point from
// which cage notices --next waits when it is given none. A file with no
// notice gives the zero Cursor.
func Last(path string) (Cursor, error) {
	ns, err := Read(path, time.Time{})
	if err != nil {
		return Cursor{}, err
	}
	var last Cursor
	for _, s := range Stamp(ns) {
		if s.Cursor.after(last) {
			last = s.Cursor
		}
	}
	return last, nil
}

// Append writes n at the end of the file at path, rotating it first when it
// is past MaxSize. The record goes out in one write to a file opened for
// appending, so that a reader never sees half a line. It keeps n.Time: it
// is for tests and imports; cage writes with Write.
func Append(path string, n Notice) error {
	unlock, err := lock(path)
	if err != nil {
		return err
	}
	defer unlock()
	return appendLocked(path, n)
}

// Write appends n to the file at path with its time set to now(), taken
// under the lock of the write: notices written at once, from goroutines or
// processes, land in the file in the order of their times. A time never
// goes back: when now() is before the last notice in the file (a clock
// behind, or gone back), the notice takes that notice's time, and so the
// same instant. A reader that holds a cursor never misses one.
func Write(path string, now func() time.Time, n Notice) error {
	_, err := write(path, now, n, false)
	return err
}

// WriteOnce writes n as Write does, unless a notice with n's Key is in the
// file already (or in the rotated one): it reports whether it wrote. The
// file is read under the lock, so two writers at once, in any process,
// write it once, and a restarted one does not write it again.
func WriteOnce(path string, now func() time.Time, n Notice) (bool, error) {
	if n.Key == "" {
		return false, errors.New("notice: WriteOnce needs a key")
	}
	return write(path, now, n, true)
}

func write(path string, now func() time.Time, n Notice, once bool) (bool, error) {
	unlock, err := lock(path)
	if err != nil {
		return false, err
	}
	defer unlock()
	ns, err := Read(path, time.Time{})
	if err != nil {
		return false, err
	}
	var last time.Time
	for _, o := range ns {
		if once && o.Key == n.Key {
			return false, nil
		}
		if o.Time.After(last) {
			last = o.Time
		}
	}
	n.Time = now()
	if n.Time.Before(last) {
		n.Time = last
	}
	if err := appendLocked(path, n); err != nil {
		return false, err
	}
	return true, nil
}

// lock takes the lock of the file at path: an flock on path.lock, which
// rotation leaves where it is. The flock is per open file, so goroutines of
// one process take turns as processes do. It returns the unlock.
func lock(path string) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path+".lock", os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		f.Close()
		return nil, fmt.Errorf("notice: lock %s.lock: %w", path, err)
	}
	return func() { f.Close() }, nil
}

func appendLocked(path string, n Notice) error {
	// A line is read back with a bounded buffer: a text longer than this
	// (a question that quotes a log) is cut.
	if len(n.Text) > MaxText {
		n.Text = strings.ToValidUTF8(n.Text[:MaxText], "") + " [cut]"
	}
	b, err := json.Marshal(n)
	if err != nil {
		return err
	}
	if fi, err := os.Stat(path); err == nil && fi.Size() >= MaxSize {
		// A failed rotation is no reason to lose the notice: the file just
		// grows until the next try.
		_ = os.Rename(path, path+".1")
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	// A write cut short (a crash, a full disk) leaves a line without its
	// end: the notice starts a line of its own, or Read would take the two
	// for one line that is no notice, and skip both.
	if fi, err := f.Stat(); err == nil && fi.Size() > 0 {
		last := make([]byte, 1)
		if _, err := f.ReadAt(last, fi.Size()-1); err == nil && last[0] != '\n' {
			b = append([]byte{'\n'}, b...)
		}
	}
	if _, err := f.Write(append(b, '\n')); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// Read returns the notices at path (the rotated file's first), oldest first,
// whose time is not before since. A missing file holds none; a line that is
// not a notice (a write cut short by a crash) is skipped.
func Read(path string, since time.Time) ([]Notice, error) {
	var out []Notice
	for _, p := range []string{path + ".1", path} {
		f, err := os.Open(p)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(nil, 1<<20)
		for sc.Scan() {
			var n Notice
			if json.Unmarshal(sc.Bytes(), &n) == nil && !n.Time.Before(since) {
				out = append(out, n)
			}
		}
		err = sc.Err()
		f.Close()
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Follower reads what is appended to the file after it was made.
type Follower struct {
	path string
	ino  uint64
	off  int64
	buf  []byte
}

// Follow starts at the end of the file, or at its start if fromStart is
// true; a notice written after Follow is always seen. At the end means after
// the last whole line: a line that is being written is not cut in two.
func Follow(path string, fromStart bool) *Follower {
	f := &Follower{path: path}
	if fi, err := os.Stat(path); err == nil {
		f.ino = inode(fi)
		if !fromStart {
			f.off = fi.Size()
			if b, err := os.ReadFile(path); err == nil {
				f.off = int64(bytes.LastIndexByte(b, '\n') + 1)
			}
		}
	}
	return f
}

// Next returns the notices appended since the last call. A file that was
// rotated is read to its end where it is now (path.1), then the new one from
// its start; one that was removed is read again from its start.
func (f *Follower) Next() ([]Notice, error) {
	fi, err := os.Stat(f.path)
	if errors.Is(err, fs.ErrNotExist) {
		f.ino, f.off, f.buf = 0, 0, nil
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Notice
	if ino := inode(fi); ino != f.ino || fi.Size() < f.off {
		if old, err := os.Stat(f.path + ".1"); err == nil && f.ino != 0 && inode(old) == f.ino {
			if err := f.read(f.path+".1", old.Size()); err != nil {
				return nil, err
			}
			out = f.lines()
		}
		f.ino, f.off, f.buf = ino, 0, nil
	}
	if err := f.read(f.path, fi.Size()); err != nil {
		return nil, err
	}
	return append(out, f.lines()...), nil
}

// read adds what is in the file from the offset to size to the buffer.
func (f *Follower) read(path string, size int64) error {
	if size <= f.off {
		return nil
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	data := make([]byte, size-f.off)
	n, err := file.ReadAt(data, f.off)
	if err != nil && n == 0 {
		return err
	}
	f.off += int64(n)
	f.buf = append(f.buf, data[:n]...)
	return nil
}

// lines takes the whole lines out of the buffer.
func (f *Follower) lines() []Notice {
	var out []Notice
	for {
		i := bytes.IndexByte(f.buf, '\n')
		if i < 0 {
			return out
		}
		var n Notice
		if json.Unmarshal(f.buf[:i], &n) == nil {
			out = append(out, n)
		}
		f.buf = f.buf[i+1:]
	}
}

func inode(fi fs.FileInfo) uint64 {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return uint64(st.Ino)
	}
	return 0
}
