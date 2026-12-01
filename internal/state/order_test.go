package state

import (
	"database/sql"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/yagihash/cage/internal/agent"
)

func names(ts []Task) []string {
	var out []string
	for _, t := range ts {
		out = append(out, t.Name)
	}
	return out
}

func addN(t *testing.T, s *Store, n int) []string {
	t.Helper()
	var out []string
	for i := range n {
		tk, err := s.Add(ctx, "t"+strconv.Itoa(i), "")
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, tk.Name)
	}
	return out
}

func wantOrder(t *testing.T, s *Store, want ...string) {
	t.Helper()
	all, err := s.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := names(all)
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("order %v, want %v", got, want)
	}
}

// ADR-039 (1), (2): a new task is at the bottom; moves are relative; the
// position counts the tasks that wait.
func TestOrderAndMoves(t *testing.T) {
	s, _, _ := open(t)
	n := addN(t, s, 4) // n[0..3]
	wantOrder(t, s, n...)
	all, _ := s.List(ctx)
	for i, tk := range all {
		if tk.Position != i+1 {
			t.Errorf("%s has position %d, want %d", tk.Name, tk.Position, i+1)
		}
	}
	mv := func(name string, p Place) {
		t.Helper()
		if err := s.Move(ctx, name, p); err != nil {
			t.Fatal(err)
		}
	}
	mv(n[3], Place{Top: true})
	wantOrder(t, s, n[3], n[0], n[1], n[2])
	mv(n[3], Place{Bottom: true})
	wantOrder(t, s, n[0], n[1], n[2], n[3])
	mv(n[2], Place{Before: n[0]})
	wantOrder(t, s, n[2], n[0], n[1], n[3])
	mv(n[2], Place{After: n[1]})
	wantOrder(t, s, n[0], n[1], n[2], n[3])
	mv(n[0], Place{After: n[2]})
	wantOrder(t, s, n[1], n[2], n[0], n[3])
	// Moving to where it is changes nothing.
	mv(n[1], Place{Top: true})
	mv(n[3], Place{Bottom: true})
	wantOrder(t, s, n[1], n[2], n[0], n[3])

	// Moving a task writes its own rank only.
	before := ranks(t, s)
	mv(n[3], Place{Before: n[2]})
	after := ranks(t, s)
	for _, name := range n {
		if name != n[3] && before[name] != after[name] {
			t.Errorf("moving %s changed the rank of %s", n[3], name)
		}
	}

	// A task that does not wait leaves the position count.
	if err := s.Cancel(ctx, n[1]); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Get(ctx, n[1])
	if got.Position != 0 {
		t.Errorf("a cancelled task has position %d", got.Position)
	}
	got, _ = s.Get(ctx, n[3])
	if got.Position != 1 {
		t.Errorf("%s has position %d after the one before it was cancelled, want 1", n[3], got.Position)
	}
	// Placing is only among tasks that wait.
	if err := s.Move(ctx, n[1], Place{Top: true}); !errors.Is(err, ErrMove) {
		t.Errorf("moving a cancelled task: %v", err)
	}
	if err := s.Move(ctx, n[0], Place{Before: n[1]}); !errors.Is(err, ErrMove) {
		t.Errorf("placing against a cancelled task: %v", err)
	}
	if err := s.Move(ctx, n[0], Place{Before: n[0]}); err == nil {
		t.Error("a task was placed against itself")
	}
	if err := s.Move(ctx, n[0], Place{Before: "00099-brave-otter"}); !errors.Is(err, ErrNotFound) {
		t.Errorf("placing against nothing: %v", err)
	}
	if err := s.Move(ctx, n[0], Place{}); err == nil {
		t.Error("a move without a place was taken")
	}
	if err := s.Move(ctx, n[0], Place{Top: true, Bottom: true}); err == nil {
		t.Error("two places were taken")
	}
}

func ranks(t *testing.T, s *Store) map[string]string {
	t.Helper()
	rows, err := s.db.Query("SELECT name, rank FROM tasks")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var n, r string
		rows.Scan(&n, &r)
		out[n] = r
	}
	return out
}

