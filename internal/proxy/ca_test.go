package proxy

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCAIsCreatedOnceAndReused(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ca")
	a, err := LoadOrCreateCA(dir)
	if err != nil {
		t.Fatal(err)
	}
	b, err := LoadOrCreateCA(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !a.Cert.Equal(b.Cert) {
		t.Error("a second load created a new CA")
	}
	for name, want := range map[string]os.FileMode{"": 0o700, caKeyFile: 0o600, caCertFile: 0o644} {
		fi, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != want {
			t.Errorf("%q has mode %v, want %v", name, fi.Mode().Perm(), want)
		}
	}
	if got := CertPath(dir); got != filepath.Join(dir, caCertFile) {
		t.Errorf("CertPath = %s", got)
	}
}

func TestCARefusesReadableKey(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ca")
	if _, err := LoadOrCreateCA(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(dir, caKeyFile), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadOrCreateCA(dir); err == nil || !strings.Contains(err.Error(), "accessible only by its owner") {
		t.Errorf("err = %v, want a refusal of the readable key", err)
	}
}

func TestCARecoversFromInterruptedCreation(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ca")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	// Creation was interrupted after (part of) the key was written and before the certificate.
	if err := os.WriteFile(filepath.Join(dir, caKeyFile), []byte("-----BEGIN PRIV"), 0o600); err != nil {
		t.Fatal(err)
	}
	ca, err := LoadOrCreateCA(dir)
	if err != nil {
		t.Fatalf("a key without a certificate was not recreated: %v", err)
	}
	again, err := LoadOrCreateCA(dir)
	if err != nil || !again.Cert.Equal(ca.Cert) {
		t.Errorf("the recreated CA was not reused: %v", err)
	}
}

func TestCARefusesBrokenCertificate(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ca")
	if _, err := LoadOrCreateCA(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, caCertFile), []byte("not a certificate"), 0o644); err != nil {
		t.Fatal(err)
	}
	// A certificate that exists may already be trusted by agents: never replace it silently.
	if _, err := LoadOrCreateCA(dir); err == nil {
		t.Error("a broken CA certificate was accepted")
	}
}

func TestCARefusesExpiredCA(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ca")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "old"},
		NotBefore: time.Now().Add(-48 * time.Hour), NotAfter: time.Now().Add(-time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, _ := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	keyDER, _ := x509.MarshalPKCS8PrivateKey(key)
	_ = os.WriteFile(filepath.Join(dir, caKeyFile), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), 0o600)
	_ = os.WriteFile(filepath.Join(dir, caCertFile), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644)
	if _, err := LoadOrCreateCA(dir); err == nil || !strings.Contains(err.Error(), "is valid only from") {
		t.Errorf("err = %v, want a refusal of the expired CA", err)
	}
}

func TestLeafNeverOutlivesCA(t *testing.T) {
	ca, err := LoadOrCreateCA(filepath.Join(t.TempDir(), "ca"))
	if err != nil {
		t.Fatal(err)
	}
	ca.now = func() time.Time { return ca.Cert.NotAfter.Add(-2 * leafRenewBefore) }
	leaf, err := ca.Leaf("example.com")
	if err != nil {
		t.Fatal(err)
	}
	if leaf.Leaf.NotAfter.After(ca.Cert.NotAfter) {
		t.Errorf("leaf expires %v, after the CA (%v)", leaf.Leaf.NotAfter, ca.Cert.NotAfter)
	}
}

func TestLeafCacheIsBoundedAndCaseInsensitive(t *testing.T) {
	ca, err := LoadOrCreateCA(filepath.Join(t.TempDir(), "ca"))
	if err != nil {
		t.Fatal(err)
	}
	ca.cacheSize = 2
	a, _ := ca.Leaf("a.example.com")
	if same, _ := ca.Leaf("A.Example.COM"); same != a {
		t.Error("host names are cached case-sensitively")
	}
	_, _ = ca.Leaf("b.example.com")
	_, _ = ca.Leaf("c.example.com") // evicts a, the least recently used
	if ca.lru.Len() != 2 || len(ca.leaves) != 2 {
		t.Errorf("cache holds %d/%d entries, want 2", ca.lru.Len(), len(ca.leaves))
	}
	if again, _ := ca.Leaf("a.example.com"); again == a {
		t.Error("the least recently used leaf was not evicted")
	}
}

func TestLeafVerifiesAndIsCached(t *testing.T) {
	ca, err := LoadOrCreateCA(filepath.Join(t.TempDir(), "ca"))
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(ca.Cert)
	for _, host := range []string{"api.github.com", "127.0.0.1"} {
		leaf, err := ca.Leaf(host)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := leaf.Leaf.Verify(x509.VerifyOptions{DNSName: host, Roots: pool}); err != nil {
			t.Errorf("%s: %v", host, err)
		}
		again, _ := ca.Leaf(host)
		if again != leaf {
			t.Errorf("%s: the leaf was not cached", host)
		}
	}

	// Near its expiry, a cached leaf is replaced.
	first, _ := ca.Leaf("example.com")
	ca.now = func() time.Time { return time.Now().Add(leafLifetime - time.Hour) }
	if renewed, _ := ca.Leaf("example.com"); renewed == first {
		t.Error("a leaf close to its expiry was reused")
	}
}
