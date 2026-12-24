package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/yagihash/cage/internal/config"
	"github.com/yagihash/cage/internal/gate"
)

const prUsage = `usage: cage pr approve [-R owner/name] [--base BRANCH] PR HEAD BODY_FILE
       cage pr request-changes [-R owner/name] [--base BRANCH] PR HEAD BODY_FILE

In a project directory whose cage.yaml has operator: {approve: true}, the
operator reviews a cage task's pull request in the user's place, with the
user's gh login. The review is bound to HEAD, the commit that was read (7 or
more hex characters): a push since then means read it again. BODY_FILE is
the review's text (what was read, and why it passes or what to change); -
reads it from the standard input. -R is needed when the project has more
than one repository. --base is the branch the diff was read against: it is
needed once the base of the pull request was changed, and the review is
refused when the base is another one.

It refuses unless the pull request is open, its branch is a cage/* branch of
the repository, cage's developer App opened it, and its head still starts
with HEAD. It never merges, and never adds a +1`

// runPR is cage pr: the operator's review in the user's place.
func runPR(ctx context.Context, env Env, args []string) error {
	sub, rest := subcommand(args)
	event := map[string]string{"approve": "APPROVE", "request-changes": "REQUEST_CHANGES"}[sub]
	if event == "" {
		if sub == "" {
			// Without a subcommand, only the help is answered.
			if err := parseAll(newFlagSet(env, "pr", "cage pr", prUsage), args); err != nil {
				return err
			}
		}
		return errors.New(prUsage)
	}
	fs := newFlagSet(env, "pr", "cage pr "+sub, prUsage)
	repo := fs.String("R", "", "the repository, owner/name (needed when the project has more than one)")
	base := fs.String("base", "", "the branch the diff was read against (needed once the pull request's base was changed)")
	if err := fs.Parse(rest); err != nil {
		return err
	}
	if fs.NArg() != 3 {
		return errors.New(prUsage)
	}
	n, head, bodyFile := fs.Arg(0), strings.ToLower(fs.Arg(1)), fs.Arg(2)
	if _, err := strconv.ParseUint(n, 10, 32); err != nil {
		return fmt.Errorf("not a pull request number: %s", n)
	}
	if len(head) < 7 || len(head) > 40 || strings.Trim(head, "0123456789abcdef") != "" {
		return fmt.Errorf("HEAD must be 7 to 40 hex characters: %s", fs.Arg(1))
	}
	wd, err := env.Getwd()
	if err != nil {
		return err
	}
	w, err := config.Load(wd)
	if err != nil {
		return err
	}
	p := w.Project
	if !p.Operator.Approve {
		return fmt.Errorf("%s has no operator: {approve: true}: the user has not let the operator review in their place", config.ProjectFile)
	}
	r, err := prRepo(*repo, p.Repositories)
	if err != nil {
		return err
	}
	body, err := readReviewBody(env, bodyFile)
	if err != nil {
		return err
	}
	if strings.TrimSpace(string(body)) == "" {
		return errors.New("the review's text is empty")
	}

	out, err := env.gh(ctx, "api", "--hostname", "github.com", "user", "--jq", ".login")
	if err != nil {
		return err
	}
	if login := strings.TrimSpace(string(out)); !strings.EqualFold(login, p.GitHub.User) {
		return fmt.Errorf("gh is logged in as %s, not the user %s of %s", login, p.GitHub.User, config.ProjectFile)
	}
	out, err = env.gh(ctx, "api", "--hostname", "github.com", "repos/"+r+"/pulls/"+n)
	if err != nil {
		return err
	}
	var pr struct {
		State string `json:"state"`
		User  struct {
			Login string `json:"login"`
		} `json:"user"`
		Base struct {
			Ref string `json:"ref"`
		} `json:"base"`
		Head struct {
			Ref  string `json:"ref"`
			SHA  string `json:"sha"`
			Repo *struct {
				FullName string `json:"full_name"`
			} `json:"repo"`
		} `json:"head"`
	}
	if err := json.Unmarshal(out, &pr); err != nil {
		return fmt.Errorf("reading #%s: %w", n, err)
	}
	switch dev := gate.BotLogin(p.GitHub.Apps.Developer.Slug); {
	case pr.State != "open":
		return fmt.Errorf("%s#%s is %s", r, n, pr.State)
	case !strings.HasPrefix(pr.Head.Ref, "cage/") || pr.Head.Repo == nil || !strings.EqualFold(pr.Head.Repo.FullName, r):
		return fmt.Errorf("%s#%s is not a cage task's pull request (branch %s)", r, n, printable(pr.Head.Ref))
	case !strings.EqualFold(pr.User.Login, dev):
		return fmt.Errorf("%s#%s was opened by %s, not cage's developer App %s", r, n, printable(pr.User.Login), dev)
	case len(pr.Head.SHA) != 40 || !strings.HasPrefix(strings.ToLower(pr.Head.SHA), head):
		return fmt.Errorf("%s#%s's head is now %.12s, not %s: read it again", r, n, printable(pr.Head.SHA), head)
	case *base != "" && pr.Base.Ref != *base:
		return fmt.Errorf("%s#%s goes into %s now, not %s: read it again", r, n, printable(pr.Base.Ref), printable(*base))
	}
	if *base == "" {
		// With the same head, another base is another diff: which one was
		// read is the operator's to say.
		out, err := env.gh(ctx, "api", "--hostname", "github.com", "--paginate", "repos/"+r+"/issues/"+n+"/timeline?per_page=100",
			"--jq", `.[] | select(.event == "base_ref_changed" or .event == "automatic_base_change_succeeded") | .event`)
		if err != nil {
			return err
		}
		if strings.TrimSpace(string(out)) != "" {
			return fmt.Errorf("the base of %s#%s was changed, to %s: read the diff against it, and name it with --base", r, n, printable(pr.Base.Ref))
		}
	}
	// The review names the commit, so a push after the read cannot make
	// it count for a head that was not read.
	if _, err := env.gh(ctx, "api", "--hostname", "github.com", "--method", "POST", "repos/"+r+"/pulls/"+n+"/reviews",
		"-f", "commit_id="+pr.Head.SHA, "-f", "event="+event, "-f", "body="+string(body)); err != nil {
		return err
	}
	did := map[string]string{"APPROVE": "approved", "REQUEST_CHANGES": "requested changes on"}[event]
	fmt.Fprintf(env.Stdout, "%s %s#%s at %.12s\n", did, r, n, pr.Head.SHA)
	return nil
}

// maxReviewBody is the most a review's text may hold, as GitHub takes it.
const maxReviewBody = 65536

// readReviewBody reads the review's text from path, or the standard input for -.
func readReviewBody(env Env, path string) ([]byte, error) {
	var r io.Reader = env.Stdin
	if path != "-" {
		f, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		r = f
	}
	b, err := io.ReadAll(io.LimitReader(r, maxReviewBody+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxReviewBody {
		return nil, fmt.Errorf("the review's text is longer than %d bytes", maxReviewBody)
	}
	return b, nil
}

// prRepo is the repository named by -R, which must be one of the project's,
// or the project's one repository.
func prRepo(flag string, repos []string) (string, error) {
	if flag == "" {
		if len(repos) != 1 {
			return "", fmt.Errorf("the project has %d repositories: name one with -R", len(repos))
		}
		return repos[0], nil
	}
	i := slices.IndexFunc(repos, func(r string) bool { return strings.EqualFold(r, flag) })
	if i < 0 {
		return "", fmt.Errorf("%s is not one of the project's repositories (%s)", flag, strings.Join(repos, ", "))
	}
	return repos[i], nil
}
