package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yagihash/cage/internal/agent"
	"github.com/yagihash/cage/internal/config"
	"github.com/yagihash/cage/internal/identity"
	"github.com/yagihash/cage/internal/identity/identitytest"
)

func TestMain(m *testing.M) {
	identitytest.RunIfFake()
	agent.PredictableTaskNamesForTests()
	os.Exit(m.Run())
}

func TestKeyCreateAndShow(t *testing.T) {
	data := t.TempDir()
	t.Setenv("XDG_DATA_HOME", data)
	t.Setenv(identity.HelperEnv, identitytest.Fake(t, identitytest.Good))
	ctx := context.Background()

	env, out, errb := testEnv(t.TempDir())
	if code := Main(ctx, []string{"cage", "key", "create"}, env); code != 0 {
		t.Fatalf("create: code %d, stderr %q", code, errb.String())
	}
	var created identity.JWK
	if err := json.Unmarshal(out.Bytes(), &created); err != nil {
		t.Fatalf("create printed %q: %v", out.String(), err)
	}
	if created.Kid == "" || created.Alg != "ES256" {
		t.Errorf("created JWK = %+v", created)
	}
	keys := filepath.Join(data, "cage", "keys")
	fi, err := os.Stat(keys)
	if err != nil {
		t.Fatal(err)
	}
	if perm := fi.Mode().Perm(); perm != 0o700 {
		t.Errorf("%s has mode %v, want 0700", keys, perm)
	}
	if _, err := os.Stat(filepath.Join(keys, keyFile)); err != nil {
		t.Errorf("no blob: %v", err)
	}

	env, out, errb = testEnv(t.TempDir())
	if code := Main(ctx, []string{"cage", "key", "show"}, env); code != 0 {
		t.Fatalf("show: code %d, stderr %q", code, errb.String())
	}
	var shown identity.JWK
	if err := json.Unmarshal(out.Bytes(), &shown); err != nil {
		t.Fatal(err)
	}
	if shown != created {
		t.Errorf("show = %+v, want %+v", shown, created)
	}
	if want := identity.MachineSubject("8A13C779-4D2F-5C65-A1EF-3D1A5E8A34B4"); !strings.Contains(errb.String(), "sub "+want) {
		t.Errorf("show stderr = %q, want the sub %s", errb.String(), want)
	}

	env, _, errb = testEnv(t.TempDir())
	if code := Main(ctx, []string{"cage", "key", "create"}, env); code != 1 || !strings.Contains(errb.String(), "never replaces a key") {
		t.Errorf("second create: code %d, stderr %q", code, errb.String())
	}
}

func TestKeyBlobFlagIsRelativeToTheWorkingDirectory(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv(identity.HelperEnv, identitytest.Fake(t, identitytest.Good))
	wd := t.TempDir()
	if err := os.Chmod(wd, 0o700); err != nil {
		t.Fatal(err)
	}
	env, _, errb := testEnv(wd)
	if code := Main(context.Background(), []string{"cage", "key", "create", "--blob", "k.blob"}, env); code != 0 {
		t.Fatalf("code %d, stderr %q", code, errb.String())
	}
	if _, err := os.Stat(filepath.Join(wd, "k.blob")); err != nil {
		t.Errorf("no blob in the working directory: %v", err)
	}
}

