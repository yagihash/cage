package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yagihash/cage/internal/config"
)

const prHead = "0123456789abcdef0123456789abcdef01234567"

// prProject is a project directory whose cage.yaml lets the operator
// approve, unless approve is false, and a review body file in it.
func prProject(t *testing.T, approve bool) (dir, body string) {
	t.Helper()
	dir = writeProject(t)
	if approve {
		f, err := os.OpenFile(filepath.Join(dir, config.ProjectFile), os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteString("operator: {approve: true}\n"); err != nil {
			t.Fatal(err)
		}
		f.Close()
	}
	body = filepath.Join(t.TempDir(), "body.md")
	if err := os.WriteFile(body, []byte("I read it.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir, body
}

// prGH answers as GitHub would for login and the pull request pr (JSON),
// and records the review posted.
func prGH(login, pr string, posted *[]string, baseChanges ...string) func(context.Context, ...string) ([]byte, error) {
	return func(_ context.Context, args ...string) ([]byte, error) {
		switch a := strings.Join(args, " "); {
		case a == "api --hostname github.com user --jq .login":
			return []byte(login + "\n"), nil
		case a == "api --hostname github.com repos/yagihash/rivus/pulls/7":
			return []byte(pr), nil
		case strings.HasPrefix(a, "api --hostname github.com --paginate repos/yagihash/rivus/issues/7/timeline"):
			return []byte(strings.Join(baseChanges, "\n")), nil
		case strings.HasPrefix(a, "api --hostname github.com --method POST repos/yagihash/rivus/pulls/7/reviews "):
			*posted = append(*posted, a)
			return []byte("{}"), nil
		}
		return nil, errors.New("unexpected gh " + strings.Join(args, " "))
	}
}

const cagePR = `{"state":"open","base":{"ref":"main"},"user":{"login":"a-dev[bot]"},"head":{"ref":"cage/00012-x","sha":"` + prHead + `","repo":{"full_name":"yagihash/rivus"}}}`

func TestPRApprove(t *testing.T) {
	dir, body := prProject(t, true)
	env, out, errb := testEnv(dir)
	var posted []string
	env.GH = prGH("alice", cagePR, &posted)
	if code := Main(context.Background(), []string{"cage", "pr", "approve", "7", "0123456", body}, env); code != 0 {
		t.Fatalf("code %d: %s", code, errb.String())
	}
	if len(posted) != 1 || !strings.Contains(posted[0], "-f commit_id="+prHead+" -f event=APPROVE -f body=I read it.") {
		t.Errorf("posted %q", posted)
	}
	if !strings.Contains(out.String(), "approved yagihash/rivus#7 at 0123456789ab") {
		t.Errorf("stdout %q", out.String())
	}
}

func TestPRRequestChangesFromStdin(t *testing.T) {
	dir, _ := prProject(t, true)
	env, _, errb := testEnv(dir)
	env.Stdin = strings.NewReader("Fix the test.\n")
	var posted []string
	env.GH = prGH("ALICE", cagePR, &posted)
	if code := Main(context.Background(), []string{"cage", "pr", "request-changes", "-R", "YAGIHASH/rivus", "7", prHead, "-"}, env); code != 0 {
		t.Fatalf("code %d: %s", code, errb.String())
	}
	if len(posted) != 1 || !strings.Contains(posted[0], "-f event=REQUEST_CHANGES -f body=Fix the test.") {
		t.Errorf("posted %q", posted)
	}
}

// The same head merges another diff into another base: once the base was
// changed, the operator says which one the diff was read against.
func TestPRApproveNamesTheBaseOnceItWasChanged(t *testing.T) {
	for name, c := range map[string]struct {
		flags   []string
		changes []string
		want    string // of the refusal; empty: it is posted
	}{
		"never changed":                       {nil, nil, ""},
		"never changed, and named":            {[]string{"--base", "main"}, nil, ""},
		"changed, and not named":              {nil, []string{"automatic_base_change_succeeded"}, "name it with --base"},
		"changed, and named":                  {[]string{"--base", "main"}, []string{"base_ref_changed"}, ""},
		"read against the base it had before": {[]string{"--base", "cage/00012-x/1"}, []string{"base_ref_changed"}, "goes into main now, not cage/00012-x/1"},
	} {
		t.Run(name, func(t *testing.T) {
			dir, body := prProject(t, true)
			env, _, errb := testEnv(dir)
			var posted []string
			env.GH = prGH("alice", cagePR, &posted, c.changes...)
			code := Main(context.Background(), append(append([]string{"cage", "pr", "approve"}, c.flags...), "7", "0123456", body), env)
			if ok := c.want == ""; ok != (code == 0) || ok != (len(posted) == 1) || !strings.Contains(errb.String(), c.want) {
				t.Errorf("code %d, posted %q, stderr %q", code, posted, errb.String())
			}
		})
	}
}

func TestPRUnknownSubcommand(t *testing.T) {
	env, _, errb := testEnv(t.TempDir())
	if code := Main(context.Background(), []string{"cage", "pr", "aprove", "7", "0123456", "f"}, env); code == 0 || !strings.Contains(errb.String(), "usage: cage pr approve") {
		t.Errorf("code %d, stderr %q", code, errb.String())
	}
}

func TestPRRefuses(t *testing.T) {
	other := func(from, to string) string { return strings.Replace(cagePR, from, to, 1) }
	for name, c := range map[string]struct {
		approve bool
		login   string
		pr      string
		args    []string
		want    string
	}{
		"not delegated":       {false, "alice", cagePR, nil, "operator: {approve: true}"},
		"another login":       {true, "bob", cagePR, nil, "logged in as bob"},
		"closed":              {true, "alice", other(`"open"`, `"closed"`), nil, "is closed"},
		"not a cage branch":   {true, "alice", other("cage/00012-x", "tagpr-from-v1"), nil, "not a cage task's"},
		"a fork":              {true, "alice", other(`"full_name":"yagihash/rivus"`, `"full_name":"x/rivus"`), nil, "not a cage task's"},
		"a deleted head repo": {true, "alice", other(`"repo":{"full_name":"yagihash/rivus"}`, `"repo":null`), nil, "not a cage task's"},
		"another author":      {true, "alice", other("a-dev[bot]", "alice"), nil, "not cage's developer App"},
		"pushed since":        {true, "alice", other(prHead, "f"+prHead[1:]), nil, "read it again"},
		"another repository":  {true, "alice", cagePR, []string{"-R", "yagihash/other"}, "not one of the project's"},
		"no head":             {true, "alice", cagePR, []string{"7", "012", "x"}, "7 to 40 hex"},
		"not a number":        {true, "alice", cagePR, []string{"seven", "0123456", "x"}, "not a pull request number"},
		"an empty body":       {true, "alice", cagePR, []string{"7", "0123456", "-"}, "is empty"},
	} {
		t.Run(name, func(t *testing.T) {
			dir, body := prProject(t, c.approve)
			env, _, errb := testEnv(dir)
			var posted []string
			env.GH = prGH(c.login, c.pr, &posted)
			args := c.args
			if len(args) == 0 || args[0] == "-R" {
				args = append(args, "7", "0123456", body)
			}
			if code := Main(context.Background(), append([]string{"cage", "pr", "approve"}, args...), env); code == 0 {
				t.Fatalf("passed")
			}
			if !strings.Contains(errb.String(), c.want) {
				t.Errorf("stderr %q, want %q", errb.String(), c.want)
			}
			if len(posted) > 0 {
				t.Errorf("posted %q", posted)
			}
		})
	}
}
