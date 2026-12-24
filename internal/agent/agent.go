// Package agent starts Claude Code for a role inside its sandbox, with
// settings made from agent.yaml and proxy.yaml every time, and with no
// environment but what it sets. It is a part.
package agent

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/goccy/go-yaml"

	"github.com/yagihash/cage/internal/gitcheck"
	"github.com/yagihash/cage/internal/proxy"
	"github.com/yagihash/cage/internal/remotehelper"
)

// executable is cage's own path; git-remote-cage is installed beside it.
// A variable for tests.
var executable = os.Executable

// Config is agent.yaml.
type Config struct {
	// Proxy is proxy.yaml: the roles' ports and the CA come from it.
	Proxy string `yaml:"proxy"`
	// Worktree is where the agent works: it can read and write there.
	Worktree string `yaml:"worktree"`
	// Claude is the claude executable. Empty means the claude in PATH. A
	// wrapper that needs its own environment (a terminal's shim) does not
	// work: name the real one.
	Claude string `yaml:"claude"`
	// Model is passed as --model when set.
	Model string `yaml:"model"`
	// Effort is passed as --effort when set: one of Efforts. Empty leaves
	// it to claude, whose default depends on the model.
	Effort string `yaml:"effort"`
	// CompactWindow is the context size, in tokens, at which Claude Code
	// compacts the agent's session (its autoCompactWindow setting): a
	// session resumed again and again otherwise grows to about 367k
	// before it compacts, and every call reads all of it. 0 means
	// DefaultCompactWindow; at least MinCompactWindow.
	CompactWindow int `yaml:"compact_window"`
	// CacheTTL is how long the API keeps the session's prompt cache: 5m or
	// 1h (CLAUDE_CODE_PROMPT_CACHE_TTL). A write for 1h costs 2 times the
	// input price, one for 5m 1.25 times. Empty leaves it to claude: 1h on
	// a subscription.
	CacheTTL string `yaml:"cache_ttl,omitempty"`
	// AllowRead adds places the agent may read: directories, with all
	// under them, or files.
	AllowRead []string `yaml:"allow_read"`
	// Skills is a directory of the project's skills for this role: one
	// directory for each, holding its SKILL.md. They go to the agent as a
	// plugin (--plugin-dir), with the ones DefaultSkills names. Empty or
	// missing means none of the project's.
	Skills string `yaml:"skills"`
	// DefaultSkills names the skills cage ships that the role is given. A
	// skill of the project with the same name takes the place of one.
	DefaultSkills []string `yaml:"default_skills"`
	// TaskLookup puts cage on the agent's PATH for cage task show and cage
	// task list, which then read the project's tasks from the agent's
	// proxy (TaskProxyEnv): its role must have tasks in proxy.yaml. The
	// planner has it; nothing else of cage works there.
	TaskLookup bool `yaml:"task_lookup,omitempty"`
	// Pausable is set for a task's developer, not read from the file: its
	// hook stops it when cage up pauses it (PauseFile).
	Pausable bool `yaml:"-"`
	// Path are directories put on the agent's PATH after its own bin and
	// before the system's. Each must be inside allow_read.
	Path []string `yaml:"path"`
	// Env are more environment variables for what the agent runs: its
	// Bash commands, through the settings' env. They cannot take the place
	// of what cage sets (CheckEnv).
	Env Env `yaml:"env"`
	// Resources is how much of the Mac the agent and all it starts may
	// take. Empty means the QoS clamp utility.
	Resources Resources `yaml:"resources"`
	// Git is the identity of the agent's commits. Empty means a name made
	// from the role.
	Git struct {
		Name  string `yaml:"name"`
		Email string `yaml:"email"`
	} `yaml:"git"`

	// DataDir is where the generated files go (DataDir/agent/<role>/), out
	// of git when agent.yaml is kept in the cages repository: for example
	// ~/.local/share/cage/projects/<project>. Empty means agent.yaml's
	// directory.
	DataDir string `yaml:"data_dir"`

	// Tasks says where a task's worktree is made from. It is
	// needed only for --task.
	Tasks Tasks `yaml:"tasks"`

	task string // the task the config is for (ForTask)
	dir  string // where agent.yaml is
	path string // agent.yaml itself
}

