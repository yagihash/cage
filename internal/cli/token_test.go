package cli

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yagihash/cage/internal/identity"
	"github.com/yagihash/cage/internal/identity/identitytest"
)

// withKey makes a key with the fake helper and returns its JWK.
func withKey(t *testing.T) identity.JWK {
	t.Helper()
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv(identity.HelperEnv, identitytest.Fake(t, identitytest.Good))
	env, out, errb := testEnv(t.TempDir())
	if code := Main(context.Background(), []string{"cage", "key", "create"}, env); code != 0 {
		t.Fatalf("key create: code %d, stderr %q", code, errb.String())
	}
	var jwk identity.JWK
	if err := json.Unmarshal(out.Bytes(), &jwk); err != nil {
		t.Fatal(err)
	}
	return jwk
}

func publicKey(t *testing.T, k identity.JWK) *ecdsa.PublicKey {
	t.Helper()
	b, _ := json.Marshal(identity.JWKS{Keys: []identity.JWK{k}})
	set, err := identity.ParseJWKS(b)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := set.Keys[0].PublicKey()
	if err != nil {
		t.Fatal(err)
	}
	return pub
}

// fakeGH stands in for gh: it answers `gh api` for a few repositories.
func fakeGH(t *testing.T) func(context.Context, ...string) ([]byte, error) {
	t.Helper()
	return func(_ context.Context, args ...string) ([]byte, error) {
		prefix := []string{"api", "--hostname", "github.com", "-H", "Accept: application/vnd.github+json"}
		if len(args) != len(prefix)+1 || strings.Join(args[:len(prefix)], " ") != strings.Join(prefix, " ") {
			t.Errorf("gh %q", args)
			return nil, errors.New("unexpected arguments")
		}
		switch args[len(prefix)] {
		case "repos/yagihash/rivus", "repos/YAGIHASH/Rivus": // GitHub ignores case
			return []byte(`{"id":1360015006,"full_name":"yagihash/rivus","owner":{"id":1553908}}`), nil
		case "repos/o/limited":
			return nil, errors.New("gh: API rate limit exceeded (HTTP 403)")
		}
		return nil, errors.New("gh: Not Found (HTTP 404)")
	}
}

func TestTokenID(t *testing.T) {
	jwk := withKey(t)
	env, out, errb := testEnv(t.TempDir())
	env.GH = fakeGH(t)
	args := []string{"cage", "token", "id", "--issuer", "https://example.github.io/cages", "--aud", "https://ghmint.example.com", "--role", "dev", "--repo", "yagihash/rivus"}
	if code := Main(context.Background(), args, env); code != 0 {
		t.Fatalf("code %d, stderr %q", code, errb.String())
	}
	c, err := identity.Verify(strings.TrimSpace(out.String()), publicKey(t, jwk), jwk.Kid, time.Now(), time.Minute)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if c.RepositoryID != "1360015006" || c.RepositoryOwnerID != "1553908" || c.Subject != identity.MachineSubject("8A13C779-4D2F-5C65-A1EF-3D1A5E8A34B4") || c.Audience != "https://ghmint.example.com" {
		t.Errorf("claims = %+v", c)
	}
}

func TestTokenIDWithGivenIDs(t *testing.T) {
	jwk := withKey(t)
	env, out, errb := testEnv(t.TempDir())
	args := []string{"cage", "token", "id", "--issuer", "https://example.github.io/cages", "--aud", "a", "--role", "dev", "--repo", "o/private", "--repo-id", "7", "--owner-id", "8"}
	if code := Main(context.Background(), args, env); code != 0 {
		t.Fatalf("code %d, stderr %q", code, errb.String())
	}
	c, err := identity.Verify(strings.TrimSpace(out.String()), publicKey(t, jwk), jwk.Kid, time.Now(), time.Minute)
	if err != nil || c.RepositoryID != "7" || c.RepositoryOwnerID != "8" {
		t.Errorf("claims = %+v, %v", c, err)
	}
}

func TestTokenIDRefuses(t *testing.T) {
	withKey(t)
	gh := fakeGH(t)
	base := []string{"cage", "token", "id", "--issuer", "https://example.github.io/cages", "--aud", "a", "--role", "dev"}
	for name, c := range map[string]struct {
		args []string
		want string
	}{
		"private repo":  {append(base, "--repo", "o/private"), "Not Found (HTTP 404)"},
		"rate limit":    {append(base, "--repo", "o/limited"), "is gh logged in"},
		"bad name":      {append(base, "--repo", "o/r?x"), "characters GitHub allows"},
		"one id":        {append(base, "--repo", "yagihash/rivus", "--repo-id", "1"), "both --repo-id and --owner-id"},
		"no repo":       {base, "usage"},
		"no subcommand": {[]string{"cage", "token"}, "usage"},
	} {
		env, _, errb := testEnv(t.TempDir())
		env.GH = gh
		if code := Main(context.Background(), c.args, env); code != 1 || !strings.Contains(errb.String(), c.want) {
			t.Errorf("%s: code %d, stderr %q, want %q", name, code, errb.String(), c.want)
		}
	}
}