func TestKeyRefusesALooseKeyDirectory(t *testing.T) {
	data := t.TempDir()
	t.Setenv("XDG_DATA_HOME", data)
	t.Setenv(identity.HelperEnv, identitytest.Fake(t, identitytest.Good))
	keys := filepath.Join(data, "cage", "keys")
	if err := os.MkdirAll(keys, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(keys, 0o755); err != nil {
		t.Fatal(err)
	}
	env, _, errb := testEnv(t.TempDir())
	if code := Main(context.Background(), []string{"cage", "key", "create"}, env); code != 1 || !strings.Contains(errb.String(), "accessible only by its owner") {
		t.Errorf("code %d, stderr %q", code, errb.String())
	}
	if _, err := os.Stat(filepath.Join(keys, keyFile)); err == nil {
		t.Error("a key was created in a loose directory")
	}
}

func TestKeyUsage(t *testing.T) {
	for _, args := range [][]string{{"cage", "key"}, {"cage", "key", "rotate"}, {"cage", "key", "show", "extra"}} {
		env, _, errb := testEnv(t.TempDir())
		if code := Main(context.Background(), args, env); code != 1 {
			t.Errorf("%v: code %d, stderr %q", args, code, errb.String())
		}
	}
}

func TestKeyRefusesABlobInALooseDirectory(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv(identity.HelperEnv, identitytest.Fake(t, identitytest.Good))
	wd := t.TempDir()
	if err := os.Chmod(wd, 0o755); err != nil {
		t.Fatal(err)
	}
	env, _, errb := testEnv(wd)
	if code := Main(context.Background(), []string{"cage", "key", "create", "--blob", "k.blob"}, env); code != 1 || !strings.Contains(errb.String(), "private directory") {
		t.Errorf("code %d, stderr %q", code, errb.String())
	}
	if _, err := os.Stat(filepath.Join(wd, "k.blob")); err == nil {
		t.Error("a blob was created in a loose directory")
	}
}

func TestKeyShowRefusesALooseKeyDirectory(t *testing.T) {
	data := t.TempDir()
	t.Setenv("XDG_DATA_HOME", data)
	t.Setenv(identity.HelperEnv, identitytest.Fake(t, identitytest.Good))
	env, _, errb := testEnv(t.TempDir())
	if code := Main(context.Background(), []string{"cage", "key", "create"}, env); code != 0 {
		t.Fatalf("create: code %d, stderr %q", code, errb.String())
	}
	if err := os.Chmod(filepath.Join(data, "cage", "keys"), 0o755); err != nil {
		t.Fatal(err)
	}
	env, _, errb = testEnv(t.TempDir())
	if code := Main(context.Background(), []string{"cage", "key", "show"}, env); code != 1 || !strings.Contains(errb.String(), "accessible only by its owner") {
		t.Errorf("show: code %d, stderr %q", code, errb.String())
	}
}

func TestKeyShowWithoutAKey(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv(identity.HelperEnv, identitytest.Fake(t, identitytest.Good))
	env, _, errb := testEnv(t.TempDir())
	if code := Main(context.Background(), []string{"cage", "key", "show"}, env); code != 1 || !strings.Contains(errb.String(), "cage key create") {
		t.Errorf("code %d, stderr %q", code, errb.String())
	}
}

func TestKeyShowWithAnEmptyKeyDirectory(t *testing.T) {
	data := t.TempDir()
	t.Setenv("XDG_DATA_HOME", data)
	t.Setenv(identity.HelperEnv, identitytest.Fake(t, identitytest.Good))
	if err := os.MkdirAll(filepath.Join(data, "cage", "keys"), 0o700); err != nil {
		t.Fatal(err)
	}
	env, _, errb := testEnv(t.TempDir())
	if code := Main(context.Background(), []string{"cage", "key", "show"}, env); code != 1 || !strings.Contains(errb.String(), "cage key create") {
		t.Errorf("code %d, stderr %q", code, errb.String())
	}
}

func TestUpRefusesAWritableRoot(t *testing.T) {
	data := t.TempDir()
	t.Setenv("XDG_DATA_HOME", data)
	root := filepath.Join(data, "cage")
	if err := os.Mkdir(root, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0o777); err != nil {
		t.Fatal(err)
	}
	dir := writeProject(t)
	env, _, errb := testEnv(dir)
	if code := Main(context.Background(), []string{"cage", "up"}, env); code != 1 || !strings.Contains(errb.String(), "others must not be able to write") {
		t.Errorf("code %d, stderr %q", code, errb.String())
	}
}

func writeProject(t *testing.T) string {
	t.Helper()
	dir, _ := writeProjectPorts(t)
	return dir
}

// writeProjectPorts is writeProject on two ports that are free now, so that
// the tests do not need 18201 and 18202 (a cage up of the user's may hold
// them). It returns the developer's port.
func writeProjectPorts(t *testing.T) (string, int) {
	t.Helper()
	var ports []int
	for range 2 {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Skip(err)
		}
		ports = append(ports, ln.Addr().(*net.TCPAddr).Port)
		defer ln.Close() // both held until both are chosen, so they differ
	}
	project := strings.NewReplacer("{port: 18201}", fmt.Sprintf("{port: %d}", ports[0]), "{port: 18202}", fmt.Sprintf("{port: %d}", ports[1])).Replace(testProject)
	base := t.TempDir()
	if err := os.WriteFile(filepath.Join(base, config.RootFile), []byte(testRoot), 0o644); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(base, "rivus")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, config.ProjectFile), []byte(project), 0o644); err != nil {
		t.Fatal(err)
	}
	writeTestPrompts(t, dir)
	return dir, ports[0]
}

// A valid cages.yaml and cage.yaml for cage up's tests.
const (
	testRoot    = "version: 1\ngithub:\n  issuer: https://example.github.io/cages\n"
	testProject = "name: rivus\nrepositories: [yagihash/rivus]\ngithub: {user: alice, apps: {developer: {slug: a-dev, id: 1}, reviewer: {slug: a-review, id: 2}, gate: {slug: a-gate, id: 3}}}\ndeveloper: {port: 18201}\nreviewer: {port: 18202}\n"
)

// writeTestPrompts puts the prompts cage up requires into the project dir.
func writeTestPrompts(t *testing.T, dir string) {
	t.Helper()
	for _, f := range []string{config.DeveloperPrompt, config.ReviewerPrompt} {
		p := filepath.Join(dir, f)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}
