package proxy

import (
	"bytes"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"

	"github.com/goccy/go-yaml"
)

// Config is the content of proxy.yaml, the proxy's own configuration (ADR-015).
type Config struct {
	// Listen is the address to accept proxy connections on: a loopback IP address and a port.
	Listen string `yaml:"listen"`
	// CADir holds the local CA. A relative path is relative to the config file.
	CADir string `yaml:"ca_dir"`
	// AllowInternal lists the internal destinations (loopback, link-local,
	// private and similar addresses) the proxy may still connect to. Each
	// entry is an IP address and port ("127.0.0.1:5432") or a CIDR prefix
	// ("10.1.2.0/24", any port). Every other internal destination is refused.
	AllowInternal []string `yaml:"allow_internal"`
	// Log configures the access log. Without it, nothing is logged.
	Log *LogConfig `yaml:"log"`
}

// Which bodies the access log keeps.
const (
	// BodiesNone keeps no bodies, only their sizes. It is the default:
	// most bytes are model prompts and telemetry, which tell little about
	// what an agent did to the outside world.
	BodiesNone = "none"
	// BodiesAll keeps every request and response body, up to MaxBodyBytes.
	BodiesAll = "all"
)

// LogConfig configures the access log (ADR-018).
type LogConfig struct {
	// Path is the JSON Lines file. A relative path is relative to the config file.
	Path string `yaml:"path"`
	// Bodies is BodiesNone (the default) or BodiesAll.
	Bodies string `yaml:"bodies"`
	// MaxBodyBytes is how much of each request and response body is kept
	// when bodies are kept; omitted, DefaultMaxBodyBytes.
	MaxBodyBytes *int `yaml:"max_body_bytes"`
}

// maxBodyBytes is how much of each body the log keeps: 0 unless bodies are kept.
func (l *LogConfig) maxBodyBytes() int {
	if l.Bodies != BodiesAll {
		return 0
	}
	if l.MaxBodyBytes == nil {
		return DefaultMaxBodyBytes
	}
	return *l.MaxBodyBytes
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
	for _, p := range []*string{&c.CADir, logPath(&c)} {
		if p == nil || *p == "" || filepath.IsAbs(*p) {
			continue
		}
		abs, err := filepath.Abs(filepath.Join(filepath.Dir(path), *p))
		if err != nil {
			return c, err
		}
		*p = abs
	}
	if err := c.Validate(); err != nil {
		return c, fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}

// Validate checks a configuration.
func (c Config) Validate() error {
	var errs []error
	if c.Listen == "" {
		errs = append(errs, errors.New("listen is required"))
	} else if ap, err := netip.ParseAddrPort(c.Listen); err != nil {
		// A name such as "localhost" is refused: what it resolves to is not under the config's control.
		errs = append(errs, fmt.Errorf("listen %q must be a loopback IP address and a port, such as 127.0.0.1:18080", c.Listen))
	} else if !ap.Addr().IsLoopback() {
		// The proxy decrypts traffic and will hold tokens; nothing outside this machine may reach it.
		errs = append(errs, fmt.Errorf("listen %q: the proxy listens only on a loopback address", c.Listen))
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
		if c.Log.MaxBodyBytes != nil && *c.Log.MaxBodyBytes < 0 {
			errs = append(errs, errors.New("log.max_body_bytes must not be negative"))
		}
		switch c.Log.Bodies {
		case "", BodiesNone, BodiesAll:
		default:
			errs = append(errs, fmt.Errorf("log.bodies %q must be %q or %q", c.Log.Bodies, BodiesNone, BodiesAll))
		}
	}
	return errors.Join(errs...)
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
