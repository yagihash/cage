package review

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/goccy/go-yaml"

	"github.com/yagihash/cage/internal/proxy"
)

// Config is review.yaml: which pull requests the reviewer reviews and how
// it is started.
type Config struct {
	// GitHub is where cage review's token comes from (the reviewer role's,
	// to read pull requests), as in proxy.yaml; its repositories are the
	// ones watched.
	GitHub proxy.GitHubConfig `yaml:"github"`
	// Reviewer is the reviewer App's login (yagihash-cage-reviewer[bot]).
	Reviewer string `yaml:"reviewer"`
	// User is the user's login, whom the reviewer asks for a review.
	User string `yaml:"user"`
	// Agent is the reviewer's agent.yaml: its own worktree, apart from the
	// developer's.
	Agent string `yaml:"agent"`
	// Role is the reviewer's role in proxy.yaml. Empty means review.
	Role string `yaml:"role"`
	// TokenPolicy is the ghmint policy of the reviewer's token. Empty means
	// cage-reviewer.
	TokenPolicy string `yaml:"token_policy"`
	// Prompt is the reviewer's instructions, appended to its system prompt.
	// It is read again at each launch.
	Prompt string `yaml:"prompt"`
	// AuditorPrompt is the auditor's, which is started instead of the
	// reviewer once a review goes back and forth too long (ADR-031). Empty
	// means no auditor.
	AuditorPrompt string `yaml:"auditor_prompt"`
	// LogDir keeps each review's result (claude's JSON output).
	LogDir string `yaml:"log_dir"`
	// Timeout is how long one review may take. Empty means 30m.
	Timeout string `yaml:"timeout"`
	// CI is the check run that must pass before a review, and the App that
	// reports it, as in gate.yaml.
	CI struct {
		Check string `yaml:"check"`
		App   string `yaml:"app"`
	} `yaml:"ci"`
	// Interval is the time between rounds. Empty means 60s.
	Interval string `yaml:"interval"`

	timeout, interval time.Duration
}

// LoadConfig reads review.yaml. Relative paths are relative to it.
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
	for _, p := range []*string{&c.Agent, &c.Prompt, &c.AuditorPrompt, &c.LogDir, &c.GitHub.KeyBlob} {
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
	if c.Role == "" {
		c.Role = "review"
	}
	if c.TokenPolicy == "" {
		c.TokenPolicy = "cage-reviewer"
	}
	if c.CI.Check == "" {
		c.CI.Check = "ci-ok"
	}
	if c.CI.App == "" {
		c.CI.App = "github-actions"
	}
	if c.Timeout == "" {
		c.Timeout = "30m"
	}
	if c.Interval == "" {
		c.Interval = "60s"
	}
	var errs []error
	if c.timeout, err = time.ParseDuration(c.Timeout); err != nil || c.timeout < time.Minute {
		errs = append(errs, fmt.Errorf("timeout %q must be a duration of 1m or more", c.Timeout))
	}
	if c.interval, err = time.ParseDuration(c.Interval); err != nil || c.interval < 5*time.Second {
		errs = append(errs, fmt.Errorf("interval %q must be a duration of 5s or more", c.Interval))
	}
	if len(c.GitHub.Repositories) == 0 {
		errs = append(errs, errors.New("github.repositories is required"))
	}
	if c.GitHub.Issuer == "" {
		errs = append(errs, errors.New("github.issuer is required"))
	}
	if !strings.HasSuffix(c.Reviewer, "[bot]") {
		errs = append(errs, errors.New("reviewer must be the reviewer App's login, ending in [bot]"))
	}
	if c.User == "" || strings.HasSuffix(c.User, "[bot]") {
		errs = append(errs, errors.New("user must be the user's login"))
	}
	for name, v := range map[string]string{"agent": c.Agent, "prompt": c.Prompt, "log_dir": c.LogDir} {
		if v == "" {
			errs = append(errs, fmt.Errorf("%s is required", name))
		}
	}
	if err := errors.Join(errs...); err != nil {
		return c, fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}

// TimeoutDuration is Timeout, parsed.
func (c Config) TimeoutDuration() time.Duration { return c.timeout }

// IntervalDuration is Interval, parsed.
func (c Config) IntervalDuration() time.Duration { return c.interval }

// Task is the message that starts the reviewer, or the auditor, on t.
func (c Config) Task(t Target) string {
	if t.Audit {
		return fmt.Sprintf("Audit pull request %d of %s (https://github.com/%s/pull/%d): the reviewer has requested changes on several head commits in a row. Its head commit, %s, is checked out in the working directory. The user's login is %s.",
			t.N, t.Repo, t.Repo, t.N, t.Head, c.User)
	}
	return fmt.Sprintf("Review pull request %d of %s (https://github.com/%s/pull/%d). Its head commit, %s, is checked out in the working directory. The user's login is %s.",
		t.N, t.Repo, t.Repo, t.N, t.Head, c.User)
}
