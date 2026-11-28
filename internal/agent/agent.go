// Package agent starts Claude Code for a role inside its sandbox, with
// settings made from agent.yaml and proxy.yaml every time, and with no
// environment but what it sets (ADR-012, ADR-026). It is a part (ADR-015).
package agent

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/goccy/go-yaml"

	"github.com/yagihash/cage/internal/proxy"
)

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
	// AllowRead adds places the agent may read.
	AllowRead []string `yaml:"allow_read"`
	// Git is the identity of the agent's commits. Empty means a name made
	// from the role.
	Git struct {
		Name  string `yaml:"name"`
		Email string `yaml:"email"`
	} `yaml:"git"`

	dir string // where agent.yaml is; generated files go under it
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
	c.dir = filepath.Dir(abs)
	if real, err := filepath.EvalSymlinks(c.dir); err == nil {
		c.dir = real
	}
	paths := []*string{&c.Proxy, &c.Worktree}
	if c.Claude != "" && strings.ContainsRune(c.Claude, '/') {
		paths = append(paths, &c.Claude)
	}
	for i := range c.AllowRead {
		paths = append(paths, &c.AllowRead[i])
	}
	for _, p := range paths {
		if *p, err = c.resolve(*p); err != nil {
			return c, fmt.Errorf("%s: %w", path, err)
		}
	}
	var errs []error
	if c.Proxy == "" {
		errs = append(errs, errors.New("proxy is required"))
	}
	if c.Worktree == "" {
		errs = append(errs, errors.New("worktree is required"))
	}
	for _, p := range c.AllowRead {
		if p == "/" || p == "" {
			errs = append(errs, fmt.Errorf("allow_read %q would open everything", p))
		}
	}
	if err := errors.Join(errs...); err != nil {
		return c, fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}

func (c Config) resolve(p string) (string, error) {
	if p == "" {
		return "", nil
	}
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		p = filepath.Join(home, rest)
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(c.dir, p)
	}
	p = filepath.Clean(p)
	// The sandbox matches real paths: /var/... is /private/var/... on macOS.
	if real, err := filepath.EvalSymlinks(p); err == nil {
		p = real
	}
	return p, nil
}

var rolePattern = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

// systemRead is what every agent may read besides its own places: the
// system and Homebrew, nothing of the user's (ADR-026).
var systemRead = []string{"/usr", "/bin", "/sbin", "/System", "/Library", "/opt/homebrew", "/etc", "/private/etc", "/dev"}

// fixedPath is the agent's PATH. Homebrew first: /usr/bin/git goes through
// xcrun, which wants to write in the user's temp directory.
const fixedPath = "/opt/homebrew/bin:/usr/bin:/bin:/usr/sbin:/sbin"

// Launch is everything needed to start an agent.
type Launch struct {
	Role string
	// Dir is agent/<role>/ next to agent.yaml: the generated files.
	Dir string
	// TmpDir is the agent's temp directory (CLAUDE_CODE_TMPDIR).
	TmpDir    string
	Settings  []byte
	GitConfig []byte
	// Claude, Args and Env start the agent: Env is all of its
	// environment.
	Claude string
	Args   []string
	Env    []string
	// Worktree is the working directory.
	Worktree string
}

