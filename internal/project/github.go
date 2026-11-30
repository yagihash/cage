// Package project gathers the facts a project's setup needs and checks the
// GitHub side a project runs on (ADR-053). It reads only: the operator's
// skill writes the setup, with the user's identity, and cage up refuses a
// repository that does not pass (ADR-019).
package project

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// ErrNotFound is GitHub's 404.
var ErrNotFound = errors.New("not found on GitHub")

// GitHub reads GitHub's REST API with the user's own login (withToken
// gives one that reads with another token).
type GitHub struct {
	// Base is the API's URL, https://api.github.com.
	Base string
	// Token is the user's token (gh auth token).
	Token      func(context.Context) (string, error)
	HTTPClient *http.Client
}

// maxBody bounds what is read of one answer.
const maxBody = 4 << 20

func (g *GitHub) get(ctx context.Context, path, accept string) ([]byte, error) {
	tok, err := g.Token(ctx)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(g.Base, "/")+"/"+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Accept", accept)
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	resp, err := g.HTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxBody {
		return nil, fmt.Errorf("GET %s: the answer is too long", path)
	}
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return nil, fmt.Errorf("GET %s: %w", path, ErrNotFound)
	case resp.StatusCode/100 != 2:
		return nil, fmt.Errorf("GET %s: %s", path, resp.Status)
	}
	return b, nil
}

func (g *GitHub) getJSON(ctx context.Context, path string, v any) error {
	b, err := g.get(ctx, path, "application/vnd.github+json")
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("GET %s: %w", path, err)
	}
	return nil
}

// Repository is what GitHub says of a repository.
type Repository struct {
	ID             int64  `json:"id"`
	FullName       string `json:"full_name"`
	DefaultBranch  string `json:"default_branch"`
	AllowAutoMerge bool   `json:"allow_auto_merge"`
	Owner          struct {
		ID int64 `json:"id"`
	} `json:"owner"`
}

// Repository reads repo (owner/name).
func (g *GitHub) Repository(ctx context.Context, repo string) (Repository, error) {
	var r Repository
	err := g.getJSON(ctx, "repos/"+repo, &r)
	if err == nil && (r.ID <= 0 || r.Owner.ID <= 0 || r.FullName == "" || r.DefaultBranch == "") {
		err = fmt.Errorf("GET repos/%s: the answer has no name, IDs or default branch", repo)
	}
	return r, err
}

// Rule is one rule in effect on a branch, or one of a ruleset.
type Rule struct {
	Type       string          `json:"type"`
	Parameters json.RawMessage `json:"parameters"`
	// RulesetID is the ruleset a rule in effect on a branch comes from.
	RulesetID int64 `json:"ruleset_id"`
}

// BranchRules reads the rules in effect on branch, from every ruleset.
func (g *GitHub) BranchRules(ctx context.Context, repo, branch string) ([]Rule, error) {
	var rs []Rule
	if err := g.getJSON(ctx, "repos/"+repo+"/rules/branches/"+url.PathEscape(branch)+"?per_page=100", &rs); err != nil {
		return nil, err
	}
	if len(rs) >= 100 {
		return nil, fmt.Errorf("%s has 100 rules or more in effect on %s", repo, branch)
	}
	return rs, nil
}

// Ruleset is a ruleset in full.
type Ruleset struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	Target      string `json:"target"`
	Enforcement string `json:"enforcement"`
	Conditions  struct {
		RefName *struct {
			Include []string `json:"include"`
			Exclude []string `json:"exclude"`
		} `json:"ref_name"`
	} `json:"conditions"`
	Rules []Rule `json:"rules"`
	// BypassActors is nil when GitHub does not show them: it shows them
	// only to who may edit the ruleset.
	BypassActors *[]struct {
		ActorID   int64  `json:"actor_id"`
		ActorType string `json:"actor_type"`
	} `json:"bypass_actors"`
}

// Rulesets reads every ruleset that applies to repo, its owner's too, in
// full.
func (g *GitHub) Rulesets(ctx context.Context, repo string) ([]Ruleset, error) {
	var list []struct {
		ID int64 `json:"id"`
	}
	if err := g.getJSON(ctx, "repos/"+repo+"/rulesets?includes_parents=true&per_page=100", &list); err != nil {
		return nil, err
	}
	if len(list) >= 100 {
		return nil, fmt.Errorf("%s has 100 rulesets or more", repo)
	}
	out := make([]Ruleset, 0, len(list))
	for _, l := range list {
		r, err := g.Ruleset(ctx, repo, l.ID)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}

// Ruleset reads one ruleset that applies to repo, in full.
func (g *GitHub) Ruleset(ctx context.Context, repo string, id int64) (Ruleset, error) {
	var r Ruleset
	err := g.getJSON(ctx, fmt.Sprintf("repos/%s/rulesets/%d?includes_parents=true", repo, id), &r)
	return r, err
}

// withToken is g reading with tok instead of the user's token.
func (g *GitHub) withToken(tok string) *GitHub {
	c := *g
	c.Token = func(context.Context) (string, error) { return tok, nil }
	return &c
}

// App is what GitHub says of a GitHub App.
type App struct {
	ID   int64  `json:"id"`
	Slug string `json:"slug"`
}

// App reads the App slug. A private App is seen only with an installation
// token (or a classic personal token).
func (g *GitHub) App(ctx context.Context, slug string) (App, error) {
	var a App
	err := g.getJSON(ctx, "apps/"+url.PathEscape(slug), &a)
	return a, err
}

// File reads path on repo's default branch, as it is.
func (g *GitHub) File(ctx context.Context, repo, path string) (string, error) {
	b, err := g.get(ctx, "repos/"+repo+"/contents/"+path, "application/vnd.github.raw+json")
	return string(b), err
}

// Dir lists the names of the files in the directory path on repo's
// default branch.
func (g *GitHub) Dir(ctx context.Context, repo, path string) ([]string, error) {
	var es []struct {
		Name string `json:"name"`
		Type string `json:"type"`
	}
	if err := g.getJSON(ctx, "repos/"+repo+"/contents/"+path, &es); err != nil {
		return nil, err
	}
	var names []string
	for _, e := range es {
		if e.Type == "file" {
			names = append(names, e.Name)
		}
	}
	return names, nil
}
