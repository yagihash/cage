package proxy

import (
	"bytes"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/goccy/go-yaml"
)

// Config is the content of proxy.yaml, the proxy's own configuration.
type Config struct {
	// Listen is an address to accept proxy connections on, for agents
	// without a role: a loopback IP address and a port. No token is put
	// into what comes in here.
	Listen string `yaml:"listen"`
	// Roles maps a role (such as dev) to the address its agents connect to.
	// The role of a request is the listener it came in on: nothing in the
	// request can change it. That an agent cannot reach another role's port
	// rests on its sandbox, which is still to be confirmed.
	Roles map[string]RoleConfig `yaml:"roles"`
	// CADir holds the local CA. A relative path is relative to the config file,
	// and a leading ~/ is the home directory (so are the other paths).
	CADir string `yaml:"ca_dir"`
	// AllowInternal lists the internal destinations (loopback, link-local,
	// private and similar addresses) the proxy may still connect to. Each
	// entry is an IP address and port ("127.0.0.1:5432") or a CIDR prefix
	// ("10.1.2.0/24", any port). Every other internal destination is refused.
	AllowInternal []string `yaml:"allow_internal"`
	// Log configures the access log. Without it, nothing is logged.
	Log *LogConfig `yaml:"log"`
	// GitHub puts GitHub App tokens into the requests of agents with a role. Without it, requests are relayed as they are.
	GitHub *GitHubConfig `yaml:"github"`
}

// GitHubConfig is where tokens come from and where they go.
type GitHubConfig struct {
	// Repositories are the project's repositories (owner/name). Tokens go
	// only to these; the first is used for requests that name none.
	Repositories []string `yaml:"repositories"`
	// Issuer is the issuer of the ID tokens: where the JWKS is published.
	Issuer string `yaml:"issuer"`
	// Audience is ghmint's host name, the aud of the ID tokens. Empty means
	// sts.yagihash.dev.
	Audience string `yaml:"audience"`
	// Endpoint is ghmint's token endpoint. Empty means https://<audience>/token.
	Endpoint string `yaml:"endpoint"`
	// KeyBlob is the Secure Enclave key blob that signs the ID tokens.
	// Empty means the machine's key; a relative path is relative to the
	// config file.
	KeyBlob string `yaml:"key_blob"`
}

// RoleConfig is what a role's agents connect to.
type RoleConfig struct {
	// Listen is a loopback IP address and a port.
	Listen string `yaml:"listen"`
	// Policy is the ghmint policy that gives this role's tokens, in each of
	// the repositories (.github/ghmint/<policy>.rego). Required with github.
	Policy string `yaml:"policy"`
	// Tasks is an agent configuration (agent.yaml) whose project's tasks
	// this role's agents may read at http://cage.invalid/ (LocalHost):
	// cage answers there itself, read only, and only on this role's
	// listener. The proxy does not read the file; cage proxy does. Empty
	// means the host is not answered.
	Tasks string `yaml:"tasks,omitempty"`
}

// LogConfig configures the access log. The log keeps where each
// request went and how it ended; it keeps no queries, headers or bodies.
type LogConfig struct {
	// Path is the JSON Lines file. A relative path is relative to the config file.
	Path string `yaml:"path"`
}

