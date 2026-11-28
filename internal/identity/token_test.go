package identity

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"
)

func testRequest() TokenRequest {
	return TokenRequest{
		Issuer:            "https://example.github.io/cages",
		Audience:          "https://ghmint.example.com",
		Role:              "dev",
		Repository:        "yagihash/rivus",
		RepositoryID:      "1360015006",
		RepositoryOwnerID: "1553908",
		Host:              "mac",
		MachineUUID:       "8A13C779-4D2F-5C65-A1EF-3D1A5E8A34B4",
	}
}

func testKey(t *testing.T) (*ecdsa.PrivateKey, string) {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	jwk, err := PublicJWK(&k.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return k, jwk.Kid
}

func TestIssueAndVerify(t *testing.T) {
	k, kid := testKey(t)
	now := time.Unix(1_800_000_000, 0)
	token, issued, err := Issue(k, kid, testRequest(), now)
	if err != nil {
		t.Fatal(err)
	}
	c, err := Verify(token, &k.PublicKey, kid, now.Add(time.Minute), 0)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if c != issued {
		t.Errorf("verified claims %+v, issued %+v", c, issued)
	}
	want := Claims{
		Issuer: "https://example.github.io/cages", Subject: MachineSubject("8A13C779-4D2F-5C65-A1EF-3D1A5E8A34B4"),
		Audience: "https://ghmint.example.com", IssuedAt: now.Unix(), NotBefore: now.Unix(),
		Expiry: now.Add(TokenLifetime).Unix(), ID: c.ID, Repository: "yagihash/rivus", RepositoryID: "1360015006",
		RepositoryOwner: "yagihash", RepositoryOwnerID: "1553908", Role: "dev", Host: "mac",
	}
	if c != want {
		t.Errorf("claims = %+v, want %+v", c, want)
	}
	if len(c.ID) < 20 {
		t.Errorf("jti %q is too short", c.ID)
	}

	header, _ := base64.RawURLEncoding.DecodeString(strings.Split(token, ".")[0])
	var h map[string]string
	if err := json.Unmarshal(header, &h); err != nil {
		t.Fatal(err)
	}
	if h["alg"] != "ES256" || h["kid"] != kid || h["typ"] != "JWT" {
		t.Errorf("header = %s", header)
	}
}

func TestIssueGivesEachTokenItsOwnID(t *testing.T) {
	k, kid := testKey(t)
	_, a, err := Issue(k, kid, testRequest(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	_, b, err := Issue(k, kid, testRequest(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if a.ID == b.ID {
		t.Error("two tokens share a jti")
	}
}

func TestVerifyRefuses(t *testing.T) {
	k, kid := testKey(t)
	other, otherKid := testKey(t)
	now := time.Unix(1_800_000_000, 0)
	token, _, err := Issue(k, kid, testRequest(), now)
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(token, ".")
	tamperedPayload, _ := json.Marshal(map[string]string{"sub": "cage:role:gate:repo:yagihash/rivus"})
	for name, c := range map[string]struct {
		token string
		pub   *ecdsa.PublicKey
		kid   string
		at    time.Time
	}{
		"another key":    {token, &other.PublicKey, kid, now},
		"another kid":    {token, &k.PublicKey, otherKid, now},
		"expired":        {token, &k.PublicKey, kid, now.Add(TokenLifetime)},
		"not yet":        {token, &k.PublicKey, kid, now.Add(-time.Second)},
		"changed claims": {parts[0] + "." + base64.RawURLEncoding.EncodeToString(tamperedPayload) + "." + parts[2], &k.PublicKey, kid, now},
		"two parts":      {parts[0] + "." + parts[1], &k.PublicKey, kid, now},
	} {
		if _, err := Verify(c.token, c.pub, c.kid, c.at, 0); err == nil {
			t.Errorf("%s: Verify accepted the token", name)
		}
	}
}

func TestIssueRefusesBadRequests(t *testing.T) {
	k, kid := testKey(t)
	for name, change := range map[string]func(*TokenRequest){
		"http issuer":     func(r *TokenRequest) { r.Issuer = "http://example.com" },
		"no audience":     func(r *TokenRequest) { r.Audience = "" },
		"role with colon": func(r *TokenRequest) { r.Role = "dev:repo:x/y" },
		"no role":         func(r *TokenRequest) { r.Role = "" },
		"bare repository": func(r *TokenRequest) { r.Repository = "rivus" },
		"deep repository": func(r *TokenRequest) { r.Repository = "a/b/c" },
		"repo with colon": func(r *TokenRequest) { r.Repository = "a:b/c" },
		"no repo id":      func(r *TokenRequest) { r.RepositoryID = "" },
		"bad owner id":    func(r *TokenRequest) { r.RepositoryOwnerID = "-1" },
		"padded id":       func(r *TokenRequest) { r.RepositoryID = "01360015006" },
		"plus id":         func(r *TokenRequest) { r.RepositoryID = "+7" },
		"repo with query": func(r *TokenRequest) { r.Repository = "yagihash/rivus?x" },
		"dot dot repo":    func(r *TokenRequest) { r.Repository = "yagihash/.." },
		"slash issuer":    func(r *TokenRequest) { r.Issuer = "https://example.github.io/cages/" },
		"query issuer":    func(r *TokenRequest) { r.Issuer = "https://example.github.io/cages?x" },
		"upper role":      func(r *TokenRequest) { r.Role = "Dev" },
		"no machine":      func(r *TokenRequest) { r.MachineUUID = "" },
		"lower machine":   func(r *TokenRequest) { r.MachineUUID = "8a13c779-4d2f-5c65-a1ef-3d1a5e8a34b4" },
		"no host":         func(r *TokenRequest) { r.Host = "" },
	} {
		req := testRequest()
		change(&req)
		if _, _, err := Issue(k, kid, req, time.Now()); err == nil {
			t.Errorf("%s: Issue accepted the request", name)
		}
	}
	if _, _, err := Issue(k, "", testRequest(), time.Now()); err == nil {
		t.Error("Issue accepted an empty kid")
	}
}

// A signer that returns DER with leading zeros dropped (short r or s) must
// still give a 64-byte JWS signature.
type shortSigner struct{ *ecdsa.PrivateKey }

func (s shortSigner) Sign(r io.Reader, d []byte, o crypto.SignerOpts) ([]byte, error) {
	for {
		sig, err := s.PrivateKey.Sign(r, d, o)
		if err != nil {
			return nil, err
		}
		raw, err := jwsSignature(sig)
		if err != nil {
			return nil, err
		}
		if raw[0] == 0 || raw[32] == 0 {
			return sig, nil
		}
	}
}

func TestIssuePadsShortSignatures(t *testing.T) {
	k, kid := testKey(t)
	now := time.Now()
	token, _, err := Issue(shortSigner{k}, kid, testRequest(), now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Verify(token, &k.PublicKey, kid, now, 0); err != nil {
		t.Errorf("Verify: %v", err)
	}
}

func TestJWKSAddsAndNeverReplaces(t *testing.T) {
	a, _ := testKey(t)
	b, _ := testKey(t)
	ka, _ := PublicJWK(&a.PublicKey)
	kb, _ := PublicJWK(&b.PublicKey)
	s := JWKS{}.Add(ka).Add(kb).Add(ka)
	if len(s.Keys) != 2 || s.Keys[0] != ka || s.Keys[1] != kb {
		t.Errorf("set = %+v", s)
	}
	b2, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	back, err := ParseJWKS(b2)
	if err != nil {
		t.Fatalf("ParseJWKS: %v", err)
	}
	if len(back.Keys) != 2 {
		t.Errorf("parsed %d keys", len(back.Keys))
	}
}

func TestParseJWKSRefusesKeysCageDidNotMake(t *testing.T) {
	a, _ := testKey(t)
	k, _ := PublicJWK(&a.PublicKey)
	for name, change := range map[string]func(*JWK){
		"wrong kid": func(j *JWK) { j.Kid = "kid" },
		"RS256":     func(j *JWK) { j.Alg = "RS256" },
		"enc":       func(j *JWK) { j.Use = "enc" },
	} {
		j := k
		change(&j)
		b, _ := json.Marshal(JWKS{Keys: []JWK{j}})
		if _, err := ParseJWKS(b); err == nil {
			t.Errorf("%s: ParseJWKS accepted it", name)
		}
	}
	b, _ := json.Marshal(JWKS{Keys: []JWK{k, k}})
	if _, err := ParseJWKS(b); err == nil {
		t.Error("ParseJWKS accepted a repeated kid")
	}
}

func TestNewDiscovery(t *testing.T) {
	d, err := NewDiscovery("https://example.github.io/cages")
	if err != nil {
		t.Fatal(err)
	}
	if d.JWKSURI != "https://example.github.io/cages/jwks.json" || d.IDTokenSigningAlgValuesSupported[0] != "ES256" {
		t.Errorf("discovery = %+v", d)
	}
	for _, bad := range []string{"http://example.com", "https://example.com/", "https://example.com?x=1", "https://example.com?", "https://example.com#f", "https://u@example.com", "example.com", "https://", "https://Example.com/cages", "https://example.com/a b", "HTTPS://example.com"} {
		if _, err := NewDiscovery(bad); err == nil {
			t.Errorf("NewDiscovery(%q) accepted it", bad)
		}
	}
}

func TestParseJWKSRefusesUnknownMembers(t *testing.T) {
	a, _ := testKey(t)
	k, _ := PublicJWK(&a.PublicKey)
	b, _ := json.Marshal(JWKS{Keys: []JWK{k}})
	withOps := strings.Replace(string(b), `"use":"sig"`, `"use":"sig","key_ops":["verify"]`, 1)
	if _, err := ParseJWKS([]byte(withOps)); err == nil {
		t.Error("ParseJWKS dropped key_ops instead of refusing it")
	}
	if _, err := ParseJWKS([]byte(strings.Replace(string(b), `{"keys"`, `{"note":"x","keys"`, 1))); err == nil {
		t.Error("ParseJWKS dropped a top-level member instead of refusing it")
	}
}

func TestParseJWKSRefusesRepeatedOrMiscasedMembers(t *testing.T) {
	a, _ := testKey(t)
	k, _ := PublicJWK(&a.PublicKey)
	one, _ := json.Marshal(k)
	key := string(one)
	for name, set := range map[string]string{
		"repeated keys": `{"keys":[` + key + `],"keys":[]}`,
		"miscased keys": `{"Keys":[` + key + `]}`,
		"repeated kid":  `{"keys":[` + strings.Replace(key, `"kid":`, `"kid":"x","kid":`, 1) + `]}`,
		"miscased kid":  `{"keys":[` + strings.Replace(key, `"kid":`, `"Kid":`, 1) + `]}`,
		"trailing data": `{"keys":[` + key + `]} {}`,
	} {
		if _, err := ParseJWKS([]byte(set)); err == nil {
			t.Errorf("%s: ParseJWKS accepted it", name)
		}
	}
	if _, err := ParseJWKS([]byte(`{"keys":[` + key + `]}`)); err != nil {
		t.Errorf("a plain set: %v", err)
	}
}
