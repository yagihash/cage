package dispatch

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/goccy/go-yaml"

	"github.com/yagihash/cage/internal/gate"
	"github.com/yagihash/cage/internal/proxy"
	"github.com/yagihash/cage/internal/quota"
)

// DefaultDevelopers is how many developers run at once when dispatch.yaml
// does not say.
const DefaultDevelopers = 2

// Config is dispatch.yaml, kept in the cages repository beside review.yaml
// and gate.yaml.
//
//	agent: agent.yaml          # the developer's agent.yaml (it has the state store's data_dir)
//	prompt: prompts/developer.md
//	repository: yagihash/cage
//	reviewer: yagihash-cage-reviewer   # the reviewer App's slug, without [bot]
//	user: yagihash             # the user's GitHub login
//	developers: 2              # optional; how many developers run at once
//	interval: 60s              # optional; the time between rounds
//	events: true               # optional; run a round at once when GitHub tells a task's pull request changed (set at start)
//	usage: {five_hour: 95, seven_day: 98}   # optional; the percent of a window at which every agent is held
//	ci: {check: ci-ok, app: github-actions} # optional; the CI check and its App, as in gate.yaml
//	ci_workflow: .github/workflows/ci.yml   # optional; the workflow that makes the CI check, gate.ci_workflow
//
// The file is read again each round. Of what it says, developers,
// interval and usage take effect at once; the rest (reviewer, user and
// the CI's too) is what the dispatcher started with, and a change of it is
// logged and takes effect after a restart.
type Config struct {
	// Agent is the developer's agent.yaml.
	Agent string `yaml:"agent"`
	// Prompt is the developer's instructions, which a developer is started
	// with (a later part reads it at each start).
	Prompt string `yaml:"prompt"`
	// Repository is the repository the tasks are for, owner/name.
	Repository string `yaml:"repository"`
	// Reviewer is the reviewer App's slug, without [bot], and User the
	// user's login: whose change requests wake a developer. Neither has a
	// default.
	Reviewer string `yaml:"reviewer"`
	User     string `yaml:"user"`
	// Developer is the developer App's slug, without [bot]: its comments
	// that start with review.RereviewMarker ask the reviewer to read a head
	// again, which makes it the reviewer's turn. Empty reads no such ask (a
	// dispatch.yaml from an older cage).
	Developer string `yaml:"developer,omitempty"`
	// Developers is how many developers run at once. Tasks that wait for a
	// review or for the user do not count. 0 starts nobody (a pause). Nil
	// means DefaultDevelopers.
	Developers *int `yaml:"developers"`
	// Interval is the time between rounds. Empty means 60s.
	Interval string `yaml:"interval"`
	// Events turns on GitHub's event subscriptions (a preview): dispatch
	// runs a round as soon as a pull request of a task changes, besides the
	// interval. Nil means on. It is what the dispatcher started with.
	Events *bool `yaml:"events,omitempty"`
	// Usage is, by window of the Claude account's usage, the percent at
	// which the agents are held. A window it
	// leaves out takes quota.DefaultLimits.
	Usage quota.Limits `yaml:"usage,omitempty"`
	// Planner is the planner's agent.yaml, PlannerPrompt its instructions
	// and Goals the goals.md it plans for.
	// The three go together; with none, there is no planner. They are what
	// the dispatcher started with.
	Planner       string `yaml:"planner"`
	PlannerPrompt string `yaml:"planner_prompt"`
	Goals         string `yaml:"goals"`
	// Report is the progress report; nil when there is none. It needs the
	// planner (its agent judges the goals), and is what the dispatcher
	// started with.
	Report *Report `yaml:"report,omitempty"`
	// CI is the check run whose result decides CI's turn, and the App that
	// reports it, as in gate.yaml and review.yaml (gate.DefaultCICheck and
	// gate.DefaultCIApp when it names none). It is what the dispatcher
	// started with.
	CI gate.CI `yaml:"ci"`
	// CIWorkflow is the workflow that makes the CI check, gate.ci_workflow
	// of cage.yaml: while a run of it on a head is queued or in progress,
	// CI's turn lasts longer. It is a glob, as for the gate: one that matches
	// more than CI (.github/workflows/*.yml) makes CI's turn last longer
	// for those runs too. Empty means gate.DefaultCIWorkflow. It is what
	// the dispatcher started with.
	CIWorkflow string `yaml:"ci_workflow,omitempty"`

	interval time.Duration
}

