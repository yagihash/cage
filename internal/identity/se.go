// Package identity signs cage's ID tokens with a key in the Secure Enclave
// (ADR-004). The key is used through the cage-se helper, so cage needs no
// cgo. Signer is a crypto.Signer: the rest of cage does not depend on where
// the key lives.
package identity

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"encoding/asn1"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// HelperName is the file name of the Secure Enclave helper.
const HelperName = "cage-se"

// HelperEnv names the environment variable that points at the helper.
const HelperEnv = "CAGE_SE"

// helperTimeout bounds one call to the helper, whatever the caller's context.
// A variable only so that tests can shorten it.
var helperTimeout = 30 * time.Second

// helperWaitDelay bounds how long cage waits for the helper's output after
// the timeout, in case the helper leaves a child holding its stdout.
const helperWaitDelay = 5 * time.Second

// maxHelperOutput bounds what is kept of the helper's output.
const maxHelperOutput = 4096

// FindHelper returns the path of cage-se: $CAGE_SE when it is set, then
// cage-se next to the running executable (Homebrew installs both in one
// directory), then cage-se on PATH.
func FindHelper() (string, error) {
	if p := os.Getenv(HelperEnv); p != "" {
		if !filepath.IsAbs(p) {
			return "", fmt.Errorf("%s must be an absolute path, got %q", HelperEnv, p)
		}
		return p, nil
	}
	if exe, err := os.Executable(); err == nil {
		p := filepath.Join(filepath.Dir(exe), HelperName)
		if isExecutable(p) {
			return p, nil
		}
	}
	p, err := exec.LookPath(HelperName)
	if err != nil {
		return "", fmt.Errorf("cannot find %s next to cage or on PATH; set %s to its path", HelperName, HelperEnv)
	}
	return filepath.Abs(p)
}

func isExecutable(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.Mode().IsRegular() && fi.Mode().Perm()&0o111 != 0
}

// Signer signs SHA-256 digests with an ECDSA P-256 key in the Secure Enclave.
type Signer struct {
	helper string
	blob   string
	pub    *ecdsa.PublicKey
}

var _ crypto.Signer = (*Signer)(nil)

// Create makes a new key in the Secure Enclave and writes its blob to blob.
// It never replaces a blob that exists: the helper creates the file with
// O_EXCL as well.
func Create(ctx context.Context, helper, blob string) (*Signer, error) {
	if _, err := os.Lstat(blob); err == nil {
		return nil, fmt.Errorf("%s already exists; cage never replaces a key", blob)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("cannot tell whether %s exists: %w", blob, err)
	}
	out, err := run(ctx, helper, "create", blob, nil)
	if err != nil {
		if _, statErr := os.Lstat(blob); statErr == nil {
			// Most likely the helper wrote the blob and then failed or ran out
			// of time; it may also be another run's. Never removed here.
			return nil, fmt.Errorf("%w; %s now exists: check it with cage key show --blob %s before doing anything with it", err, blob, blob)
		}
		return nil, err
	}
	s, err := newSigner(helper, blob, out)
	if err != nil {
		// The helper succeeded, so it wrote the blob, but its output is
		// unusable. Never removed here: it may be a key that works.
		return nil, fmt.Errorf("%w; %s was written but may not be usable: check it with cage key show --blob %s, and remove it by hand only if that fails and the key is in no JWKS", err, blob, blob)
	}
	return s, nil
}

// Open loads the key whose blob is in blob.
func Open(ctx context.Context, helper, blob string) (*Signer, error) {
	if err := checkBlob(blob); err != nil {
		return nil, err
	}
	out, err := run(ctx, helper, "public-key", blob, nil)
	if err != nil {
		return nil, err
	}
	return newSigner(helper, blob, out)
}

// checkBlob refuses a blob that is not a regular file of the user's that
// others cannot read or write: whoever can read the blob can sign as this
// machine (ADR-004).
func checkBlob(blob string) error {
	fi, err := os.Lstat(blob)
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", blob)
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Getuid() {
		return fmt.Errorf("%s is owned by uid %d, not by you", blob, st.Uid)
	}
	if perm := fi.Mode().Perm(); perm&0o077 != 0 {
		return fmt.Errorf("%s has mode %v; only its owner may read it (chmod 600)", blob, perm)
	}
	return nil
}

