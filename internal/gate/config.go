package gate

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/goccy/go-yaml"

	"github.com/yagihash/cage/internal/policy"
	"github.com/yagihash/cage/internal/proxy"
)

// Config is gate.yaml: whom the gate watches and how it gets its token.
type Config struct {
	// GitHub is where the gate's token comes from, as in proxy.yaml; its
	// repositories are the ones watched.
	GitHub proxy.GitHubConfig `yaml:"github"`
	// User is the login of the user, whose approval key changes need.
	User string `yaml:"user"`
	// Reviewer is the reviewer App's login (yagihash-cage-reviewer[bot]).
	Reviewer string `yaml:"reviewer"`
	// App is the gate App's slug (yagihash-cage-gate): its check runs are
	// the gate's.
	App string `yaml:"app"`
	// TokenPolicy is the ghmint policy that gives the gate's token
	// (cage-gate).
	TokenPolicy string `yaml:"token_policy"`
	// CI is the check run that must pass, and the App that reports it.
	CI struct {
		Check string `yaml:"check"`
		App   string `yaml:"app"`
	} `yaml:"ci"`
	// Policy is the project's policy (package cage.project). Empty means
	// none. A relative path is relative to gate.yaml.
	Policy string `yaml:"policy"`
	// Interval is the time between rounds, 60s by default. Reads that have
	// not changed cost no rate limit (conditional requests).
	Interval string `yaml:"interval"`

	interval time.Duration
}

// LoadConfig reads gate.yaml and fills in the defaults.
func LoadConfig(path string) (Config, error) {
	var c Config
	b, err := os.ReadFile(path)
	if err != nil {
		return c, err
	}
	if err := yaml.NewDecoder(bytes.NewReader(b), yaml.DisallowUnknownField()).Decode(&c); err != nil {
		return c, fmt.Errorf("%s: %w", path, err)
	}
	dir := filepath.Dir(path)
	for _, p := range []*string{&c.Policy, &c.GitHub.KeyBlob} {
		if *p == "" {
			continue
		}
		if rest, ok := strings.CutPrefix(*p, "~/"); ok {
			home, err := os.UserHomeDir()
			if err != nil {
				return c, err
			}
			*p = filepath.Join(home, rest)
		}
		if !filepath.IsAbs(*p) {
			*p = filepath.Join(dir, *p)
		}
	}
	if c.App == "" {
		c.App = "yagihash-cage-gate"
	}
	if c.TokenPolicy == "" {
		c.TokenPolicy = "cage-gate"
	}
	if c.CI.Check == "" {
		c.CI.Check = "ci-ok"
	}
	if c.CI.App == "" {
		c.CI.App = "github-actions"
	}
	if c.Interval == "" {
		c.Interval = "60s"
	}
	var errs []error
	if c.interval, err = time.ParseDuration(c.Interval); err != nil || c.interval < 5*time.Second {
		errs = append(errs, fmt.Errorf("interval %q must be a duration of 5s or more", c.Interval))
	}
	if len(c.GitHub.Repositories) == 0 {
		errs = append(errs, errors.New("github.repositories is required"))
	}
	if c.GitHub.Issuer == "" {
		errs = append(errs, errors.New("github.issuer is required"))
	}
	if c.User == "" || strings.HasSuffix(c.User, "[bot]") {
		errs = append(errs, errors.New("user must be the user's login"))
	}
	if !strings.HasSuffix(c.Reviewer, "[bot]") {
		errs = append(errs, errors.New("reviewer must be the reviewer App's login, ending in [bot]"))
	}
	if err := errors.Join(errs...); err != nil {
		return c, fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}

// IntervalDuration is Interval, parsed.
func (c Config) IntervalDuration() time.Duration { return c.interval }

// ProjectPolicy reads Policy, or returns nil for none.
func (c Config) ProjectPolicy() (*policy.Module, error) {
	if c.Policy == "" {
		return nil, nil
	}
	b, err := os.ReadFile(c.Policy)
	if err != nil {
		return nil, err
	}
	return &policy.Module{Name: c.Policy, Source: string(b)}, nil
}
