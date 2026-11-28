// Package identitytest provides a fake cage-se for tests. The test binary
// acts as the fake when it runs under one of the names below: call RunIfFake
// first in TestMain, and Fake to get a path to the helper. The fake keeps a
// software ECDSA key as PKCS #8 in the blob file, so tests run without a
// Secure Enclave (and on Linux).
package identitytest

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Names the fake answers to.
const (
	Good     = "fake-cage-se"
	WrongKey = "fake-cage-se-wrong-key" // signs with a key other than the one it reports
	Garbage  = "fake-cage-se-garbage"   // prints something that is not hex
	Flood    = "fake-cage-se-flood"     // prints far more than cage reads
	Fail     = "fake-cage-se-fail"      // fails with a message on stderr
	Torn     = "fake-cage-se-torn"      // writes the blob on create, then prints garbage
	Hang     = "fake-cage-se-hang"      // never answers
)

// RunIfFake runs the fake and exits when the process was started under one
// of the fake names.
func RunIfFake() {
	switch name := filepath.Base(os.Args[0]); name {
	case Good, WrongKey, Garbage, Flood, Fail, Torn, Hang:
		os.Exit(run(name, os.Args[1:]))
	}
}

// Fake returns a path to the test binary under name, in a temporary directory.
func Fake(t *testing.T, name string) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), name)
	if err := os.Symlink(exe, p); err != nil {
		t.Fatal(err)
	}
	return p
}

func run(name string, args []string) int {
	fail := func(format string, a ...any) int {
		fmt.Fprintf(os.Stderr, "cage-se: "+format+"\n", a...)
		return 1
	}
	if len(os.Environ()) != 0 {
		return fail("the environment is not empty")
	}
	if len(args) != 2 {
		return fail("usage")
	}
	switch name {
	case Garbage:
		fmt.Println("not hex")
		return 0
	case Flood:
		fmt.Print(strings.Repeat("00", 1<<16))
		return 0
	case Fail:
		return fail("the Secure Enclave is not available")
	case Hang:
		// Not select {}: the runtime would end that as a deadlock.
		time.Sleep(time.Hour)
		return 0
	}
	command, blob := args[0], args[1]
	load := func() (*ecdsa.PrivateKey, error) {
		der, err := os.ReadFile(blob)
		if err != nil {
			return nil, err
		}
		k, err := x509.ParsePKCS8PrivateKey(der)
		if err != nil {
			return nil, err
		}
		ek, ok := k.(*ecdsa.PrivateKey)
		if !ok {
			return nil, fmt.Errorf("not an ECDSA key")
		}
		return ek, nil
	}
	printPublic := func(k *ecdsa.PrivateKey) int {
		b, err := k.PublicKey.Bytes()
		if err != nil {
			return fail("public key: %v", err)
		}
		fmt.Println(hex.EncodeToString(b[1:]))
		return 0
	}
	switch command {
	case "create":
		k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return fail("generate: %v", err)
		}
		der, err := x509.MarshalPKCS8PrivateKey(k)
		if err != nil {
			return fail("marshal: %v", err)
		}
		f, err := os.OpenFile(blob, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return fail("cannot create %s: %v", blob, err)
		}
		if _, err := f.Write(der); err != nil {
			return fail("write: %v", err)
		}
		if err := f.Close(); err != nil {
			return fail("close: %v", err)
		}
		if name == Torn {
			fmt.Println("torn")
			return 0
		}
		return printPublic(k)
	case "public-key":
		k, err := load()
		if err != nil {
			return fail("cannot load: %v", err)
		}
		return printPublic(k)
	case "sign":
		k, err := load()
		if err != nil {
			return fail("cannot load: %v", err)
		}
		if name == WrongKey {
			if k, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader); err != nil {
				return fail("generate: %v", err)
			}
		}
		digest, err := io.ReadAll(io.LimitReader(os.Stdin, 64))
		if err != nil {
			return fail("read: %v", err)
		}
		if len(digest) != sha256.Size {
			return fail("expected a 32-byte digest, got %d bytes", len(digest))
		}
		r, s, err := ecdsa.Sign(rand.Reader, k, digest)
		if err != nil {
			return fail("sign: %v", err)
		}
		raw := make([]byte, 64)
		r.FillBytes(raw[:32])
		s.FillBytes(raw[32:])
		fmt.Println(hex.EncodeToString(raw))
		return 0
	}
	return fail("unknown command")
}