// LoadConfig reads agent.yaml. Relative paths are relative to it, and a
// leading ~/ is the home directory.
func LoadConfig(path string) (Config, error) {
	var c Config
	b, err := os.ReadFile(path)
	if err != nil {
		return c, err
	}
	if err := yaml.NewDecoder(bytes.NewReader(b), yaml.DisallowUnknownField()).Decode(&c); err != nil {
		return c, fmt.Errorf("%s: %w", path, err)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return c, err
	}
	c.dir = realPath(filepath.Dir(abs))
	c.path = filepath.Join(c.dir, filepath.Base(abs))
	paths := []*string{&c.Proxy, &c.DataDir, &c.Skills, &c.Tasks.Base, &c.Tasks.Worktrees}
	if c.Claude != "" && strings.ContainsRune(c.Claude, '/') {
		paths = append(paths, &c.Claude)
	}
	for i := range c.AllowRead {
		paths = append(paths, &c.AllowRead[i])
	}
	for i := range c.Path {
		paths = append(paths, &c.Path[i])
	}
	for _, p := range paths {
		if *p, err = c.resolve(*p); err != nil {
			return c, fmt.Errorf("%s: %w", path, err)
		}
	}
	if c.Worktree, err = c.resolveWorktree(c.Worktree); err != nil {
		return c, fmt.Errorf("%s: %w", path, err)
	}
	var errs []error
	if err := CheckEffort(c.Effort); err != nil {
		errs = append(errs, err)
	}
	if c.CacheTTL != "" && c.CacheTTL != "5m" && c.CacheTTL != "1h" {
		errs = append(errs, fmt.Errorf("cache_ttl %q must be 5m or 1h", c.CacheTTL))
	}
	if c.CompactWindow != 0 && c.CompactWindow < MinCompactWindow {
		errs = append(errs, fmt.Errorf("compact_window %d is below %d, the least Claude Code takes", c.CompactWindow, MinCompactWindow))
	}
	if c.Proxy == "" {
		errs = append(errs, errors.New("proxy is required"))
	}
	if c.Worktree == "" {
		errs = append(errs, errors.New("worktree is required"))
	}
	if (c.Tasks.Repository == "") != (c.Tasks.Base == "") {
		errs = append(errs, errors.New("tasks: repository and base go together"))
	}
	if c.Tasks.Repository != "" && !tasksRepoRegexp.MatchString(c.Tasks.Repository) {
		errs = append(errs, fmt.Errorf("tasks.repository %q is not owner/name", c.Tasks.Repository))
	}
	for _, p := range c.AllowRead {
		if p == "/" || p == "" {
			errs = append(errs, fmt.Errorf("allow_read %q would open everything", p))
		}
	}
	for _, p := range c.Path {
		if strings.ContainsRune(p, ':') || !slices.ContainsFunc(c.AllowRead, func(a string) bool { return within(p, a) }) {
			errs = append(errs, fmt.Errorf("path %q must be inside allow_read, without a colon", p))
		}
	}
	if _, err := pluginFiles(c.DefaultSkills, c.Skills); err != nil {
		errs = append(errs, err)
	}
	if err := CheckEnv(c.Env); err != nil {
		errs = append(errs, fmt.Errorf("env: %w", err))
	}
	if err := c.Resources.Check(); err != nil {
		errs = append(errs, err)
	}
	if err := errors.Join(errs...); err != nil {
		return c, fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}

func (c Config) resolve(p string) (string, error) {
	p, err := c.absolute(p)
	if p == "" || err != nil {
		return "", err
	}
	return realPath(p), nil
}

// resolveWorktree is resolve but for a link at p itself, which stays: the
// agent writes the worktree and so can put a link in its place, and what
// that names is not the worktree to remove, clone into or open to the next
// run. gitcheck refuses to run on a link.
func (c Config) resolveWorktree(p string) (string, error) {
	p, err := c.absolute(p)
	if p == "" || err != nil {
		return "", err
	}
	return filepath.Join(realPath(filepath.Dir(p)), filepath.Base(p)), nil
}

// absolute is p from the home directory or from agent.yaml's directory.
func (c Config) absolute(p string) (string, error) {
	if p == "" {
		return "", nil
	}
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		p = filepath.Join(home, rest)
	} else if strings.HasPrefix(p, "~") {
		return "", fmt.Errorf("%q: only ~/ is expanded (write the home directory as ~/ or in full)", p)
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(c.dir, p)
	}
	return filepath.Clean(p), nil
}

// realPath resolves the symlinks in p, as far as p exists: the sandbox
// matches real paths (/var/... is /private/var/... on macOS), also for
// places made later.
func realPath(p string) string {
	rest := ""
	for dir := p; ; dir = filepath.Dir(dir) {
		if real, err := filepath.EvalSymlinks(dir); err == nil {
			return filepath.Join(real, rest)
		}
		if parent := filepath.Dir(dir); parent == dir {
			return p
		}
		rest = filepath.Join(filepath.Base(dir), rest)
	}
}

var rolePattern = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

// systemRead is what every agent may read besides its own places: the
// system, what is installed for the whole Mac (/usr/local and /Library
// too), and Homebrew's programs. Homebrew's var is not here: it holds the
// data of the services the user runs, their databases. Its etc is, with
// whatever the user wrote there: programs need theirs (openssl's
// certificates).
var systemRead = []string{"/usr", "/bin", "/sbin", "/System", "/Library", "/etc", "/private/etc",
	"/opt/homebrew/bin", "/opt/homebrew/sbin", "/opt/homebrew/opt", "/opt/homebrew/Cellar", "/opt/homebrew/Caskroom",
	"/opt/homebrew/lib", "/opt/homebrew/libexec", "/opt/homebrew/Frameworks", "/opt/homebrew/include",
	"/opt/homebrew/share", "/opt/homebrew/etc", "/opt/homebrew/Library",
	// Symlinks only: /bin/sh picks its shell through /private/var/select/sh.
	"/private/var/select"}