func newSigner(helper, blob string, out []byte) (*Signer, error) {
	raw, err := decodeHex(out, 64)
	if err != nil {
		return nil, fmt.Errorf("%s printed a malformed public key: %w", HelperName, err)
	}
	pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), append([]byte{4}, raw...))
	if err != nil {
		return nil, fmt.Errorf("%s printed an invalid public key: %w", HelperName, err)
	}
	return &Signer{helper: helper, blob: blob, pub: pub}, nil
}

// Public returns the *ecdsa.PublicKey.
func (s *Signer) Public() crypto.PublicKey { return s.pub }

// Sign signs a SHA-256 digest and returns an ASN.1 DER signature, as
// ecdsa.PrivateKey does. The signature is verified against the public key
// before it is returned, which catches a broken helper that signs with
// another key than the one it reported. A swapped helper that reports its
// own key is not caught here: its key is in no published JWKS (ADR-021).
// It takes no context (crypto.Signer); the helper's time limit bounds it.
func (s *Signer) Sign(_ io.Reader, digest []byte, opts crypto.SignerOpts) ([]byte, error) {
	if opts == nil || opts.HashFunc() != crypto.SHA256 {
		return nil, errors.New("identity: only SHA-256 digests can be signed")
	}
	if len(digest) != sha256.Size {
		return nil, fmt.Errorf("identity: digest is %d bytes, want %d", len(digest), sha256.Size)
	}
	out, err := run(context.Background(), s.helper, "sign", s.blob, digest)
	if err != nil {
		return nil, err
	}
	raw, err := decodeHex(out, 64)
	if err != nil {
		return nil, fmt.Errorf("%s printed a malformed signature: %w", HelperName, err)
	}
	sig, err := asn1.Marshal(struct{ R, S *big.Int }{new(big.Int).SetBytes(raw[:32]), new(big.Int).SetBytes(raw[32:])})
	if err != nil {
		return nil, err
	}
	if !ecdsa.VerifyASN1(s.pub, digest, sig) {
		return nil, fmt.Errorf("%s returned a signature that the key does not verify", HelperName)
	}
	return sig, nil
}

// run calls the helper with an empty environment and a time limit, and
// returns its stdout.
func run(ctx context.Context, helper, command, blob string, stdin []byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, helperTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, helper, command, blob)
	cmd.WaitDelay = helperWaitDelay
	cmd.Env = []string{}
	cmd.Stdin = bytes.NewReader(stdin)
	stdout := &limitedBuffer{}
	stderr := &limitedBuffer{}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, fmt.Errorf("%s %s did not finish in time", HelperName, command)
		}
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return nil, fmt.Errorf("%s %s: %w: %s", HelperName, command, err, msg)
		}
		return nil, fmt.Errorf("%s %s: %w", HelperName, command, err)
	}
	if stdout.overflow {
		return nil, fmt.Errorf("%s %s printed more than %d bytes", HelperName, command, maxHelperOutput)
	}
	return stdout.Bytes(), nil
}

func decodeHex(out []byte, n int) ([]byte, error) {
	b, err := hex.DecodeString(strings.TrimSpace(string(out)))
	if err != nil {
		return nil, err
	}
	if len(b) != n {
		return nil, fmt.Errorf("got %d bytes, want %d", len(b), n)
	}
	return b, nil
}

// limitedBuffer keeps the first maxHelperOutput bytes written to it and
// notes that more came. It does not embed bytes.Buffer: io.Copy would use
// its ReadFrom and skip the limit.
type limitedBuffer struct {
	buf      bytes.Buffer
	overflow bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if room := maxHelperOutput - b.buf.Len(); len(p) > room {
		b.overflow = true
		if room > 0 {
			b.buf.Write(p[:room])
		}
		return len(p), nil
	}
	return b.buf.Write(p)
}

func (b *limitedBuffer) Bytes() []byte  { return b.buf.Bytes() }
func (b *limitedBuffer) String() string { return b.buf.String() }
