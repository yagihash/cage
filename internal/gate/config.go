package gate

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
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
	// Reviewer is the reviewer App's slug, without [bot]
	// (ADR-054).
	Reviewer string `yaml:"reviewer"`
	// App is the gate App's slug: its check runs are the gate's.
	App string `yaml:"app"`
	// TagprApp is the slug of the App that runs tagpr, without [bot]: its
	// release pull request needs no reviewer, only the user's approval.
	// Empty means none.
	TagprApp string `yaml:"tagpr_app,omitempty"`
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
	// Tasks is the agent.yaml of the project's developers, whose state store
	// says which head of a task's pull request may pass
	// (ADR-057). Empty reads no tasks. A relative path
	// is relative to gate.yaml.
	Tasks string `yaml:"tasks,omitempty"`
	// Interval is the time between rounds, 60s by default. Reads that have
	// not changed cost no rate limit (conditional requests).
	Interval string `yaml:"interval"`
	// Stops are the commands whose failure stops every pull request
	// (ADR-064), from cage.yaml's gate.stops. They need Tasks: they run
	// on a checkout from the project's base clone.
	Stops []StopCommand `yaml:"stops,omitempty"`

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
	for _, p := range []*string{&c.Policy, &c.GitHub.KeyBlob, &c.Tasks} {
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
	if err := ValidateStops(c.Stops); err != nil {
		errs = append(errs, err)
	}
	if len(c.Stops) > 0 && c.Tasks == "" {
		errs = append(errs, errors.New("stops need tasks: they run on a checkout from the project's base clone"))
	}
	if len(c.GitHub.Repositories) == 0 {
		errs = append(errs, errors.New("github.repositories is required"))
	}
	if c.GitHub.Issuer == "" {
		errs = append(errs, errors.New("github.issuer is required"))
	}
	errs = append(errs, CheckWho(c.User, map[string]string{"reviewer": c.Reviewer, "app": c.App})...)
	errs = append(errs, CheckTagprApp(c.TagprApp)...)
	if err := errors.Join(errs...); err != nil {
		return c, fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}

// ReviewerLogin is the reviewer App's login, as reviews name their author.
func (c Config) ReviewerLogin() string { return BotLogin(c.Reviewer) }

// BotLogin is the login of the App with slug: the slug and [bot].
func BotLogin(slug string) string { return slug + "[bot]" }

var (
	// GitHub gives App slugs in lower case, and the gate finds its own check
	// runs by comparing the slug as it is.
	slugPattern  = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)
	loginPattern = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?$`)
)

// CheckWho checks the user's login and the Apps' slugs (field name to
// slug) of a part's configuration. The slugs are written without [bot], and
// none has a default (ADR-054).
func CheckWho(user string, apps map[string]string) []error {
	var errs []error
	if !loginPattern.MatchString(user) {
		errs = append(errs, fmt.Errorf("user %q must be the user's GitHub login", user))
	}
	names := make([]string, 0, len(apps))
	for n := range apps {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if !slugPattern.MatchString(apps[n]) {
			errs = append(errs, fmt.Errorf("%s %q must be the App's slug: lower case, without [bot]", n, apps[n]))
		}
	}
	return errs
}

// CheckTagprApp checks the slug of the App that runs tagpr, which may be
// empty.
func CheckTagprApp(slug string) []error {
	if slug == "" || slugPattern.MatchString(slug) {
		return nil
	}
	return []error{fmt.Errorf("tagpr_app %q must be the App's slug: lower case, without [bot]", slug)}
}

// TagprLogin is the login of the App that runs tagpr, or "" for none.
func TagprLogin(slug string) string {
	if slug == "" {
		return ""
	}
	return BotLogin(slug)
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
