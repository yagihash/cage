package identity

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yagihash/cage/internal/identity/identitytest"
)

func TestMain(m *testing.M) {
	identitytest.RunIfFake()
	os.Exit(m.Run())
}

const (
	fakeGood     = identitytest.Good
	fakeWrongKey = identitytest.WrongKey
	fakeGarbage  = identitytest.Garbage
	fakeFlood    = identitytest.Flood
	fakeFail     = identitytest.Fail
)

func fake(t *testing.T, name string) string { return identitytest.Fake(t, name) }

func digestOf(s string) []byte {
	d := sha256.Sum256([]byte(s))
	return d[:]
}

func TestCreateOpenAndSign(t *testing.T) {
	ctx := context.Background()
	helper := fake(t, fakeGood)
	blob := filepath.Join(t.TempDir(), "id-token.blob")

	created, err := Create(ctx, helper, blob)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	opened, err := Open(ctx, helper, blob)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if !created.Public().(*ecdsa.PublicKey).Equal(opened.Public()) {
		t.Fatal("Open returned another key than Create")
	}

	digest := digestOf("header.payload")
	sig, err := opened.Sign(rand.Reader, digest, crypto.SHA256)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	if !ecdsa.VerifyASN1(opened.Public().(*ecdsa.PublicKey), digest, sig) {
		t.Error("the signature does not verify")
	}
}

func TestCreateNeverReplacesAKey(t *testing.T) {
	ctx := context.Background()
	helper := fake(t, fakeGood)
	blob := filepath.Join(t.TempDir(), "id-token.blob")
	if _, err := Create(ctx, helper, blob); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(blob)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Create(ctx, helper, blob); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("second Create error = %v, want a refusal", err)
	}
	// A dangling link counts as existing too: never write through it.
	link := filepath.Join(t.TempDir(), "link.blob")
	if err := os.Symlink(filepath.Join(t.TempDir(), "elsewhere"), link); err != nil {
		t.Fatal(err)
	}
	if _, err := Create(ctx, helper, link); err == nil {
		t.Error("Create wrote through a dangling link")
	}
	after, err := os.ReadFile(blob)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Error("the blob changed")
	}
}

func TestSignRefusesWhatItCannotSign(t *testing.T) {
	ctx := context.Background()
	s, err := Create(ctx, fake(t, fakeGood), filepath.Join(t.TempDir(), "k.blob"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Sign(rand.Reader, digestOf("x"), crypto.SHA384); err == nil {
		t.Error("Sign accepted SHA-384")
	}
	if _, err := s.Sign(rand.Reader, digestOf("x"), nil); err == nil {
		t.Error("Sign accepted nil options")
	}
	if _, err := s.Sign(rand.Reader, []byte("short"), crypto.SHA256); err == nil {
		t.Error("Sign accepted a short digest")
	}
}

func TestSignCatchesAHelperWithAnotherKey(t *testing.T) {
	ctx := context.Background()
	helper := fake(t, fakeWrongKey)
	s, err := Create(ctx, helper, filepath.Join(t.TempDir(), "k.blob"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Sign(rand.Reader, digestOf("x"), crypto.SHA256); err == nil || !strings.Contains(err.Error(), "does not verify") {
		t.Errorf("Sign error = %v, want a signature that does not verify", err)
	}
}

func TestOpenRefusesBadHelpers(t *testing.T) {
	ctx := context.Background()
	blob := placeBlob(t)
	for name, want := range map[string]string{
		fakeGarbage: "malformed public key",
		fakeFlood:   "printed more than",
		fakeFail:    "the Secure Enclave is not available",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Open(ctx, fake(t, name), blob)
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("Open error = %v, want %q", err, want)
			}
		})
	}
	if _, err := Open(ctx, filepath.Join(t.TempDir(), "missing"), blob); err == nil {
		t.Error("Open accepted a missing helper")
	}
}

func TestFindHelper(t *testing.T) {
	t.Run("env", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), HelperName)
		t.Setenv(HelperEnv, p)
		got, err := FindHelper()
		if err != nil || got != p {
			t.Errorf("FindHelper() = %q, %v; want %q", got, err, p)
		}
	})
	t.Run("relative env", func(t *testing.T) {
		t.Setenv(HelperEnv, "bin/cage-se")
		if _, err := FindHelper(); err == nil {
			t.Error("FindHelper accepted a relative path")
		}
	})
	t.Run("path", func(t *testing.T) {
		dir := t.TempDir()
		p := filepath.Join(dir, HelperName)
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv(HelperEnv, "")
		t.Setenv("PATH", dir)
		got, err := FindHelper()
		if err != nil || got != p {
			t.Errorf("FindHelper() = %q, %v; want %q", got, err, p)
		}
	})
	t.Run("missing", func(t *testing.T) {
		t.Setenv(HelperEnv, "")
		t.Setenv("PATH", t.TempDir())
		if _, err := FindHelper(); err == nil || !strings.Contains(err.Error(), HelperEnv) {
			t.Errorf("FindHelper error = %v, want a hint about %s", err, HelperEnv)
		}
	})
}

