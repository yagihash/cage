package project

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yagihash/cage/internal/config"
)

func workspace(t *testing.T, repo string) *config.Workspace {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, "p")
	os.Mkdir(dir, 0o755)
	os.WriteFile(filepath.Join(root, config.RootFile), []byte("version: 1\ngithub: {issuer: "+issuer+"}\n"), 0o644)
	os.WriteFile(filepath.Join(dir, config.ProjectFile), []byte("name: p\nrepositories: ["+repo+"]\n"+
		"github: {user: alice, apps: {developer: {slug: a-dev, id: 1}, reviewer: {slug: a-review, id: 2}, gate: {slug: a-gate, id: 3}}}\n"+
		"developer: {port: 18201}\nreviewer: {port: 18202}\n"), 0o644)
	w, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func TestGather(t *testing.T) {
	info, err := Gather(context.Background(), fakeGitHub(t, goodRoutes()), workspace(t, "o/r"), "sts.example.com", Machine{UUID: "UUID", Host: "mbp"}, "o/cages", nil)
	if err != nil {
		t.Fatal(err)
	}
	want := testInfo()
	want.Host = "mbp"
	if info.Host != "mbp" || info.Issuer != issuer || info.Audience != "sts.example.com" || !strings.HasPrefix(info.MachineSubject, "cage:machine:") ||
		info.User != "alice" || info.CagesRepository != "o/cages" || len(info.Repositories) != 1 || info.Repositories[0] != want.Repositories[0] {
		t.Errorf("info = %+v", info)
	}
	if len(info.Roles) != 4 {
		t.Fatalf("roles = %+v", info.Roles)
	}
	for i, r := range info.Roles {
		if r != want.Roles[i] {
			t.Errorf("role %d = %+v, want %+v", i, r, want.Roles[i])
		}
	}
	now := time.Unix(1700000000, 0)
	c, err := info.claims(info.Roles[2], info.Repositories[0], now)
	if err != nil {
		t.Fatal(err)
	}
	// Every claim of a real ID token, so that a policy sees what ghmint does.
	if c["cage_role"] != "gate" || c["repository_owner"] != "o" || c["repository_id"] != "10" || c["iss"] != issuer ||
		c["cage_host"] != "mbp" || c["iat"] != float64(now.Unix()) || c["exp"] != float64(now.Add(5*time.Minute).Unix()) || c["jti"] == "" || c["sub"] != info.MachineSubject {
		t.Errorf("claims = %v", c)
	}
}

// A repository GitHub names otherwise (renamed, moved) is not taken as it is.
func TestGatherRenamed(t *testing.T) {
	routes := goodRoutes()
	routes["repos/o/old"] = routes["repos/o/r"]
	if _, err := Gather(context.Background(), fakeGitHub(t, routes), workspace(t, "o/old"), "a", Machine{UUID: "U"}, "", nil); err == nil || !strings.Contains(err.Error(), "GitHub names o/old o/r") {
		t.Errorf("Gather = %v", err)
	}
}
