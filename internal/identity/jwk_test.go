package identity

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"testing"
)

// The P-256 key of RFC 7515 Appendix A.3.
const (
	rfc7515X = "f83OJ3D2xF1Bg8vub9tLe1gHMzV76e8Tus9uPHvRVEU"
	rfc7515Y = "x_FEzRu9m36HLN_tue659LNpXW6pCyStikYjKIWI5a0"
)

func rfc7515Key(t *testing.T) *ecdsa.PublicKey {
	t.Helper()
	x, err := base64.RawURLEncoding.DecodeString(rfc7515X)
	if err != nil {
		t.Fatal(err)
	}
	y, err := base64.RawURLEncoding.DecodeString(rfc7515Y)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), append(append([]byte{4}, x...), y...))
	if err != nil {
		t.Fatal(err)
	}
	return pub
}

func TestPublicJWK(t *testing.T) {
	k, err := PublicJWK(rfc7515Key(t))
	if err != nil {
		t.Fatal(err)
	}
	if k.Kty != "EC" || k.Crv != "P-256" || k.Alg != "ES256" || k.Use != "sig" || k.X != rfc7515X || k.Y != rfc7515Y {
		t.Errorf("JWK = %+v", k)
	}
	// RFC 7638 section 3: the required members in lexicographic order, no spaces.
	canonical := `{"crv":"P-256","kty":"EC","x":"` + rfc7515X + `","y":"` + rfc7515Y + `"}`
	sum := sha256.Sum256([]byte(canonical))
	if want := base64.RawURLEncoding.EncodeToString(sum[:]); k.Kid != want {
		t.Errorf("kid = %s, want %s", k.Kid, want)
	}
	b, err := json.Marshal(k)
	if err != nil {
		t.Fatal(err)
	}
	var back map[string]string
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if back["kid"] != k.Kid || back["x"] != rfc7515X {
		t.Errorf("marshaled JWK = %s", b)
	}
}

func TestPublicJWKPadsCoordinates(t *testing.T) {
	// A coordinate with leading zero bytes must still be 32 bytes long. About
	// 1 in 256 keys has one; 10000 tries miss with a chance of about 1e-17.
	for range 10000 {
		priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		if b, _ := priv.PublicKey.Bytes(); b[1] != 0 {
			continue
		}
		k, err := PublicJWK(&priv.PublicKey)
		if err != nil {
			t.Fatal(err)
		}
		x, _ := base64.RawURLEncoding.DecodeString(k.X)
		if len(x) != 32 {
			t.Errorf("x is %d bytes, want 32", len(x))
		}
		return
	}
	t.Fatal("no key with a short x in 10000 tries")
}

func TestPublicJWKRefusesOtherCurves(t *testing.T) {
	priv, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := PublicJWK(&priv.PublicKey); err == nil {
		t.Error("PublicJWK accepted a P-384 key")
	}
	if _, err := PublicJWK(nil); err == nil {
		t.Error("PublicJWK accepted nil")
	}
}