// TestSecureEnclave runs against the real cage-se when CAGE_SE_TEST names
// it. It needs a Mac with a Secure Enclave, so CI does not run it.
//
//	swiftc -O se/cage-se.swift -o /tmp/cage-se && CAGE_SE_TEST=/tmp/cage-se go test ./internal/identity -run SecureEnclave
func TestSecureEnclave(t *testing.T) {
	helper := os.Getenv("CAGE_SE_TEST")
	if helper == "" {
		t.Skip("set CAGE_SE_TEST to a built cage-se to run against the Secure Enclave")
	}
	ctx := context.Background()
	blob := filepath.Join(t.TempDir(), "id-token.blob")
	s, err := Create(ctx, helper, blob)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	fi, err := os.Stat(blob)
	if err != nil {
		t.Fatal(err)
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		t.Errorf("the blob has mode %v, want 0600", perm)
	}
	if _, err := Create(ctx, helper, blob); err == nil {
		t.Error("Create replaced a key")
	}
	opened, err := Open(ctx, helper, blob)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if !s.Public().(*ecdsa.PublicKey).Equal(opened.Public()) {
		t.Fatal("Open returned another key")
	}
	digest := digestOf("header.payload")
	sig, err := opened.Sign(rand.Reader, digest, crypto.SHA256)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	if !ecdsa.VerifyASN1(opened.Public().(*ecdsa.PublicKey), digest, sig) {
		t.Error("the signature does not verify")
	}
}

func TestCreateSaysWhatToDoWithATornBlob(t *testing.T) {
	blob := filepath.Join(t.TempDir(), "k.blob")
	_, err := Create(context.Background(), fake(t, identitytest.Torn), blob)
	if err == nil || !strings.Contains(err.Error(), blob) || !strings.Contains(err.Error(), "cage key show") {
		t.Errorf("Create error = %v, want the blob and what to do", err)
	}
	if _, err := os.Stat(blob); err != nil {
		t.Errorf("the blob was removed: %v", err)
	}
}

func TestEveryHelperCallHasATimeLimit(t *testing.T) {
	old := helperTimeout
	helperTimeout = 200 * time.Millisecond
	t.Cleanup(func() { helperTimeout = old })
	helper := fake(t, identitytest.Hang)
	missing := filepath.Join(t.TempDir(), "k.blob")
	placed := placeBlob(t)
	for name, call := range map[string]func() error{
		"create": func() error { _, err := Create(context.Background(), helper, missing); return err },
		"open":   func() error { _, err := Open(context.Background(), helper, placed); return err },
	} {
		start := time.Now()
		if err := call(); err == nil || !strings.Contains(err.Error(), "did not finish") {
			t.Errorf("%s: error = %v, want a timeout", name, err)
		}
		if d := time.Since(start); d > 5*time.Second {
			t.Errorf("%s took %v", name, d)
		}
	}
}

func TestOpenRefusesAnExposedBlob(t *testing.T) {
	ctx := context.Background()
	helper := fake(t, fakeGood)
	dir := t.TempDir()
	blob := filepath.Join(dir, "k.blob")
	if _, err := Create(ctx, helper, blob); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(blob, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(ctx, helper, blob); err == nil || !strings.Contains(err.Error(), "chmod 600") {
		t.Errorf("0644 blob: error = %v", err)
	}
	if err := os.Chmod(blob, 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.blob")
	if err := os.Symlink(blob, link); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(ctx, helper, link); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Errorf("linked blob: error = %v", err)
	}
	if _, err := Open(ctx, helper, blob); err != nil {
		t.Errorf("0600 blob: %v", err)
	}
}

// placeBlob puts a 0600 file where Open expects a blob, for helpers that do
// not read it.
func placeBlob(t *testing.T) string {
	t.Helper()
	blob := filepath.Join(t.TempDir(), "k.blob")
	if err := os.WriteFile(blob, []byte("blob"), 0o600); err != nil {
		t.Fatal(err)
	}
	return blob
}