// devices is what only the sandbox opens, to Bash: its commands need
// /dev/null and its like. The Read tool runs outside the sandbox, where
// /dev has the user's terminals too.
const devices = "/dev"

// What the agent may not write in the worktree's .git: the plainest ways to
// make git run a command, or read its config or hooks from elsewhere, when
// someone runs git there outside the sandbox. They are not all the ways (a
// broken HEAD sends git to the top of the worktree): gitcheck finds the
// rest, at launch, after each Bash command and at exit. git writes the rest
// (objects, refs, index, HEAD, logs), and Claude Code turns Edit's deny
// rules into the sandbox's, so denying all of .git stops every fetch and
// commit (cage 0.1.3).
var (
	gitDirsDenied = []string{
		".git/hooks",
		".git/modules",      // submodules' git dirs, with their own config and hooks
		".git/worktrees",    // linked worktrees' git dirs
		".git/rebase-merge", // a todo with exec lines, run by rebase --continue
		".git/rebase-apply", // the same for git am and the apply backend
		".git/sequencer",    // cherry-pick and revert in progress
	}
	gitFilesDenied = []string{
		".git/config",
		".git/config.worktree",
		".git/commondir", // config, hooks and objects from another directory
		".git/info/attributes",
		// Outside .git: with no HEAD at the top, the worktree itself can
		// never pass for a bare repository when .git is broken.
		"HEAD",
	}
)

// CheckCommand is the hook's command: cage agent check on worktree.
func CheckCommand(exe, worktree string) string {
	return quote(exe) + " agent check --hook --worktree " + quote(worktree)
}

// PauseCommand is the hook's command that stops the agent at the end of its
// tool when the pause file is there.
func PauseCommand(exe, pauseFile string) string {
	return quote(exe) + " agent check --hook --pause-file " + quote(pauseFile)
}

// quote quotes s for the shell that runs hooks.
func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// TaskProxyEnv is set, in an agent with TaskLookup, to its proxy's URL:
// there cage task show and list read the tasks (from proxy.LocalHost), and
// do nothing else.
const TaskProxyEnv = "CAGE_TASK_PROXY"

// fixedPath is the agent's PATH. Homebrew first: /usr/bin/git goes through
// xcrun, which wants to write in the user's temp directory.
const fixedPath = "/opt/homebrew/bin:/usr/bin:/bin:/usr/sbin:/sbin"

// Launch is everything needed to start an agent.
type Launch struct {
	Role string
	// Dir is <data_dir>/agent/<role>/ (data_dir defaults to agent.yaml's
	// directory): the generated files.
	Dir string
	// Cache is the worktree's cache directory, which the agent may write.
	Cache string
	// DataDir is agent.yaml's data_dir, when set: it must be private.
	DataDir string
	// Owner is the agent.yaml the files in Dir belong to: another
	// agent.yaml with the same data_dir and role is refused.
	Owner string
	// TmpDir is the agent's temp directory (CLAUDE_CODE_TMPDIR).
	TmpDir    string
	Settings  []byte
	GitConfig []byte
	// Hook is the reference-transaction hook git-remote-cage needs, written to Dir/hooks.
	Hook []byte
	// Plugin is the files of the role's skills' plugin, by their paths
	// under Dir/plugin. Empty means no plugin.
	Plugin map[string][]byte
	// Cage is cage's own executable, as started (a Homebrew link survives
	// upgrades). Dir/bin/git-remote-cage links to it, and Dir/bin comes
	// first in the agent's PATH: no directory of the user's is opened.
	Cage string
	// TaskLookup links Dir/bin/cage to Cage, for cage task show and list
	// (Config.TaskLookup).
	TaskLookup bool
	// Claude, Args and Env start the agent: Env is all of its
	// environment.
	Claude string
	Args   []string
	Env    []string
	// Resources is the policy the agent runs under.
	Resources Resources
	// Worktree is the working directory.
	Worktree string
}

// Settings files under Dir.
const (
	settingsFile  = "settings.json"
	gitConfigFile = "gitconfig"
	ghDir         = "gh"
	hooksDir      = "hooks"
	cacheDir      = "cache"
	binDir        = "bin"
)