// Report is dispatch.yaml's report section: an issue that cage writes the
// progress report to, every Interval.
type Report struct {
	// Interval is the time between reports, 10m or more.
	Interval string `yaml:"interval"`
	// Repository is where the issue is, owner/name.
	Repository string `yaml:"repository"`
	// Title names the issue: the issue is found by it and by its author.
	Title string `yaml:"title"`
	// Author is the login (with [bot]) of the App that writes the issue.
	Author string `yaml:"author"`
	// GitHub is where the token comes from, as in gate.yaml, and TokenPolicy
	// the ghmint policy that gives it (the developer's: it has issues: write).
	GitHub      proxy.GitHubConfig `yaml:"github"`
	TokenPolicy string             `yaml:"token_policy"`
}

// MinReportInterval is the least time between reports: each is a model's run.
const MinReportInterval = 10 * time.Minute

// Every is Interval, parsed; zero when it is not a duration.
func (r Report) Every() time.Duration {
	d, _ := time.ParseDuration(r.Interval)
	return d
}

var repoPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9._-]+$`)

// ReviewerLogin is the reviewer App's login, as reviews name their author.
func (c Config) ReviewerLogin() string { return gate.BotLogin(c.Reviewer) }

// DeveloperLogin is the developer App's login, or "" when Developer is
// empty.
func (c Config) DeveloperLogin() string {
	if c.Developer == "" {
		return ""
	}
	return gate.BotLogin(c.Developer)
}

// LoadConfig reads dispatch.yaml. Relative paths are relative to it.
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
	for _, p := range []*string{&c.Agent, &c.Prompt, &c.Planner, &c.PlannerPrompt, &c.Goals} {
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
	if c.Interval == "" {
		c.Interval = "60s"
	}
	c.CI.SetDefaults()
	var errs []error
	if _, err := gate.CIWorkflowGlob(c.CIWorkflow); err != nil {
		errs = append(errs, err)
	}
	if c.interval, err = time.ParseDuration(c.Interval); err != nil || c.interval < 5*time.Second {
		errs = append(errs, fmt.Errorf("interval %q must be a duration of 5s or more", c.Interval))
	}
	if err := c.Usage.Check(); err != nil {
		errs = append(errs, err)
	}
	if c.Developers != nil && *c.Developers < 0 {
		errs = append(errs, fmt.Errorf("developers is %d; it must be 0 or more", *c.Developers))
	}
	if !repoPattern.MatchString(c.Repository) {
		errs = append(errs, fmt.Errorf("repository %q must be owner/name", c.Repository))
	}
	apps := map[string]string{"reviewer": c.Reviewer}
	if c.Developer != "" {
		apps["developer"] = c.Developer
	}
	errs = append(errs, gate.CheckWho(c.User, apps)...)
	for name, v := range map[string]string{"agent": c.Agent, "prompt": c.Prompt} {
		if v == "" {
			errs = append(errs, fmt.Errorf("%s is required", name))
		}
	}
	if (c.Planner == "") != (c.PlannerPrompt == "") || (c.Planner == "") != (c.Goals == "") {
		errs = append(errs, errors.New("planner, planner_prompt and goals go together"))
	}
	if r := c.Report; r != nil {
		switch {
		case c.Planner == "":
			errs = append(errs, errors.New("report needs the planner: its agent judges the goals"))
		case r.Every() < MinReportInterval:
			errs = append(errs, fmt.Errorf("report.interval %q must be a duration of %s or more", r.Interval, MinReportInterval))
		case !repoPattern.MatchString(r.Repository), r.Title == "", r.Author == "", r.TokenPolicy == "":
			errs = append(errs, errors.New("report needs a repository (owner/name), a title, an author and a token_policy"))
		}
	}
	if err := errors.Join(errs...); err != nil {
		return c, fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}

// MaxDevelopers is how many developers may run at once.
func (c Config) MaxDevelopers() int {
	if c.Developers == nil {
		return DefaultDevelopers
	}
	return *c.Developers
}

// EventsOn reports whether the event subscriptions are used.
func (c Config) EventsOn() bool { return c.Events == nil || *c.Events }

// IntervalDuration is Interval, parsed.
func (c Config) IntervalDuration() time.Duration { return c.interval }

// fixed is what a change of the file does not change until a restart.
// Events is among them: cage up starts the event subscriptions or not
// when it starts. So are the CI's: the GitHub client that reads CI is made
// at start.
func (c Config) fixed() [13]string {
	report := ""
	if c.Report != nil {
		report = fmt.Sprintf("%+v", *c.Report)
	}
	return [13]string{c.Agent, c.Prompt, c.Repository, c.Reviewer, c.Developer, c.User, c.Planner, c.PlannerPrompt, c.Goals, report, strconv.FormatBool(c.EventsOn()), fmt.Sprintf("%+v", c.CI), c.CIWorkflowPath()}
}

// CIWorkflowPath is CIWorkflow, or gate.DefaultCIWorkflow when it is empty.
func (c Config) CIWorkflowPath() string {
	if c.CIWorkflow == "" {
		return gate.DefaultCIWorkflow
	}
	return c.CIWorkflow
}