// LoadConfig reads and checks a proxy.yaml file.
func LoadConfig(path string) (Config, error) {
	var c Config
	b, err := os.ReadFile(path)
	if err != nil {
		return c, err
	}
	if err := yaml.NewDecoder(bytes.NewReader(b), yaml.DisallowUnknownField()).Decode(&c); err != nil {
		return c, fmt.Errorf("%s: %w", path, err)
	}
	paths := []*string{&c.CADir, logPath(&c), keyBlobPath(&c)}
	tasks := map[string]*string{}
	for role, rc := range c.Roles {
		if rc.Tasks != "" {
			tasks[role] = &rc.Tasks
			paths = append(paths, tasks[role])
		}
	}
	for _, p := range paths {
		if p == nil || *p == "" {
			continue
		}
		if rest, ok := strings.CutPrefix(*p, "~/"); ok {
			home, err := os.UserHomeDir()
			if err != nil {
				return c, err
			}
			*p = filepath.Join(home, rest)
		} else if strings.HasPrefix(*p, "~") {
			return c, fmt.Errorf("%s: %q: only ~/ is expanded (write the home directory as ~/ or in full)", path, *p)
		}
		if filepath.IsAbs(*p) {
			continue
		}
		abs, err := filepath.Abs(filepath.Join(filepath.Dir(path), *p))
		if err != nil {
			return c, err
		}
		*p = abs
	}
	for role, p := range tasks {
		rc := c.Roles[role]
		rc.Tasks = *p
		c.Roles[role] = rc
	}
	if err := c.Validate(); err != nil {
		return c, fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}

// Validate checks a configuration.
func (c Config) Validate() error {
	var errs []error
	if c.Listen == "" && len(c.Roles) == 0 {
		errs = append(errs, errors.New("listen or roles is required"))
	}
	for role := range c.Roles {
		// Every key, the empty one too: an empty role would otherwise pass
		// as a second listener without a role.
		if !rolePattern.MatchString(role) {
			errs = append(errs, fmt.Errorf("role %q must be lowercase letters, digits and hyphens", role))
		}
	}
	seen := map[netip.AddrPort]string{}
	for _, a := range c.addresses() {
		name := "listen"
		if a.isRole {
			name = "roles." + a.role + ".listen"
		}
		ap, err := netip.ParseAddrPort(a.addr)
		switch {
		case err != nil:
			// A name such as "localhost" is refused: what it resolves to is not under the config's control.
			errs = append(errs, fmt.Errorf("%s %q must be a loopback IP address and a port, such as 127.0.0.1:18080", name, a.addr))
		case !ap.Addr().IsLoopback():
			// The proxy decrypts traffic and holds tokens; nothing outside this machine may reach it.
			errs = append(errs, fmt.Errorf("%s %q: the proxy listens only on a loopback address", name, a.addr))
		case ap.Port() == 0 && a.isRole:
			// A role's agents are told its port: it must be fixed. listen
			// may take any free port (0).
			errs = append(errs, fmt.Errorf("%s %q needs a port", name, a.addr))
		case ap.Port() == 0:
		default:
			// One socket, however it is written: IPv4-mapped IPv6 and an
			// IPv6 zone name the same address.
			ap = netip.AddrPortFrom(ap.Addr().Unmap().WithZone(""), ap.Port())
			if other, dup := seen[ap]; dup {
				// Two roles on one port could not be told apart.
				errs = append(errs, fmt.Errorf("%s %q is also %s", name, a.addr, other))
			}
			seen[ap] = name
		}
	}
	if c.CADir == "" {
		errs = append(errs, errors.New("ca_dir is required"))
	}
	if _, err := parseAllowInternal(c.AllowInternal); err != nil {
		errs = append(errs, err)
	}
	if c.Log != nil {
		if c.Log.Path == "" {
			errs = append(errs, errors.New("log.path is required when log is set"))
		}
	}
	if g := c.GitHub; g != nil {
		if len(g.Repositories) == 0 {
			errs = append(errs, errors.New("github.repositories needs at least one repository"))
		}
		seenRepo := map[string]bool{}
		for _, r := range g.Repositories {
			if !repoPattern.MatchString(r) {
				errs = append(errs, fmt.Errorf("github.repositories %q must be owner/name", r))
			}
			if seenRepo[strings.ToLower(r)] {
				errs = append(errs, fmt.Errorf("github.repositories has %q twice", r))
			}
			seenRepo[strings.ToLower(r)] = true
		}
		if !strings.HasPrefix(g.Issuer, "https://") {
			errs = append(errs, fmt.Errorf("github.issuer %q must be an https URL", g.Issuer))
		}
		if g.Endpoint != "" && !strings.HasPrefix(g.Endpoint, "https://") {
			errs = append(errs, fmt.Errorf("github.endpoint %q must be an https URL", g.Endpoint))
		}
		if len(c.Roles) == 0 {
			errs = append(errs, errors.New("github needs roles: tokens go only to agents with a role"))
		}
		for role, rc := range c.Roles {
			if rc.Policy == "" || strings.ContainsAny(rc.Policy, ":/ ") {
				errs = append(errs, fmt.Errorf("roles.%s.policy %q must be a ghmint policy name (required with github)", role, rc.Policy))
			}
		}
	}
	return errors.Join(errs...)
}

var (
	rolePattern = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
	repoPattern = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]*[A-Za-z0-9])?/[A-Za-z0-9._-]+$`)
)

type address struct {
	role, addr string
	isRole     bool // from roles, not listen
}

// addresses lists listen (role "") and the roles' addresses, in a fixed order.
func (c Config) addresses() []address {
	var as []address
	if c.Listen != "" {
		as = append(as, address{addr: c.Listen})
	}
	roles := make([]string, 0, len(c.Roles))
	for r := range c.Roles {
		roles = append(roles, r)
	}
	sort.Strings(roles)
	for _, r := range roles {
		as = append(as, address{role: r, addr: c.Roles[r].Listen, isRole: true})
	}
	return as
}

func keyBlobPath(c *Config) *string {
	if c.GitHub == nil {
		return nil
	}
	return &c.GitHub.KeyBlob
}

func logPath(c *Config) *string {
	if c.Log == nil {
		return nil
	}
	return &c.Log.Path
}

// internalAllowlist is the parsed allow_internal.
type internalAllowlist struct {
	addrPorts []netip.AddrPort
	prefixes  []netip.Prefix
}

func parseAllowInternal(entries []string) (internalAllowlist, error) {
	var l internalAllowlist
	var errs []error
	for _, e := range entries {
		if ap, err := netip.ParseAddrPort(e); err == nil {
			l.addrPorts = append(l.addrPorts, netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port()))
			continue
		}
		if p, err := netip.ParsePrefix(e); err == nil {
			l.prefixes = append(l.prefixes, netip.PrefixFrom(p.Addr().Unmap(), p.Bits()).Masked())
			continue
		}
		errs = append(errs, fmt.Errorf("allow_internal %q must be IP:port or a CIDR prefix", e))
	}
	return l, errors.Join(errs...)
}

func (l internalAllowlist) allows(ap netip.AddrPort) bool {
	for _, a := range l.addrPorts {
		if a == ap {
			return true
		}
	}
	for _, p := range l.prefixes {
		if p.Contains(ap.Addr()) {
			return true
		}
	}
	return false
}