func TestJWKSExport(t *testing.T) {
	jwk := withKey(t)
	out := t.TempDir()
	args := []string{"cage", "jwks", "export", "--issuer", "https://example.github.io/cages", "--out", out}
	for range 2 {
		env, _, errb := testEnv(t.TempDir())
		if code := Main(context.Background(), args, env); code != 0 {
			t.Fatalf("code %d, stderr %q", code, errb.String())
		}
	}
	b, err := os.ReadFile(filepath.Join(out, "jwks.json"))
	if err != nil {
		t.Fatal(err)
	}
	set, err := identity.ParseJWKS(b)
	if err != nil {
		t.Fatal(err)
	}
	if len(set.Keys) != 1 || set.Keys[0] != jwk {
		t.Errorf("jwks = %s", b)
	}
	d, err := os.ReadFile(filepath.Join(out, ".well-known", "openid-configuration"))
	if err != nil {
		t.Fatal(err)
	}
	var disc identity.Discovery
	if err := json.Unmarshal(d, &disc); err != nil || disc.JWKSURI != "https://example.github.io/cages/jwks.json" {
		t.Errorf("discovery = %s (%v)", d, err)
	}

	// A second machine's key is added beside the first.
	second := withKey(t)
	env, _, errb := testEnv(t.TempDir())
	if code := Main(context.Background(), args, env); code != 0 {
		t.Fatalf("second key: code %d, stderr %q", code, errb.String())
	}
	b, _ = os.ReadFile(filepath.Join(out, "jwks.json"))
	if set, err = identity.ParseJWKS(b); err != nil || len(set.Keys) != 2 || set.Keys[0] != jwk || set.Keys[1] != second {
		t.Errorf("jwks after the second key = %s (%v)", b, err)
	}
}

