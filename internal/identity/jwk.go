package identity

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
)

// JWK is the public JSON Web Key of an ES256 signing key (RFC 7517, 7518).
type JWK struct {
	Kty string `json:"kty"`
	Crv string `json:"crv"`
	X   string `json:"x"`
	Y   string `json:"y"`
	Kid string `json:"kid"`
	Alg string `json:"alg"`
	Use string `json:"use"`
}

// PublicJWK returns the JWK of a P-256 public key. Its kid is the RFC 7638
// thumbprint (ADR-004).
func PublicJWK(pub *ecdsa.PublicKey) (JWK, error) {
	if pub == nil || pub.Curve != elliptic.P256() {
		return JWK{}, errors.New("identity: the key is not on P-256")
	}
	b, err := pub.Bytes() // 0x04 || x || y, each 32 bytes
	if err != nil {
		return JWK{}, err
	}
	enc := base64.RawURLEncoding
	k := JWK{Kty: "EC", Crv: "P-256", X: enc.EncodeToString(b[1:33]), Y: enc.EncodeToString(b[33:]), Alg: "ES256", Use: "sig"}
	k.Kid = thumbprint(k)
	return k, nil
}

// thumbprint is the RFC 7638 thumbprint: SHA-256 of the required members in
// lexicographic order, without spaces, encoded in base64url.
func thumbprint(k JWK) string {
	// json.Marshal of a struct keeps the field order, which is the
	// lexicographic order of the member names here.
	b, err := json.Marshal(struct {
		Crv string `json:"crv"`
		Kty string `json:"kty"`
		X   string `json:"x"`
		Y   string `json:"y"`
	}{k.Crv, k.Kty, k.X, k.Y})
	if err != nil {
		panic(err) // strings only
	}
	sum := sha256.Sum256(b)
	return base64.RawURLEncoding.EncodeToString(sum[:])
}