// Plan makes the launch of role with tmpDir as its temp directory. It
// writes nothing.
func Plan(c Config, p proxy.Config, role, tmpDir string, extra []string) (Launch, error) {
	if !rolePattern.MatchString(role) {
		return Launch{}, fmt.Errorf("role %q must be lowercase letters, digits and hyphens", role)
	}
	rc, ok := p.Roles[role]
	if !ok {
		return Launch{}, fmt.Errorf("%s has no role %q", c.Proxy, role)
	}
	host, portText, err := net.SplitHostPort(rc.Listen)
	if err != nil {
		return Launch{}, fmt.Errorf("roles.%s.listen: %w", role, err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port <= 0 {
		return Launch{}, fmt.Errorf("roles.%s.listen %q needs a port", role, rc.Listen)
	}
	if ip := net.ParseIP(host); ip == nil || !ip.Equal(net.IPv4(127, 0, 0, 1)) {
		// The sandbox and HTTPS_PROXY reach the proxy at 127.0.0.1 only.
		return Launch{}, fmt.Errorf("roles.%s.listen %q must be 127.0.0.1 for the sandbox", role, rc.Listen)
	}
	if p.CADir == "" {
		return Launch{}, fmt.Errorf("%s has no ca_dir", c.Proxy)
	}
	caDir := realPath(p.CADir)
	caCert := proxy.CertPath(caDir)
	data, dataDir := c.dir, ""
	if c.DataDir != "" {
		data = realPath(c.DataDir)
		dataDir = data
	}
	dir := filepath.Join(data, "agent", role)
	if c.task != "" {
		// A task's files are its own, so that two agents never share or
		// overwrite them, and they go away with the task.
		dir = filepath.Join(dir, "tasks", c.task)
	}
	p.CADir = caDir
	gh := filepath.Join(dir, ghDir)
	gitConfig := filepath.Join(dir, gitConfigFile)

	hooks := filepath.Join(dir, hooksDir)
	exe, err := executable()
	if err != nil {
		return Launch{}, err
	}
	bin := filepath.Join(dir, binDir)
	if strings.ContainsRune(bin, ':') {
		return Launch{}, fmt.Errorf("%s has a colon, which PATH cannot hold", bin)
	}
	// The executable itself, as started and as resolved: nothing else of
	// where it is installed.
	// Caches the agent's tools may write, kept between runs and apart from
	// the user's (their homes' caches are not writable in the sandbox). One
	// per worktree, that is per task: a task's agent must not
	// change what another task builds through a shared module cache.
	cache := filepath.Join(dir, cacheDir, cacheKey(c.Worktree))
	plugin, err := pluginFiles(c.DefaultSkills, c.Skills)
	if err != nil {
		return Launch{}, err
	}
	allowRead := append(append([]string{}, systemRead...), c.Worktree, gitConfig, gh, hooks, bin, exe, realPath(exe), caCert, tmpDir, cache)
	if len(plugin) > 0 {
		// What a skill refers to is read through Read and Bash; Claude Code
		// loads SKILL.md itself. Read only: the plugin is not in allowWrite.
		allowRead = append(allowRead, filepath.Join(dir, pluginDir))
	}
	// Files among them, for the Read rules (the rest are directories); some
	// are written only after Plan, so the disk cannot tell.
	readFiles := map[string]bool{gitConfig: true, exe: true, realPath(exe): true, caCert: true}
	allowRead = append(allowRead, c.AllowRead...)
	missing := map[string]bool{}
	markFiles(readFiles, missing, c.AllowRead)
	allowWrite := []string{c.Worktree, gh, tmpDir, cache}
	sandboxEnv := map[string]string{
		"SSL_CERT_FILE":       caCert,
		"CURL_CA_BUNDLE":      caCert,
		"GIT_SSL_CAINFO":      caCert,
		"GH_TOKEN":            "dummy", // the proxy puts the real token in
		"GH_CONFIG_DIR":       gh,
		"GIT_CONFIG_GLOBAL":   gitConfig,
		"GIT_CONFIG_NOSYSTEM": "1",
		// Above the repository's own config too: a new branch sets no
		// upstream, which would go into .git/config, which the sandbox
		// keeps from being written.
		"GIT_CONFIG_COUNT":   "2",
		"GIT_CONFIG_KEY_0":   "branch.autoSetupMerge",
		"GIT_CONFIG_VALUE_0": "false",
		// No maintenance after a fetch or commit: git 2.54 runs it detached,
		// so it would still be repacking .git when cage checks the clone
		// after the run.
		"GIT_CONFIG_KEY_1":    "maintenance.auto",
		"GIT_CONFIG_VALUE_1":  "false",
		"GIT_TERMINAL_PROMPT": "0",
		"GOPATH":              filepath.Join(cache, "go"),
		"GOMODCACHE":          filepath.Join(cache, "go", "pkg", "mod"),
		"GOCACHE":             filepath.Join(cache, "go-build"),
		"GOFLAGS":             "-modcacherw", // so that the cache can be removed
		"STATICCHECK_CACHE":   filepath.Join(cache, "staticcheck"),
	}
	// Checked again here: a Config need not come from LoadConfig.
	if err := CheckEnv(c.Env); err != nil {
		return Launch{}, fmt.Errorf("env: %w", err)
	}
	for k, v := range c.Env {
		sandboxEnv[k] = v
	}
	if c.TaskLookup {
		if p.Roles[role].Tasks == "" {
			return Launch{}, fmt.Errorf("task_lookup: roles.%s in %s has no tasks, so its proxy does not answer them", role, c.Proxy)
		}
		sandboxEnv[TaskProxyEnv] = "http://127.0.0.1:" + portText
	}
	// The Read and Edit tools (and Grep, Glob, Write) run inside Claude
	// Code, not in the sandbox: only permission rules bound them. The
	// dontAsk mode refuses whatever no allow rule matches, without asking,
	// so Read reaches only what the sandbox lets Bash read and Edit only
	// the worktree. The places that matter most are denied besides. Deny
	// rules win over allow rules, so the home directory as a whole cannot
	// be denied: the worktree is often under it.
	fences, err := fencedDirs(p)
	if err != nil {
		return Launch{}, err
	}
	// Nothing the agent can read or write may hold its own settings, nor
	// open what is fenced.
	for _, a := range append(append([]string{}, c.AllowRead...), c.Worktree) {
		if within(dir, a) {
			return Launch{}, fmt.Errorf("%s (the generated settings) is inside %s, which the agent can reach: keep data_dir (agent.yaml's directory when it is not set) out of the worktree and allow_read", dir, a)
		}
	}
	// A pattern character in a path would make its rule match other places.
	for _, p := range append(append([]string{c.Worktree, dir}, c.AllowRead...), exe, realPath(exe), caCert) {
		if strings.ContainsAny(p, globChars) {
			return Launch{}, fmt.Errorf("%q has one of %s, which permission rules read as a pattern: use a path without them", p, globChars)
		}
	}
	if err := checkAlternates(c.Worktree, c.AllowRead, fences); err != nil {
		return Launch{}, err
	}
	for _, a := range c.AllowRead {
		if err := checkAllowRead(a, fences); err != nil {
			return Launch{}, err
		}
	}
	var deny []string
	for _, f := range fences {
		deny = append(deny, "Read(/"+f+"/**)", "Edit(/"+f+"/**)") // an absolute path is written //path
	}
	for _, f := range []string{"~/.netrc", "~/.git-credentials"} {
		deny = append(deny, "Read("+f+")", "Edit("+f+")")
	}
	// Files in the worktree that act outside the sandbox when someone opens
	// it: git's config and hooks (core.fsmonitor runs on git status), and
	// the settings of Claude Code and editors. Claude Code refuses these
	// itself even under an allow rule (checked for real); this does not
	// rely on that.
	for _, d := range append([]string{".claude", ".vscode", ".idea"}, gitDirsDenied...) {
		deny = append(deny, "Edit(/"+filepath.Join(c.Worktree, d)+"/**)")
	}
	for _, f := range gitFilesDenied {
		deny = append(deny, "Edit(/"+filepath.Join(c.Worktree, f)+")")
	}
	deny = append(deny, "WebFetch", "WebSearch")
	postToolUse := []any{map[string]any{
		"matcher": "Bash|Edit|Write|MultiEdit|NotebookEdit",
		"hooks":   []any{map[string]any{"type": "command", "command": CheckCommand(exe, c.Worktree)}},
	}}
	if c.Pausable {
		// A task's developer stops at the end of any tool when cage up
		// pauses it; reviewers and the
		// planner are stopped by cage up itself.
		postToolUse = append(postToolUse, map[string]any{
			"matcher": "*",
			"hooks":   []any{map[string]any{"type": "command", "command": PauseCommand(exe, c.PauseFile())}},
		})
	}
	settings := map[string]any{
		"sandbox": map[string]any{
			"enabled":                  true,
			"failIfUnavailable":        true,
			"allowUnsandboxedCommands": false,
			"autoAllowBashIfSandboxed": true,
			"network":                  map[string]any{"httpProxyPort": port},
			"filesystem": map[string]any{
				"denyRead":   []string{"/"},
				"allowRead":  append([]string{devices}, allowRead...),
				"allowWrite": allowWrite,
			},
		},
		// An agent started with -p has nobody to answer a prompt, so nothing
		// may ask: dontAsk refuses what the allow rules do not name (auto
		// mode would let a classifier approve reads and edits anywhere).
		// Bash is bounded by the sandbox, so all of it is allowed.
		"permissions": map[string]any{"deny": deny, "allow": toolRules(allowRead, readFiles, missing, c.Worktree), "defaultMode": "dontAsk"},
		"env":         sandboxEnv,
		// After every command and edit, cage checks that the worktree is still a
		// plain clone. The hook runs outside the sandbox, so it is
		// cage itself, which only reads files; exit code 2 shows the agent
		// what is wrong.
		"hooks": map[string]any{"PostToolUse": postToolUse},
		// Compacted at this size, not at about 367k (claude's default for a
		// 1M model): a resumed session reads less on every call.
		"autoCompactWindow": c.compactWindow(),
		// No auto memory: an agent starts from what cage gives it, and
		// nothing one run writes for itself is read by the next. With
		// --setting-sources "" and the real HOME, claude still reads
		// ~/.claude/projects/<worktree>/memory, and the planner and the
		// reviewers run in the same worktree each time (checked
		// 2026-12-13). The env below turns it off too.
		"autoMemoryEnabled": false,
	}
	sj, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return Launch{}, err
	}

	name, email := c.Git.Name, c.Git.Email
	if name == "" {
		name = "cage " + role
	}
	if email == "" {
		email = role + "@cage.invalid"
	}
	// No credential helper (the proxy puts the token in), and nothing from
	// the user's ~/.config/git.
	// The worktree borrows objects from a clone the sandbox lets it read
	// only under .git/objects. After a fetch, git asks that clone
	// for its refs (core.alternateRefsCommand, by default git for-each-ref
	// run there) to speed up the connectivity check; it cannot see a
	// repository there and prints "fatal: not a git repository". The
	// answer would only be a hint, so say there are no refs.
	// Pushes go to git-remote-cage, which replays them as the App's
	// Verified commits; fetches stay plain HTTPS. Its hook keeps
	// the remote-tracking branches on the replayed commits. A branch is
	// pushed to its own name with no upstream set: the sandbox keeps
	// .git/config from being written. For the same reason a branch made
	// from a remote one sets no upstream (branch.autoSetupMerge): git switch
	// -c x origin/main would make the branch and the index, fail on the
	// config, and leave HEAD behind.
	gc := fmt.Sprintf("[user]\n\tname = %s\n\temail = %s\n[credential]\n\thelper =\n[core]\n\texcludesFile = /dev/null\n\thooksPath = %s\n\talternateRefsCommand = true\n[url \"cage::https://github.com/\"]\n\tpushInsteadOf = https://github.com/\n[push]\n\tdefault = current\n[init]\n\tdefaultBranch = main\n[branch]\n\tautoSetupMerge = false\n",
		gitValue(name), gitValue(email), gitValue(hooks))

	claude := c.Claude
	if claude == "" {
		claude = "claude"
	}
	args := []string{"--settings", filepath.Join(dir, settingsFile), "--setting-sources", "", "--strict-mcp-config"}
	if len(plugin) > 0 {
		// A plugin of its own, for skills: no setting source brings any in.
		args = append(args, "--plugin-dir", filepath.Join(dir, pluginDir))
	}
	if c.Model != "" {
		args = append(args, "--model", c.Model)
	}
	if c.Effort != "" {
		args = append(args, "--effort", c.Effort)
	}
	args = append(args, extra...)

	u, err := user.Current()
	if err != nil {
		return Launch{}, err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return Launch{}, err
	}
	env := map[string]string{
		"HOME":                home,
		"USER":                u.Username,
		"LOGNAME":             u.Username,
		"PATH":                strings.Join(append(append([]string{bin}, c.Path...), fixedPath), ":"),
		"HTTPS_PROXY":         "http://127.0.0.1:" + portText,
		"NODE_EXTRA_CA_CERTS": caCert,
		"CLAUDE_CODE_TMPDIR":  tmpDir,
		// A second switch, as autoMemoryEnabled in the settings: each
		// turns auto memory off alone, so it stays off if one is ignored.
		"CLAUDE_CODE_DISABLE_AUTO_MEMORY": "1",
	}
	if c.CacheTTL != "" {
		env["CLAUDE_CODE_PROMPT_CACHE_TTL"] = c.CacheTTL
	}
	for _, k := range []string{"TERM", "LANG", "COLORTERM"} {
		if v, ok := os.LookupEnv(k); ok {
			env[k] = v
		}
	}
	return Launch{
		Role: role, Dir: dir, TmpDir: tmpDir, Settings: append(sj, '\n'), GitConfig: []byte(gc),
		Hook: []byte(remotehelper.HookScript), Plugin: plugin, Cage: exe, TaskLookup: c.TaskLookup, DataDir: dataDir, Owner: c.path, Cache: cache,
		Claude: claude, Args: args, Env: sortedEnv(env), Resources: c.Resources, Worktree: c.Worktree,
	}, nil
}

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// reservedEnv are the names cage sets for the agent, in its process or in
// its settings, and the prefixes of names that would undo its fences: the
// proxy, the CA, git's and gh's config, Claude Code's own settings, and
// what loads code into every process. The names are compared in upper
// case: the proxies are read in lower case too.
var (
	reservedEnv = []string{
		"HOME", "USER", "LOGNAME", "PATH", "TERM", "LANG", "COLORTERM", "SHELL", "TMPDIR",
		"SSL_CERT_FILE", "SSL_CERT_DIR", "CURL_CA_BUNDLE", "REQUESTS_CA_BUNDLE", "NODE_EXTRA_CA_CERTS", "NODE_OPTIONS",
		"GOPATH", "GOMODCACHE", "GOCACHE", "GOFLAGS", "STATICCHECK_CACHE",
		"HTTPS_PROXY", "HTTP_PROXY", "ALL_PROXY", "NO_PROXY", "NODE_TLS_REJECT_UNAUTHORIZED",
		"BASH_ENV", "ENV", "GODEBUG", TaskProxyEnv,
	}
	reservedPrefixes = []string{"GIT_", "GH_", "CLAUDE", "ANTHROPIC_", "DYLD_", "LD_", "SSH_", "OPENSSL_"}
)

// Env are environment variables, as agent.yaml and cage.yaml write them.
// Each value must be a YAML string: 3.10 would be read as 3.1, and 0755
// as 493.
type Env map[string]string

// UnmarshalYAML refuses a value that is not a string.
func (e *Env) UnmarshalYAML(b []byte) error {
	var m map[string]any
	if err := yaml.Unmarshal(b, &m); err != nil {
		return err
	}
	out := Env{}
	var errs []error
	for _, k := range slices.Sorted(maps.Keys(m)) {
		v, ok := m[k].(string)
		if !ok {
			errs = append(errs, fmt.Errorf("env %s: the value must be a string; quote it", k))
		}
		out[k] = v
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	*e = out
	return nil
}

// The settings' env reaches Claude Code itself and the hooks it runs, out
// of the sandbox, as well as the Bash commands; what changes TLS or loads
// code is refused for them.

// CheckEnv refuses an env entry that is not a plain name, holds a NUL, or
// would take the place of what cage sets (reservedEnv).
func CheckEnv(env Env) error {
	var errs []error
	for _, k := range slices.Sorted(maps.Keys(env)) {
		u := strings.ToUpper(k)
		switch {
		case !envName.MatchString(k):
			errs = append(errs, fmt.Errorf("%q is not a variable name", k))
		case strings.ContainsRune(env[k], 0):
			errs = append(errs, fmt.Errorf("%s holds a NUL", k))
		case slices.Contains(reservedEnv, u) || slices.ContainsFunc(reservedPrefixes, func(p string) bool { return strings.HasPrefix(u, p) }):
			errs = append(errs, fmt.Errorf("%s is set by cage, or would undo the sandbox", k))
		}
	}
	return errors.Join(errs...)
}

// gitValue quotes a git config value.
func gitValue(s string) string {
	s = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", " ").Replace(s)
	return `"` + s + `"`
}

func sortedEnv(m map[string]string) []string {
	var out []string
	for k, v := range m {
		out = append(out, k+"="+v)
	}
	sort.Strings(out)
	return out
}

// fencedDirs are the places the Read and Edit tools may never reach: the
// user's credentials, cage's keys, and the proxy's CA and logs.
func fencedDirs(p proxy.Config) ([]string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	data := os.Getenv("XDG_DATA_HOME")
	if data == "" || !filepath.IsAbs(data) {
		data = filepath.Join(home, ".local", "share")
	}
	dirs := []string{filepath.Join(data, "cage", "keys"), p.CADir}
	for _, d := range []string{".ssh", ".config", ".aws", ".gnupg", "Library", ".claude"} {
		dirs = append(dirs, filepath.Join(home, d))
	}
	if p.Log != nil && p.Log.Path != "" {
		dirs = append(dirs, filepath.Dir(p.Log.Path))
	}
	if p.GitHub != nil && p.GitHub.KeyBlob != "" {
		dirs = append(dirs, filepath.Dir(p.GitHub.KeyBlob))
	}
	for i, d := range dirs {
		dirs[i] = realPath(d)
	}
	return dirs, nil
}

// checkAllowRead refuses an allow_read entry that would reopen what the
// sandbox closes: the home directory or a directory above it, the
// per-user and shared temp directories, or a fenced place.
func checkAllowRead(a string, fences []string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	home = realPath(home)
	closed := append([]string{home, "/private/tmp", "/private/var/folders", "/tmp", "/var/folders"}, fences...)
	for _, c := range closed {
		if within(c, a) || (c != home && within(a, c)) {
			return fmt.Errorf("allow_read %q would open %s", a, c)
		}
	}
	return nil
}

// markFiles marks the files among paths in files: allow_read takes files as
// well as directories, and a file's Read rule is the file alone. What is not there yet goes in
// missing: it may become either, and gets both rules.
func markFiles(files, missing map[string]bool, paths []string) {
	for _, p := range paths {
		fi, err := os.Stat(p)
		switch {
		case err != nil:
			missing[p] = true
		case !fi.IsDir():
			files[p] = true
		}
	}
}

// toolRules allows Bash (which the sandbox bounds), Read and its kin on
// what the sandbox lets Bash read, and edits in the worktree only.
func toolRules(allowRead []string, files, missing map[string]bool, worktree string) []string {
	rules := []string{"Bash"}
	for _, p := range allowRead {
		if missing[p] {
			rules = append(rules, "Read("+rulePath(p, true)+")")
		}
		rules = append(rules, "Read("+rulePath(p, files[p])+")")
	}
	return append(rules, "Edit("+rulePath(worktree, false)+")")
}

// rulePath is p as a permission rule's absolute path (//...): the file, or
// the directory with everything under it.
func rulePath(p string, file bool) string {
	if file {
		return "/" + p
	}
	return "/" + strings.TrimSuffix(p, "/") + "/**"
}

// globChars are what permission rules (gitignore patterns) treat specially.
const globChars = "*?[]{}!()\\"

// cacheKey names a worktree's cache: its base name, and a hash of its path
// so that two worktrees with one name do not share.
func cacheKey(worktree string) string {
	h := sha256.Sum256([]byte(worktree))
	return filepath.Base(worktree) + "-" + hex.EncodeToString(h[:4])
}

const (
	// maxAlternatesDepth is how deep git follows alternates.
	maxAlternatesDepth = 5
	// maxAlternates and maxAlternatesFile bound what checkAlternates looks
	// at: a clone has one or two, a line each.
	maxAlternates     = 64
	maxAlternatesFile = 16 << 10
)

// checkAlternates refuses a worktree whose git objects come from somewhere
// the sandbox does not open (a git clone --shared): git would
// fail there. It follows alternates as git does, but the agent can write
// these files, and this runs outside the sandbox: it goes on only into what
// the agent may read itself, through no link, and reads only small regular
// files.
func checkAlternates(worktree string, allowRead, fences []string) error {
	gitDir := filepath.Join(worktree, ".git")
	fi, err := os.Lstat(gitDir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil // not a git repository
	case err != nil:
		return err
	case !fi.IsDir():
		return fmt.Errorf("%s is not a directory (a git worktree or a submodule?): the sandbox cannot reach its common dir; make the worktree with git clone --shared", gitDir)
	}
	// A HEAD at the top makes the worktree a bare repository to git, should
	// .git break.
	if _, err := os.Lstat(filepath.Join(worktree, "HEAD")); err == nil {
		return fmt.Errorf("%s has a HEAD at its top: git could take the worktree itself for a bare repository", worktree)
	}
	// A common dir elsewhere would bring its own config, hooks and
	// alternates, which this check does not see.
	if _, err := os.Lstat(filepath.Join(gitDir, "commondir")); err == nil {
		return fmt.Errorf("%s has a commondir: git would take its config, hooks and objects from elsewhere; make the worktree with git clone --shared", gitDir)
	}
	open := append([]string{worktree}, allowRead...)
	var missing, closed []string
	seen := map[string]bool{}
	var walk func(objects string, depth int) error
	walk = func(objects string, depth int) error {
		info := filepath.Join(objects, "info")
		for _, d := range []string{objects, info} {
			fi, err := os.Lstat(d)
			switch {
			case errors.Is(err, fs.ErrNotExist):
				return nil
			case err != nil:
				return err
			case !fi.IsDir():
				return fmt.Errorf("%s is not a directory", d)
			}
		}
		b, err := gitcheck.ReadSmall(filepath.Join(info, "alternates"), maxAlternatesFile)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		for _, l := range strings.Split(string(b), "\n") {
			l = strings.TrimSpace(l)
			if l == "" || strings.HasPrefix(l, "#") {
				continue
			}
			if strings.HasPrefix(l, `"`) {
				// git unquotes it: a path other than the one read here.
				return fmt.Errorf("%s has a quoted path, which cage does not read", filepath.Join(info, "alternates"))
			}
			if !filepath.IsAbs(l) {
				l = filepath.Join(objects, l)
			}
			l = realPath(filepath.Clean(l))
			if seen[l] {
				continue
			}
			seen[l] = true
			if len(seen) > maxAlternates {
				return fmt.Errorf("%s has more than %d alternates", gitDir, maxAlternates)
			}
			switch {
			case slices.ContainsFunc(open, func(a string) bool { return within(l, realPath(a)) }):
			case checkAllowRead(l, fences) != nil:
				closed = append(closed, l)
				continue
			default:
				missing = append(missing, l)
				continue
			}
			if depth+1 < maxAlternatesDepth {
				if err := walk(l, depth+1); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := walk(filepath.Join(gitDir, "objects"), 0); err != nil {
		return err
	}
	var errs []error
	if len(closed) > 0 {
		errs = append(errs, fmt.Errorf("the worktree's git objects come from %s, which the sandbox cannot open (a temp dir, the home itself or a fenced place): keep the base clone elsewhere", strings.Join(closed, ", ")))
	}
	if len(missing) > 0 {
		errs = append(errs, fmt.Errorf("the worktree's git objects come from %s, which allow_read does not open: add it to allow_read (read only)", strings.Join(missing, ", ")))
	}
	return errors.Join(errs...)
}

// within reports whether path is dir or under it.
func within(path, dir string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, "../") && !filepath.IsAbs(rel)
}

// Efforts are the levels claude --effort takes, the least first.
var Efforts = []string{"low", "medium", "high", "xhigh", "max"}

// CheckEffort checks an effort setting; "" is claude's default.
func CheckEffort(e string) error {
	if e == "" || slices.Contains(Efforts, e) {
		return nil
	}
	return fmt.Errorf("effort %q must be one of %s", e, strings.Join(Efforts, ", "))
}

// DefaultCompactWindow is the compact window of an agent whose
// configuration gives none, and MinCompactWindow the least Claude Code
// takes (its autoCompactWindow setting).
const (
	DefaultCompactWindow = 150000
	MinCompactWindow     = 100000
)

// compactWindow is c's compact window, the default when it gives none.
func (c Config) compactWindow() int {
	if c.CompactWindow == 0 {
		return DefaultCompactWindow
	}
	return c.CompactWindow
}
