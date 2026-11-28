package identity

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"
)

// JWKS is a JSON Web Key Set (RFC 7517, section 5).
type JWKS struct {
	Keys []JWK `json:"keys"`
}

// Add returns the set with k added. A key with the same kid is kept as it
// is: keys are only added, never replaced or removed here, so a token signed
// with an older key still verifies while the set is being rotated.
func (s JWKS) Add(k JWK) JWKS {
	for _, have := range s.Keys {
		if have.Kid == k.Kid {
			return s
		}
	}
	return JWKS{Keys: append(append([]JWK(nil), s.Keys...), k)}
}

// ParseJWKS reads a set and refuses what cage cannot write back as it is:
// members it does not know, and keys it cannot have made (only ES256 P-256
// signing keys with a kid that is their thumbprint).
func ParseJWKS(b []byte) (JWKS, error) {
	// Anything that would not survive the rewrite is refused rather than
	// dropped: the set is written back, and it must not lose what someone
	// put there by hand.
	top, err := strictObject(b, "keys")
	if err != nil {
		return JWKS{}, fmt.Errorf("the set: %w", err)
	}
	var raws []json.RawMessage
	if err := json.Unmarshal(top["keys"], &raws); err != nil {
		return JWKS{}, fmt.Errorf("keys: %w", err)
	}
	for i, raw := range raws {
		if _, err := strictObject(raw, "kty", "crv", "x", "y", "kid", "alg", "use"); err != nil {
			return JWKS{}, fmt.Errorf("key %d: %w", i, err)
		}
	}
	var s JWKS
	if err := json.Unmarshal(b, &s); err != nil {
		return JWKS{}, err
	}
	seen := map[string]bool{}
	for i, k := range s.Keys {
		if k.Kty != "EC" || k.Crv != "P-256" || k.Alg != "ES256" || k.Use != "sig" {
			return JWKS{}, fmt.Errorf("key %d is not an ES256 P-256 signing key", i)
		}
		if k.Kid != thumbprint(k) {
			return JWKS{}, fmt.Errorf("key %d has kid %q, which is not its RFC 7638 thumbprint", i, k.Kid)
		}
		if _, err := k.PublicKey(); err != nil {
			return JWKS{}, fmt.Errorf("key %d: %w", i, err)
		}
		if seen[k.Kid] {
			return JWKS{}, fmt.Errorf("key %d repeats kid %q", i, k.Kid)
		}
		seen[k.Kid] = true
	}
	return s, nil
}

// JWKSPath is where the set is served, relative to the issuer.
const JWKSPath = "jwks.json"

// DiscoveryPath is where the OIDC discovery document is served, relative to
// the issuer (OpenID Connect Discovery 1.0, section 4).
const DiscoveryPath = ".well-known/openid-configuration"

// Discovery is the OIDC discovery document of an issuer that only issues ID
// tokens; verifiers (ghmint, Workload Identity Federation) read jwks_uri.
type Discovery struct {
	Issuer                           string   `json:"issuer"`
	JWKSURI                          string   `json:"jwks_uri"`
	ResponseTypesSupported           []string `json:"response_types_supported"`
	SubjectTypesSupported            []string `json:"subject_types_supported"`
	IDTokenSigningAlgValuesSupported []string `json:"id_token_signing_alg_values_supported"`
	ClaimsSupported                  []string `json:"claims_supported"`
}

// strictObject reads b as one JSON object whose member names are exactly the
// given names: each at most once, matched with case (encoding/json matches
// names without case and keeps the last of repeated members, so a hand edit
// could be dropped on a rewrite without either rule), and nothing after it.
func strictObject(b []byte, names ...string) (map[string]json.RawMessage, error) {
	allowed := map[string]bool{}
	for _, n := range names {
		allowed[n] = true
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, errors.New("not a JSON object")
	}
	members := map[string]json.RawMessage{}
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return nil, err
		}
		name, _ := t.(string)
		if !allowed[name] {
			return nil, fmt.Errorf("unknown member %q", name)
		}
		if _, dup := members[name]; dup {
			return nil, fmt.Errorf("member %q appears twice", name)
		}
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, err
		}
		members[name] = v
	}
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("data after the object")
	}
	return members, nil
}

// ParseDiscovery reads a discovery document cage wrote, refusing members it
// does not know (they would be lost when it is written again).
func ParseDiscovery(b []byte) (Discovery, error) {
	if _, err := strictObject(b, "issuer", "jwks_uri", "response_types_supported", "subject_types_supported",
		"id_token_signing_alg_values_supported", "claims_supported"); err != nil {
		return Discovery{}, err
	}
	var d Discovery
	if err := json.Unmarshal(b, &d); err != nil {
		return Discovery{}, err
	}
	return d, nil
}

// checkIssuer refuses an issuer that verifiers would not match exactly with
// the iss of a token: it must be an https URL with a lowercase host, in the
// form url.Parse gives back, without user info, a query, a fragment or a
// trailing slash.
func checkIssuer(issuer string) error {
	u, err := url.Parse(issuer)
	// u.String() == issuer: nothing url.Parse would escape or rewrite (a
	// space, an uppercase scheme), so the iss of a token and the URLs in
	// the discovery document are the same bytes.
	if err != nil || !strings.HasPrefix(issuer, "https://") || u.Host == "" || u.Host != strings.ToLower(u.Host) || u.User != nil ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.HasSuffix(issuer, "/") || strings.ContainsAny(issuer, "#?") ||
		u.String() != issuer {
		return fmt.Errorf("the issuer %q must be an https URL without user info, a query, a fragment or a trailing slash", issuer)
	}
	return nil
}

// NewDiscovery returns the discovery document of issuer, an https URL
// without a query, a fragment or a trailing slash (iss must equal it).
func NewDiscovery(issuer string) (Discovery, error) {
	if err := checkIssuer(issuer); err != nil {
		return Discovery{}, err
	}
	return Discovery{
		Issuer:                           issuer,
		JWKSURI:                          issuer + "/" + JWKSPath,
		ResponseTypesSupported:           []string{"id_token"},
		SubjectTypesSupported:            []string{"public"},
		IDTokenSigningAlgValuesSupported: []string{"ES256"},
		ClaimsSupported: []string{
			"iss", "sub", "aud", "iat", "nbf", "exp", "jti",
			"repository", "repository_id", "repository_owner", "repository_owner_id",
			"cage_role", "cage_host",
		},
	}, nil
}

// PublicKey returns the P-256 public key of k.
func (k JWK) PublicKey() (*ecdsa.PublicKey, error) {
	if k.Kty != "EC" || k.Crv != "P-256" {
		return nil, errors.New("identity: not a P-256 key")
	}
	x, err := base64.RawURLEncoding.DecodeString(k.X)
	if err != nil || len(x) != 32 {
		return nil, errors.New("identity: malformed x")
	}
	y, err := base64.RawURLEncoding.DecodeString(k.Y)
	if err != nil || len(y) != 32 {
		return nil, errors.New("identity: malformed y")
	}
	return ecdsa.ParseUncompressedPublicKey(elliptic.P256(), append(append([]byte{4}, x...), y...))
}