// Settings files under Dir.
const (
	settingsFile  = "settings.json"
	gitConfigFile = "gitconfig"
	ghDir         = "gh"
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
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() || ip.To4() == nil {
		// The sandbox takes a port on localhost only.
		return Launch{}, fmt.Errorf("roles.%s.listen %q must be an IPv4 loopback address for the sandbox", role, rc.Listen)
	}
	if p.CADir == "" {
		return Launch{}, fmt.Errorf("%s has no ca_dir", c.Proxy)
	}
	caDir := p.CADir
	if real, err := filepath.EvalSymlinks(caDir); err == nil {
		caDir = real
	}
	caCert := proxy.CACertPath(caDir)
	dir := filepath.Join(c.dir, "agent", role)
	gh := filepath.Join(dir, ghDir)
	gitConfig := filepath.Join(dir, gitConfigFile)

	allowRead := append(append([]string{}, systemRead...), c.Worktree, gitConfig, gh, caCert, tmpDir)
	allowRead = append(allowRead, c.AllowRead...)
	allowWrite := []string{c.Worktree, gh, tmpDir}
	sandboxEnv := map[string]string{
		"SSL_CERT_FILE":       caCert,
		"CURL_CA_BUNDLE":      caCert,
		"GIT_SSL_CAINFO":      caCert,
		"GH_TOKEN":            "dummy", // the proxy puts the real token in (ADR-025)
		"GH_CONFIG_DIR":       gh,
		"GIT_CONFIG_GLOBAL":   gitConfig,
		"GIT_CONFIG_NOSYSTEM": "1",
		"GIT_TERMINAL_PROMPT": "0",
	}
	// The Read and Edit tools are not sandboxed. Outside the worktree they
	// ask first (and are refused when nobody can answer); the places that
	// matter most are refused even then. Deny rules win over allow rules,
	// so the home directory as a whole cannot be denied: the worktree is
	// often under it.
	fences := []string{"~/.ssh", "~/.config", "~/.aws", "~/.gnupg", "~/Library", "~/.claude", "~/.local/share/cage/keys", caDir}
	if p.Log != nil && p.Log.Path != "" {
		logs := filepath.Dir(p.Log.Path)
		if real, err := filepath.EvalSymlinks(logs); err == nil {
			logs = real
		}
		fences = append(fences, logs)
	}
	var deny []string
	for _, f := range fences {
		if !strings.HasPrefix(f, "~/") {
			f = "/" + f // an absolute path is written //path
		}
		deny = append(deny, "Read("+f+"/**)", "Edit("+f+"/**)")
	}
	for _, f := range []string{"~/.netrc", "~/.git-credentials"} {
		deny = append(deny, "Read("+f+")", "Edit("+f+")")
	}
	deny = append(deny, "WebFetch", "WebSearch")
	settings := map[string]any{
		"sandbox": map[string]any{
			"enabled":                  true,
			"failIfUnavailable":        true,
			"allowUnsandboxedCommands": false,
			"autoAllowBashIfSandboxed": true,
			"network":                  map[string]any{"httpProxyPort": port},
			"filesystem": map[string]any{
				"denyRead":   []string{"/"},
				"allowRead":  allowRead,
				"allowWrite": allowWrite,
			},
		},
		"permissions": map[string]any{"deny": deny},
		"env":         sandboxEnv,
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
	gc := fmt.Sprintf("[user]\n\tname = %s\n\temail = %s\n[credential]\n\thelper =\n[core]\n\texcludesFile = /dev/null\n[init]\n\tdefaultBranch = main\n", gitValue(name), gitValue(email))

	claude := c.Claude
	if claude == "" {
		claude = "claude"
	}
	args := []string{"--settings", filepath.Join(dir, settingsFile), "--setting-sources", "", "--strict-mcp-config"}
	if c.Model != "" {
		args = append(args, "--model", c.Model)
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
		"PATH":                fixedPath,
		"HTTPS_PROXY":         "http://127.0.0.1:" + portText,
		"NODE_EXTRA_CA_CERTS": caCert,
		"CLAUDE_CODE_TMPDIR":  tmpDir,
	}
	for _, k := range []string{"TERM", "LANG", "COLORTERM"} {
		if v, ok := os.LookupEnv(k); ok {
			env[k] = v
		}
	}
	return Launch{
		Role: role, Dir: dir, TmpDir: tmpDir, Settings: append(sj, '\n'), GitConfig: []byte(gc),
		Claude: claude, Args: args, Env: sortedEnv(env), Worktree: c.Worktree,
	}, nil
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