func TestJWKSExportRefusesABrokenSet(t *testing.T) {
	withKey(t)
	out := t.TempDir()
	if err := os.WriteFile(filepath.Join(out, "jwks.json"), []byte(`{"keys":[{"kty":"RSA"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	env, _, errb := testEnv(t.TempDir())
	if code := Main(context.Background(), []string{"cage", "jwks", "export", "--issuer", "https://example.github.io/cages", "--out", out}, env); code != 1 {
		t.Errorf("code %d, stderr %q", code, errb.String())
	}
}

func TestTokenIDHasADefaultAudience(t *testing.T) {
	jwk := withKey(t)
	env, out, errb := testEnv(t.TempDir())
	args := []string{"cage", "token", "id", "--issuer", "https://example.github.io/cages", "--role", "dev", "--repo", "o/r", "--repo-id", "7", "--owner-id", "8"}
	if code := Main(context.Background(), args, env); code != 0 {
		t.Fatalf("code %d, stderr %q", code, errb.String())
	}
	c, err := identity.Verify(strings.TrimSpace(out.String()), publicKey(t, jwk), jwk.Kid, time.Now(), time.Minute)
	if err != nil || c.Audience != "sts.yagihash.dev" {
		t.Errorf("aud = %q, %v", c.Audience, err)
	}
}

func TestTokenIDUsesGitHubsName(t *testing.T) {
	jwk := withKey(t)
	env, out, errb := testEnv(t.TempDir())
	env.GH = fakeGH(t)
	args := []string{"cage", "token", "id", "--issuer", "https://example.github.io/cages", "--role", "dev", "--repo", "YAGIHASH/Rivus"}
	if code := Main(context.Background(), args, env); code != 0 {
		t.Fatalf("code %d, stderr %q", code, errb.String())
	}
	c, err := identity.Verify(strings.TrimSpace(out.String()), publicKey(t, jwk), jwk.Kid, time.Now(), time.Minute)
	if err != nil || c.Repository != "yagihash/rivus" || c.RepositoryOwner != "yagihash" {
		t.Errorf("claims = %+v, %v", c, err)
	}
	if !strings.Contains(errb.String(), "GitHub names YAGIHASH/Rivus yagihash/rivus") {
		t.Errorf("stderr = %q", errb.String())
	}
}

func TestJWKSExportKeepsToOneIssuer(t *testing.T) {
	withKey(t)
	out := t.TempDir()
	run := func(issuer string) (int, string) {
		env, _, errb := testEnv(t.TempDir())
		return Main(context.Background(), []string{"cage", "jwks", "export", "--issuer", issuer, "--out", out}, env), errb.String()
	}
	if code, errs := run("https://example.github.io/cages"); code != 0 {
		t.Fatalf("code %d, stderr %q", code, errs)
	}
	if _, err := os.Stat(filepath.Join(out, ".nojekyll")); err != nil {
		t.Errorf("no .nojekyll: %v", err)
	}
	if code, errs := run("https://example.github.io/cage"); code != 1 || !strings.Contains(errs, "check --issuer and --out") {
		t.Errorf("another issuer: code %d, stderr %q", code, errs)
	}
}

func TestJWKSExportRefusesUnknownDiscoveryMembers(t *testing.T) {
	withKey(t)
	out := t.TempDir()
	disc := filepath.Join(out, ".well-known", "openid-configuration")
	if err := os.MkdirAll(filepath.Dir(disc), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(disc, []byte(`{"issuer":"https://example.github.io/cages","scopes_supported":["openid"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	env, _, errb := testEnv(t.TempDir())
	if code := Main(context.Background(), []string{"cage", "jwks", "export", "--issuer", "https://example.github.io/cages", "--out", out}, env); code != 1 || !strings.Contains(errb.String(), "scopes_supported") {
		t.Errorf("code %d, stderr %q", code, errb.String())
	}
}

func TestTokenMintShowsOnlyThatItWorked(t *testing.T) {
	withKey(t)
	secret := "ghs_" + strings.Repeat("y", 36)
	var got url.Values
	mux := http.NewServeMux()
	mux.HandleFunc("POST sts.yagihash.dev/token", func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		got = r.PostForm
		fmt.Fprintf(w, `{"access_token":%q,"token_type":"Bearer","expires_in":3599}`, secret)
	})
	env, out, errb := testEnv(t.TempDir())
	env.HTTPClient = httptest.NewTestServer(t, mux).Client()
	args := []string{"cage", "token", "mint", "--issuer", "https://example.github.io/cages", "--role", "dev", "--repo", "o/r", "--repo-id", "7", "--owner-id", "8", "--policy", "cage-developer"}
	if code := Main(context.Background(), args, env); code != 0 {
		t.Fatalf("code %d, stderr %q", code, errb.String())
	}
	if got.Get("scope") != "o/r:cage-developer" || got.Get("assertion") == "" {
		t.Errorf("form = %v", got)
	}
	if strings.Contains(out.String()+errb.String(), secret) {
		t.Error("the token reached the terminal")
	}
	if !strings.Contains(out.String(), "ghmint gave a token for dev on o/r (cage-developer)") {
		t.Errorf("stdout = %q", out.String())
	}
	env, _, errb = testEnv(t.TempDir())
	withScheme := append(append([]string{}, args...), "--aud", "https://sts.yagihash.dev")
	if code := Main(context.Background(), withScheme, env); code != 1 || !strings.Contains(errb.String(), "not a host name") {
		t.Errorf("--aud with a scheme: code %d, stderr %q", code, errb.String())
	}
	env, _, errb = testEnv(t.TempDir())
	if code := Main(context.Background(), args[:len(args)-2], env); code != 1 || !strings.Contains(errb.String(), "usage") {
		t.Errorf("without --policy: code %d, stderr %q", code, errb.String())
	}
}

// In a cages repository's root, the issuer comes from cages.yaml.
func TestJWKSExportIssuerFromCagesYAML(t *testing.T) {
	withKey(t)
	root := t.TempDir()
	write := func(issuer string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, "cages.yaml"), []byte("version: 1\ngithub:\n  issuer: "+issuer+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	export := func(dir string, args ...string) (int, string) {
		env, _, errb := testEnv(dir)
		return Main(context.Background(), append([]string{"cage", "jwks", "export", "--out", ".pages"}, args...), env), errb.String()
	}

	write("https://example.github.io/cages")
	if code, e := export(root); code != 0 {
		t.Fatalf("code %d, stderr %q", code, e)
	}
	d, err := os.ReadFile(filepath.Join(root, ".pages", ".well-known", "openid-configuration"))
	var disc identity.Discovery
	if err != nil || json.Unmarshal(d, &disc) != nil || disc.Issuer != "https://example.github.io/cages" {
		t.Errorf("discovery = %s (%v)", d, err)
	}
	// The same issuer given again is fine; another is refused.
	if code, e := export(root, "--issuer", "https://example.github.io/cages"); code != 0 {
		t.Errorf("same issuer: code %d, stderr %q", code, e)
	}
	if code, e := export(root, "--issuer", "https://other.github.io/cages"); code != 1 || !strings.Contains(e, "is not github.issuer") {
		t.Errorf("other issuer: code %d, stderr %q", code, e)
	}
	// A broken cages.yaml is not passed over.
	write("http://example.github.io/cages")
	if code, e := export(root); code != 1 || !strings.Contains(e, "must be an https URL") {
		t.Errorf("broken cages.yaml: code %d, stderr %q", code, e)
	}
	// Outside a cages repository, --issuer is needed.
	if code, e := export(t.TempDir()); code != 1 || !strings.Contains(e, "no --issuer") {
		t.Errorf("no cages.yaml: code %d, stderr %q", code, e)
	}
}
