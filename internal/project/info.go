package project

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/yagihash/cage/internal/config"
	"github.com/yagihash/cage/internal/identity"
)

// Info is what a project's setup fills in: the values with one right
// answer, which the operator's skill takes from cage rather than look up
// or guess.
type Info struct {
	Project string `json:"project"`
	// Issuer and Audience are the ID tokens' iss and aud: a ghmint policy's
	// issuer, and where ghmint is.
	Issuer   string `json:"issuer"`
	Audience string `json:"audience"`
	// MachineSubject is the sub of this machine's ID tokens.
	MachineSubject string `json:"machine_subject"`
	// Host is this machine's host name: the cage_host claim.
	Host string `json:"cage_host"`
	// User is the user's GitHub login.
	User         string           `json:"user"`
	Repositories []RepositoryInfo `json:"repositories"`
	Roles        []RoleInfo       `json:"roles"`
	// CagesRepository is the GitHub repository of the cages repository
	// (owner/name), or empty when it has none.
	CagesRepository string `json:"cages_repository"`
	// OtherCagesRepositories are the further GitHub repositories its
	// remotes name: cage cannot tell which of them the user pushes to.
	OtherCagesRepositories []string `json:"other_cages_repositories,omitempty"`
	// CagesRepositoryError says why cage cannot tell where the cages
	// repository is on GitHub, if it cannot.
	CagesRepositoryError string `json:"cages_repository_error,omitempty"`
}

// RepositoryInfo is a target repository as ghmint's claims name it.
type RepositoryInfo struct {
	Name          string `json:"name"`
	ID            string `json:"id"`
	OwnerID       string `json:"owner_id"`
	DefaultBranch string `json:"default_branch"`
}

// RoleInfo is one role's App and its ghmint policy.
type RoleInfo struct {
	Role string `json:"role"`
	// CageRole is the role's cage_role claim.
	CageRole string `json:"cage_role"`
	// Policy is the ghmint policy: .github/ghmint/<policy>.rego in each
	// target repository.
	Policy string `json:"ghmint_policy"`
	App    string `json:"app"`
	// Agent says whether the role is an agent's (config.Role.Agent).
	Agent bool `json:"agent"`
	// AppID is the App's ID: a ruleset's integration_id for its checks.
	AppID int64 `json:"app_id"`
	// ReadOnly says the role's policy gives read only: the planner's
	// (whose App is empty: ghmint's default one) and the reviewer agent's.
	ReadOnly bool `json:"read_only,omitempty"`
}

// Machine is where cage runs, as its ID tokens tell it.
type Machine struct {
	UUID string
	Host string
}

// Gather reads the facts of w's project. audience is the resolved one
// (cages.yaml's, or cage's default); cagesRepo is the cages repository on
// GitHub ("" for none), or cagesErr why it is not known.
func Gather(ctx context.Context, gh *GitHub, w *config.Workspace, audience string, m Machine, cagesRepo string, cagesErr error) (Info, error) {
	info := Info{
		Project:         w.Project.Name,
		Issuer:          w.Root.GitHub.Issuer,
		Audience:        audience,
		MachineSubject:  identity.MachineSubject(m.UUID),
		Host:            m.Host,
		User:            w.Project.GitHub.User,
		CagesRepository: cagesRepo,
	}
	if cagesErr != nil {
		info.CagesRepositoryError = cagesErr.Error()
	}
	for _, name := range w.Project.Repositories {
		r, err := gh.Repository(ctx, name)
		if err != nil {
			return Info{}, err
		}
		if r.FullName != name {
			return Info{}, fmt.Errorf("GitHub names %s %s; write that in %s", name, r.FullName, config.ProjectFile)
		}
		info.Repositories = append(info.Repositories, RepositoryInfo{
			Name: r.FullName, ID: fmt.Sprint(r.ID), OwnerID: fmt.Sprint(r.Owner.ID), DefaultBranch: r.DefaultBranch,
		})
	}
	for _, role := range config.Roles {
		// The ID is cage.yaml's: GitHub does not show a private App to the
		// user's login.
		app := w.Project.GitHub.Apps.Of(role.Name)
		info.Roles = append(info.Roles, RoleInfo{Role: role.Name, CageRole: role.CageRole, Policy: role.Policy, App: app.Slug, AppID: app.ID, Agent: role.Agent})
	}
	// The reviewer agent's own token, in its sandbox: the reviewer's App,
	// read only. The role "reviewer" above is cage review's, which posts.
	rv := w.Project.GitHub.Apps.Of("reviewer")
	info.Roles = append(info.Roles, RoleInfo{Role: "reviewer-agent", CageRole: config.ReviewerRole, Policy: config.ReviewerReadPolicy, App: rv.Slug, AppID: rv.ID, Agent: true, ReadOnly: true})
	if w.Project.Planner != nil {
		info.Roles = append(info.Roles, RoleInfo{Role: "planner", CageRole: config.PlannerRole, Policy: config.PlannerPolicy, Agent: true, ReadOnly: true})
	}
	return info, nil
}

// claims are the claims of an ID token of this machine for role on repo,
// issued at now, as ghmint gets them: the input of a ghmint policy. Every
// claim identity.Issue puts in a token is here.
func (info Info) claims(role RoleInfo, repo RepositoryInfo, now time.Time) (map[string]any, error) {
	owner, _, _ := strings.Cut(repo.Name, "/")
	jti := make([]byte, 16)
	if _, err := rand.Read(jti); err != nil {
		return nil, err
	}
	c := identity.Claims{
		Issuer: info.Issuer, Subject: info.MachineSubject, Audience: info.Audience,
		IssuedAt: now.Unix(), NotBefore: now.Unix(), Expiry: now.Add(identity.TokenLifetime).Unix(), ID: hex.EncodeToString(jti),
		Repository: repo.Name, RepositoryID: repo.ID, RepositoryOwner: owner, RepositoryOwnerID: repo.OwnerID,
		Role: role.CageRole, Host: info.Host,
	}
	b, err := json.Marshal(c)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	return m, nil
}