func TestAddAtAPlace(t *testing.T) {
	s, _, _ := open(t)
	n := addN(t, s, 2)
	add := func(p Place) string {
		t.Helper()
		tk, err := s.AddAt(ctx, "x", "", p, nil)
		if err != nil {
			t.Fatal(err)
		}
		return tk.Name
	}
	top := add(Place{Top: true})
	mid := add(Place{After: n[0]})
	first := add(Place{Before: top})
	wantOrder(t, s, first, top, n[0], mid, n[1])
	if _, err := s.AddAt(ctx, "x", "", Place{Before: "00099-brave-otter"}, nil); !errors.Is(err, ErrNotFound) {
		t.Errorf("a place against nothing: %v", err)
	}
	// A refused add leaves no task.
	all, _ := s.List(ctx)
	if len(all) != 5 {
		t.Errorf("%d tasks, want 5", len(all))
	}
	got, _ := s.Get(ctx, first)
	if got.Position != 1 {
		t.Errorf("position %d", got.Position)
	}
}

// The helper of TestTwoProcessesMove: it moves tasks at random, with the
// seed it is given, as cage task move would.
func moveHelper(dir string) {
	s, err := Open(filepath.Join(dir, "state"), filepath.Join(dir, "state", "tasks"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer s.Close()
	seed, _ := strconv.Atoi(os.Getenv("CAGE_TASK_MOVE_SEED"))
	rng := rand.New(rand.NewSource(int64(seed)))
	const n = 12
	for range 60 {
		a, b := agent.TaskName(rng.Intn(n)+1), agent.TaskName(rng.Intn(n)+1)
		var p Place
		switch rng.Intn(4) {
		case 0:
			p.Before = b
		case 1:
			p.After = b
		case 2:
			p.Top = true
		default:
			p.Bottom = true
		}
		// Placing against itself is refused; that is fine here.
		if err := s.Move(ctx, a, p); err != nil && a != b {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
}

func checkRanksAreOne(t *testing.T, s *Store, want int) {
	t.Helper()
	var n, d int
	if err := s.db.QueryRow("SELECT COUNT(*), COUNT(DISTINCT rank) FROM tasks").Scan(&n, &d); err != nil {
		t.Fatal(err)
	}
	if n != want || d != n {
		t.Fatalf("%d tasks have %d ranks, want %d tasks with a rank each", n, d, want)
	}
	all, _ := s.List(ctx)
	for i, tk := range all {
		if tk.Position != i+1 {
			t.Fatalf("the %dth task has position %d", i+1, tk.Position)
		}
	}
}

// ADR-039 (5): moves from several processes at once never leave two tasks
// with one rank.
func TestTwoProcessesMove(t *testing.T) {
	root := t.TempDir()
	state, claims := filepath.Join(root, "state"), filepath.Join(root, "state", "tasks")
	s, err := Open(state, claims)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	addN(t, s, 12)
	var cmds []*exec.Cmd
	for i := range 4 {
		cmd := exec.Command(os.Args[0])
		cmd.Env = append(os.Environ(), "CAGE_TASK_MOVE_HELPER="+root, "CAGE_TASK_MOVE_SEED="+strconv.Itoa(i+1))
		cmd.Stderr = os.Stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		cmds = append(cmds, cmd)
	}
	for i, c := range cmds {
		if err := c.Wait(); err != nil {
			t.Fatalf("process %d: %v", i, err)
		}
	}
	checkRanksAreOne(t, s, 12)
}

// ADR-039 (5): the same in one process, each goroutine with its own handle,
// moving and adding together.
func TestHandlesMoveAndAddAtOnce(t *testing.T) {
	s, state, claims := open(t)
	n := addN(t, s, 6)
	var wg sync.WaitGroup
	for w := range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			h, err := Open(state, claims)
			if err != nil {
				t.Error(err)
				return
			}
			defer h.Close()
			rng := rand.New(rand.NewSource(int64(w)))
			for range 30 {
				switch rng.Intn(3) {
				case 0:
					_, err = h.AddAt(ctx, "x", "", Place{Before: n[rng.Intn(len(n))]}, nil)
				case 1:
					// Both go to the same place.
					err = h.Move(ctx, n[w%len(n)], Place{After: n[(w+1)%len(n)]})
				default:
					p := Place{Top: true}
					if rng.Intn(2) == 0 {
						p = Place{Bottom: true}
					}
					err = h.Move(ctx, n[rng.Intn(len(n))], p)
				}
				if err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	wg.Wait()
	var total int
	s.db.QueryRow("SELECT COUNT(*) FROM tasks").Scan(&total)
	checkRanksAreOne(t, s, total)
}

// ADR-039 (1), ADR-044 (1): a store made by ADR-036 (form 1), ADR-037 (form
// 2, with the wakes) ADR-039 (form 3, with the order) or ADR-037 (form 4, with the session, form 5, with the kind) is taken to form 7 (one count of wakes per task, with its head):
// the tasks have ranks in the order of their numbers, the tasks whose title
// is a review's are review tasks and have left the order (and any
// dependency), none changes state, and the store goes on as before.
func TestUpgradeToKindsFromForm1(t *testing.T) { testUpgrade(t, 1) }

func TestUpgradeToKindsFromForm2(t *testing.T) { testUpgrade(t, 2) }

func TestUpgradeToKindsFromForm3(t *testing.T) { testUpgrade(t, 3) }

func TestUpgradeToKindsFromForm4(t *testing.T) { testUpgrade(t, 4) }

func testUpgrade(t *testing.T, form int) {
	root := t.TempDir()
	state := filepath.Join(root, "state")
	if err := os.MkdirAll(state, 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+filepath.Join(state, DBFile))
	if err != nil {
		t.Fatal(err)
	}
	stmts := []string{`CREATE TABLE tasks (
			number     INTEGER PRIMARY KEY AUTOINCREMENT,
			name       TEXT NOT NULL UNIQUE,
			title      TEXT NOT NULL,
			body       TEXT NOT NULL,
			state      TEXT NOT NULL,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)`}
	if form >= 3 {
		stmts = append(stmts, "ALTER TABLE tasks ADD COLUMN rank TEXT NOT NULL DEFAULT ''")
	}
	if form >= 4 {
		stmts = append(stmts, "ALTER TABLE tasks ADD COLUMN session TEXT NOT NULL DEFAULT ''")
	}
	// Numbers with a gap, and states of every kind. Tasks 2 and 4 are the
	// reviews of pull requests, as cage review made them (ADR-038).
	sts := map[int]State{1: Merged, 2: Running, 4: Waiting, 5: Cancelled, 7: Waiting}
	titles := map[int]string{2: ReviewTitlePrefix + "o/r#2", 4: ReviewTitlePrefix + "o/r#4"}
	rank := ""
	for _, n := range []int{1, 2, 4, 5, 7} {
		title := titles[n]
		if title == "" {
			title = fmt.Sprintf("old %d", n)
		}
		cols, rk := "", ""
		if form >= 3 {
			rank, _ = rankBetween(rank, "")
			cols, rk = ", rank", ", '"+rank+"'"
		}
		stmts = append(stmts, fmt.Sprintf("INSERT INTO tasks (number, name, title, body, state, created_at, updated_at%s) VALUES (%d, '%s', '%s', '', '%s', '2026-11-29T00:00:00Z', '2026-11-29T00:00:00Z'%s)", cols, n, agent.TaskName(n), title, sts[n], rk))
	}
	if form >= 2 {
		stmts = append(stmts, `CREATE TABLE wakes (
			task  TEXT NOT NULL REFERENCES tasks(name),
			cause TEXT NOT NULL,
			n     INTEGER NOT NULL,
			PRIMARY KEY (task, cause)
		)`, fmt.Sprintf("INSERT INTO wakes VALUES ('%s', 'ci', 2)", agent.TaskName(7)))
	}
	if form >= 3 {
		stmts = append(stmts, "CREATE UNIQUE INDEX tasks_rank ON tasks (rank)",
			`CREATE TABLE task_deps (
				task TEXT NOT NULL REFERENCES tasks(name),
				dep  TEXT NOT NULL REFERENCES tasks(name),
				PRIMARY KEY (task, dep),
				CHECK (task <> dep)
			)`,
			fmt.Sprintf("INSERT INTO task_deps VALUES ('%s', '%s')", agent.TaskName(7), agent.TaskName(1)),
			fmt.Sprintf("INSERT INTO task_deps VALUES ('%s', '%s')", agent.TaskName(7), agent.TaskName(4)))
	}
	stmts = append(stmts, "PRAGMA user_version = "+strconv.Itoa(form))
	for _, q := range stmts {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()

	s, err := Open(state, filepath.Join(state, "tasks"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	wantOrder(t, s, agent.TaskName(1), agent.TaskName(5), agent.TaskName(7))
	all, _ := s.ListAll(ctx)
	if len(all) != 3 {
		t.Fatalf("%d tasks after the upgrade", len(all))
	}
	for _, tk := range all {
		if tk.State != sts[tk.Number] {
			t.Errorf("%s is %s, was %s", tk.Name, tk.State, sts[tk.Number])
		}
		if tk.Kind != Dev {
			t.Errorf("%s is %s", tk.Name, tk.Kind)
		}
	}
	// The review tasks are the review queue's rows now, with their names
	// (ADR-062).
	rows, err := s.Reviews().List(ctx, true)
	if err != nil || len(rows) != 2 || rows[0].Name != agent.TaskName(4) && rows[1].Name != agent.TaskName(4) {
		t.Errorf("reviews %+v, %v", rows, err)
	}
	if r, ok, _ := s.Reviews().Of(ctx, "o/r", 2); !ok || r.Name != agent.TaskName(2) {
		t.Errorf("review of #2: %+v", r)
	}
	// The waiting review task is not one that a developer is given.
	if st, err := s.Startable(ctx); err != nil || len(st) != 1 || st[0].Name != agent.TaskName(7) {
		t.Errorf("startable %v, %v", names(st), err)
	}
	if seven, _ := s.Get(ctx, agent.TaskName(7)); seven.Position != 1 || len(seven.DependsOn) != 1 && form >= 3 {
		t.Errorf("task 7 %+v", seven)
	}
	// The wakes are there: kept from form 2, made new from form 1.
	if form >= 2 {
		if w, err := s.Wakes(ctx, agent.TaskName(7)); err != nil || w != (WakeCount{N: 2}) {
			t.Errorf("wakes after the upgrade: %v, %v", w, err)
		}
	}
	if err := s.RecordWake(ctx, agent.TaskName(7), "abc"); err != nil {
		t.Errorf("wakes after the upgrade: %v", err)
	}
	var v int
	s.db.QueryRow("PRAGMA user_version").Scan(&v)
	if v != schemaVersion {
		t.Errorf("form %d, want %d", v, schemaVersion)
	}
	// The rank is UNIQUE among the dev tasks in the database, not only by
	// the code's care; the review tasks have none.
	if _, err := s.db.Exec("UPDATE tasks SET rank = (SELECT rank FROM tasks WHERE number = 1) WHERE number = 5"); err == nil {
		t.Error("two tasks were given one rank")
	}
	// Numbers go on, the new task is at the bottom, and it can be moved.
	tk, err := s.Add(ctx, "new", "")
	if err != nil || tk.Number != 8 || tk.Position != 2 || tk.Kind != Dev {
		t.Fatalf("add: %+v %v", tk, err)
	}
	if err := s.Move(ctx, tk.Name, Place{Before: agent.TaskName(7)}); err != nil {
		t.Fatal(err)
	}
	wantOrder(t, s, agent.TaskName(1), agent.TaskName(5), tk.Name, agent.TaskName(7))
	// Opening again changes nothing.
	s.Close()
	s2, err := Open(state, filepath.Join(state, "tasks"))
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	wantOrder(t, s2, agent.TaskName(1), agent.TaskName(5), tk.Name, agent.TaskName(7))
}

// ADR-044 (2): a review task is added started and is not in the order: it
// has no position, cannot be moved or depended on, has no dependency, and
// the dispatcher's calls never return it. It shares the numbers with the dev
// tasks.
func TestReviewTasksAreApartFromTheOrder(t *testing.T) {
	s, _, _ := open(t)
	d1, _ := s.Add(ctx, "dev 1", "")
	r, err := s.AddReview(ctx, ReviewTitlePrefix+"o/r#1", "")
	if err != nil {
		t.Fatal(err)
	}
	d2, _ := s.Add(ctx, "dev 2", "")
	if r.Kind != Review || r.State != Running || r.Position != 0 || r.Number != 2 || d2.Number != 3 || d2.Position != 2 {
		t.Errorf("review %+v, dev %+v", r, d2)
	}
	if _, err := s.AddReview(ctx, "not a review's title", ""); err == nil {
		t.Error("a review task was added with a title that is not a review's")
	}
	if err := s.Move(ctx, r.Name, Place{Top: true}); !errors.Is(err, ErrKind) {
		t.Errorf("move of a review task: %v", err)
	}
	if err := s.Move(ctx, d2.Name, Place{Before: r.Name}); !errors.Is(err, ErrKind) {
		t.Errorf("move against a review task: %v", err)
	}
	if err := s.Depend(ctx, r.Name, []string{d1.Name}, nil); !errors.Is(err, ErrKind) {
		t.Errorf("a review task depends on a dev task: %v", err)
	}
	if err := s.Depend(ctx, d2.Name, []string{r.Name}, nil); !errors.Is(err, ErrKind) {
		t.Errorf("a dev task depends on a review task: %v", err)
	}
	if _, err := s.AddAt(ctx, "dev 3", "", Place{}, []string{r.Name}); !errors.Is(err, ErrKind) {
		t.Errorf("add with a review task as dependency: %v", err)
	}
	if got, _ := s.List(ctx); strings.Join(names(got), " ") != d1.Name+" "+d2.Name {
		t.Errorf("list %v", names(got))
	}
	if got, _ := s.ListKind(ctx, Review); strings.Join(names(got), " ") != r.Name {
		t.Errorf("reviews %v", names(got))
	}
	if got, _ := s.ListAll(ctx); len(got) != 3 {
		t.Errorf("all %v", names(got))
	}
	// A new dev task goes below the last dev task, a review task's empty rank
	// notwithstanding, and is placed against dev tasks only.
	if err := s.Move(ctx, d2.Name, Place{Top: true}); err != nil {
		t.Fatal(err)
	}
	wantOrder(t, s, d2.Name, d1.Name)
	// Many review tasks: they have no rank to share.
	for i := range 3 {
		if _, err := s.AddReview(ctx, fmt.Sprintf("%so/r#%d", ReviewTitlePrefix, i+10), ""); err != nil {
			t.Fatal(err)
		}
	}
	// A review task that waits (made by an older cage) is not startable.
	if _, err := s.db.Exec("UPDATE tasks SET state = 'waiting' WHERE name = ?", r.Name); err != nil {
		t.Fatal(err)
	}
	if st, _ := s.Startable(ctx); len(st) != 2 || st[0].Kind != Dev || st[1].Kind != Dev {
		t.Errorf("startable %v", names(st))
	}
}

// ADR-044 (2): a review task whose worktree could not be made is cancelled,
// and a dev task is not cancelled this way.
func TestAbandonReview(t *testing.T) {
	s, _, _ := open(t)
	r, _ := s.AddReview(ctx, ReviewTitlePrefix+"o/r#1", "")
	d, _ := s.Add(ctx, "dev", "")
	if err := s.AbandonReview(ctx, d.Name); !errors.Is(err, ErrKind) {
		t.Errorf("abandon of a dev task: %v", err)
	}
	if err := s.AbandonReview(ctx, r.Name); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(ctx, r.Name); got.State != Cancelled {
		t.Errorf("state %s", got.State)
	}
	if err := s.AbandonReview(ctx, r.Name); !errors.Is(err, ErrMove) {
		t.Errorf("abandon again: %v", err)
	}
	if err := s.AbandonReview(ctx, "00099-no-such"); !errors.Is(err, ErrNotFound) {
		t.Errorf("abandon of nothing: %v", err)
	}
}

// A database that is made now, with claims, is ranked in the order of the
// claims' numbers too.
func TestNewDatabaseWithClaimsIsRanked(t *testing.T) {
	root := t.TempDir()
	claims := filepath.Join(root, "state", "tasks")
	for _, n := range []int{3, 1, 2} {
		os.MkdirAll(filepath.Join(claims, agent.TaskName(n)), 0o700)
	}
	s, err := Open(filepath.Join(root, "state"), claims)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	wantOrder(t, s, agent.TaskName(1), agent.TaskName(2), agent.TaskName(3))
}

// ADR-039 (3): a dependency that would make a cycle is refused, and nothing
// is changed by the refused one.
func TestDependCycle(t *testing.T) {
	s, _, _ := open(t)
	n := addN(t, s, 4)
	dep := func(a, b string) error { return s.Depend(ctx, a, []string{b}, nil) }
	if err := dep(n[0], n[0]); !errors.Is(err, ErrCycle) {
		t.Errorf("a task on itself: %v", err)
	}
	if err := dep(n[0], n[1]); err != nil {
		t.Fatal(err)
	}
	if err := dep(n[1], n[2]); err != nil {
		t.Fatal(err)
	}
	if err := dep(n[2], n[0]); !errors.Is(err, ErrCycle) {
		t.Errorf("a cycle of three: %v", err)
	}
	if err := dep(n[1], n[0]); !errors.Is(err, ErrCycle) {
		t.Errorf("a cycle of two: %v", err)
	}
	// One in a list that makes a cycle refuses the whole change.
	if err := s.Depend(ctx, n[2], []string{n[3], n[0]}, nil); !errors.Is(err, ErrCycle) {
		t.Errorf("a list with a cycle: %v", err)
	}
	got, _ := s.Get(ctx, n[2])
	if len(got.DependsOn) != 0 {
		t.Errorf("a refused change left %v", got.DependsOn)
	}
	// A diamond is not a cycle; a dependency given twice is one.
	if err := s.Depend(ctx, n[0], []string{n[2], n[3], n[3]}, nil); err != nil {
		t.Errorf("a diamond: %v", err)
	}
	if err := dep(n[3], n[0]); !errors.Is(err, ErrCycle) {
		t.Errorf("a cycle through a diamond: %v", err)
	}
	// Removing the edge lets the other way in.
	if err := s.Depend(ctx, n[0], nil, []string{n[1]}); err != nil {
		t.Fatal(err)
	}
	if err := dep(n[1], n[0]); err != nil {
		t.Errorf("after the edge is removed: %v", err)
	}
	if err := dep(n[0], "00099-brave-otter"); !errors.Is(err, ErrNotFound) {
		t.Errorf("on nothing: %v", err)
	}
	// A new task cannot be in a cycle, but its dependencies must be there.
	if _, err := s.AddAt(ctx, "x", "", Place{}, []string{"00099-brave-otter"}); !errors.Is(err, ErrNotFound) {
		t.Errorf("add on nothing: %v", err)
	}
	all, _ := s.List(ctx)
	if len(all) != 4 {
		t.Errorf("a refused add left a task: %d", len(all))
	}
}

// ADR-039 (3), (5): two dependencies that make a cycle together, asked at
// once, are not both taken.
func TestDependCycleAtOnce(t *testing.T) {
	s, state, claims := open(t)
	for range 20 {
		n := addN(t, s, 2)
		o, err := Open(state, claims)
		if err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		var e1, e2 error
		wg.Add(2)
		go func() { defer wg.Done(); e1 = s.Depend(ctx, n[0], []string{n[1]}, nil) }()
		go func() { defer wg.Done(); e2 = o.Depend(ctx, n[1], []string{n[0]}, nil) }()
		wg.Wait()
		o.Close()
		if (e1 == nil) == (e2 == nil) {
			t.Fatalf("both taken or neither: %v, %v", e1, e2)
		}
		if err := errors.Join(e1, e2); !errors.Is(err, ErrCycle) {
			t.Fatalf("the refusal is %v", err)
		}
	}
}

// ADR-039 (3): only a task that waits has dependencies.
func TestDependNeedsAWaitingTask(t *testing.T) {
	s, _, _ := open(t)
	n := addN(t, s, 2)
	s.Start(ctx, n[0])
	if err := s.Depend(ctx, n[0], []string{n[1]}, nil); !errors.Is(err, ErrMove) {
		t.Errorf("a started task: %v", err)
	}
	if err := s.Depend(ctx, "00099-brave-otter", []string{n[1]}, nil); !errors.Is(err, ErrNotFound) {
		t.Errorf("a task that is not there: %v", err)
	}
}

// ADR-039 (3), (4): a task starts only when every dependency is merged;
// closed or cancelled does not let it through.
func TestStartableAndBlocked(t *testing.T) {
	s, _, _ := open(t)
	n := addN(t, s, 5) // n[4] depends on n[0], n[1]
	if err := s.Depend(ctx, n[4], []string{n[0], n[1]}, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.Depend(ctx, n[3], []string{n[2]}, nil); err != nil {
		t.Fatal(err)
	}
	startable := func(want ...string) {
		t.Helper()
		ts, err := s.Startable(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Join(names(ts), " ") != strings.Join(want, " ") {
			t.Fatalf("startable %v, want %v", names(ts), want)
		}
	}
	startable(n[0], n[1], n[2])
	// The order is the queue's.
	s.Move(ctx, n[2], Place{Top: true})
	startable(n[2], n[0], n[1])
	// Running is not merged.
	if err := s.Start(ctx, n[0]); err != nil {
		t.Fatal(err)
	}
	if err := s.Start(ctx, n[4]); !errors.Is(err, ErrBlocked) || !strings.Contains(err.Error(), n[0]) || !strings.Contains(err.Error(), n[1]) {
		t.Errorf("start with dependencies that are not merged: %v", err)
	}
	startable(n[2], n[1])
	// A restart of a task that was started is not a start.
	if err := s.Start(ctx, n[0]); err != nil {
		t.Errorf("restart: %v", err)
	}
	if err := s.End(ctx, n[0], Merged); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Get(ctx, n[4])
	if !got.Blocked() || len(got.DependsOn) != 2 || got.DependsOn[0].State != Merged || got.DependsOn[1].State != Waiting {
		t.Errorf("deps of %s: %+v", n[4], got.DependsOn)
	}
	// Closed without a merge blocks for good.
	s.Start(ctx, n[1])
	s.End(ctx, n[1], Closed)
	got, _ = s.Get(ctx, n[4])
	if !got.Blocked() || !got.DependsOn[1].Lost || got.DependsOn[0].Lost {
		t.Errorf("a closed dependency: %+v", got.DependsOn)
	}
	startable(n[2])
	if err := s.Start(ctx, n[4]); !errors.Is(err, ErrBlocked) {
		t.Errorf("start with a closed dependency: %v", err)
	}
	// Cancelled too; and the user may take the dependency off.
	if err := s.Cancel(ctx, n[2]); err != nil {
		t.Fatal(err)
	}
	startable()
	if got, _ = s.Get(ctx, n[3]); !got.Blocked() || !got.DependsOn[0].Lost {
		t.Errorf("a cancelled dependency: %+v", got.DependsOn)
	}
	if err := s.Depend(ctx, n[3], nil, []string{n[2]}); err != nil {
		t.Fatal(err)
	}
	startable(n[3])
	if err := s.Depend(ctx, n[4], nil, []string{n[1]}); err != nil {
		t.Fatal(err)
	}
	startable(n[3], n[4])
	if err := s.Start(ctx, n[4]); err != nil {
		t.Errorf("start with every dependency merged: %v", err)
	}
}

// ADR-039 (5): the check of the dependencies and the start are one
// transaction: a start and the removal of a dependency's merge cannot both
// be taken in the wrong order. Here: a start races a new dependency.
func TestStartAndDependAtOnce(t *testing.T) {
	s, state, claims := open(t)
	for range 20 {
		n := addN(t, s, 2)
		o, err := Open(state, claims)
		if err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		var eStart, eDep error
		wg.Add(2)
		go func() { defer wg.Done(); eStart = s.Start(ctx, n[0]) }()
		go func() { defer wg.Done(); eDep = o.Depend(ctx, n[0], []string{n[1]}, nil) }()
		wg.Wait()
		o.Close()
		got, _ := s.Get(ctx, n[0])
		switch {
		case eStart == nil && eDep == nil:
			t.Fatalf("both taken: %+v", got)
		case eStart != nil && eDep != nil:
			t.Fatalf("neither taken: %v, %v", eStart, eDep)
		case eStart == nil && got.State != Running, eDep == nil && got.State != Waiting:
			t.Fatalf("%v %v: %+v", eStart, eDep, got)
		}
	}
}

func TestStartableOfNothing(t *testing.T) {
	s, _, _ := open(t)
	ts, err := s.Startable(ctx)
	if err != nil || len(ts) != 0 {
		t.Errorf("%v %v", ts, err)
	}
}
