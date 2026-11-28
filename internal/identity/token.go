package identity

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"encoding/asn1"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"regexp"
	"strings"
	"time"
)

// TokenLifetime is how long an ID token is valid. It is short, as GitHub
// Actions' are: a token is minted for one exchange with ghmint and then
// thrown away, so a stolen one is soon useless.
const TokenLifetime = 5 * time.Minute

// Claims are what an ID token says about the agent that asks for a GitHub
// App token. The names follow GitHub Actions' OIDC tokens where they mean
// the same thing (repository, repository_id, repository_owner,
// repository_owner_id), so that ghmint policies read them the same way.
type Claims struct {
	Issuer            string `json:"iss"`
	Subject           string `json:"sub"`
	Audience          string `json:"aud"`
	IssuedAt          int64  `json:"iat"`
	NotBefore         int64  `json:"nbf"`
	Expiry            int64  `json:"exp"`
	ID                string `json:"jti"`
	Repository        string `json:"repository"`
	RepositoryID      string `json:"repository_id"`
	RepositoryOwner   string `json:"repository_owner"`
	RepositoryOwnerID string `json:"repository_owner_id"`
	Role              string `json:"cage_role"`
	Host              string `json:"cage_host"`
}

// TokenRequest is what the caller decides about a token; Issue fills in
// the times, the ID and the subject.
type TokenRequest struct {
	Issuer            string
	Audience          string
	Role              string
	Repository        string // owner/name
	RepositoryID      string
	RepositoryOwnerID string
	Host              string
	MachineUUID       string // IOPlatformUUID; sub is MachineSubject of it
}

// Issue signs an ES256 ID token for req with signer, whose public JWK must
// have the kid kid. now is the time of issue.
func Issue(signer crypto.Signer, kid string, req TokenRequest, now time.Time) (string, Claims, error) {
	if err := req.validate(); err != nil {
		return "", Claims{}, err
	}
	if kid == "" {
		return "", Claims{}, errors.New("identity: the kid is empty")
	}
	jti := make([]byte, 16)
	if _, err := rand.Read(jti); err != nil {
		return "", Claims{}, err
	}
	owner, _, _ := strings.Cut(req.Repository, "/")
	c := Claims{
		Issuer:            req.Issuer,
		Subject:           MachineSubject(req.MachineUUID),
		Audience:          req.Audience,
		IssuedAt:          now.Unix(),
		NotBefore:         now.Unix(),
		Expiry:            now.Add(TokenLifetime).Unix(),
		ID:                base64.RawURLEncoding.EncodeToString(jti),
		Repository:        req.Repository,
		RepositoryID:      req.RepositoryID,
		RepositoryOwner:   owner,
		RepositoryOwnerID: req.RepositoryOwnerID,
		Role:              req.Role,
		Host:              req.Host,
	}
	header, err := json.Marshal(struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
		Typ string `json:"typ"`
	}{"ES256", kid, "JWT"})
	if err != nil {
		return "", Claims{}, err
	}
	payload, err := json.Marshal(c)
	if err != nil {
		return "", Claims{}, err
	}
	enc := base64.RawURLEncoding
	input := enc.EncodeToString(header) + "." + enc.EncodeToString(payload)
	digest := sha256.Sum256([]byte(input))
	der, err := signer.Sign(rand.Reader, digest[:], crypto.SHA256)
	if err != nil {
		return "", Claims{}, err
	}
	raw, err := jwsSignature(der)
	if err != nil {
		return "", Claims{}, err
	}
	return input + "." + enc.EncodeToString(raw), c, nil
}

var (
	rolePattern  = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
	ownerPattern = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]*[A-Za-z0-9])?$`)
	namePattern  = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
)

// CheckRepository refuses a repository that is not owner/name in the
// characters GitHub allows, so that it can go into a URL path and a claim
// as it is.
func CheckRepository(repo string) error {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || !ownerPattern.MatchString(owner) || !namePattern.MatchString(name) || name == "." || name == ".." {
		return fmt.Errorf("the repository %q must be owner/name, in the characters GitHub allows", repo)
	}
	return nil
}

func (r TokenRequest) validate() error {
	var errs []error
	if err := checkIssuer(r.Issuer); err != nil {
		errs = append(errs, err)
	}
	if r.Audience == "" {
		errs = append(errs, errors.New("the audience is empty"))
	}
	if !rolePattern.MatchString(r.Role) {
		errs = append(errs, fmt.Errorf("the role %q must be lowercase letters, digits and hyphens", r.Role))
	}
	if err := CheckRepository(r.Repository); err != nil {
		errs = append(errs, err)
	}
	for name, id := range map[string]string{"repository": r.RepositoryID, "owner": r.RepositoryOwnerID} {
		if n, ok := new(big.Int).SetString(id, 10); !ok || n.Sign() <= 0 || n.String() != id {
			errs = append(errs, fmt.Errorf("the %s ID %q must be a positive number", name, id))
		}
	}
	if r.Host == "" {
		errs = append(errs, errors.New("the host is empty"))
	}
	if !uuidPattern.MatchString(r.MachineUUID) {
		errs = append(errs, fmt.Errorf("the machine UUID %q must be an uppercase UUID", r.MachineUUID))
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("identity: %w", err)
	}
	return nil
}

// jwsSignature turns an ASN.1 DER ECDSA P-256 signature into the 64-byte
// r || s that JWS ES256 uses (RFC 7518, section 3.4).
func jwsSignature(der []byte) ([]byte, error) {
	var sig struct{ R, S *big.Int }
	rest, err := asn1.Unmarshal(der, &sig)
	if err != nil {
		return nil, err
	}
	if len(rest) != 0 || sig.R == nil || sig.S == nil || sig.R.Sign() <= 0 || sig.S.Sign() <= 0 || sig.R.BitLen() > 256 || sig.S.BitLen() > 256 {
		return nil, errors.New("identity: malformed ECDSA signature")
	}
	raw := make([]byte, 64)
	sig.R.FillBytes(raw[:32])
	sig.S.FillBytes(raw[32:])
	return raw, nil
}

// Verify checks an ES256 token against pub and returns its claims. It checks
// the signature, the header and the times (with leeway either way), not who
// the token is for: that is the verifier's (ghmint's) policy. cage uses it to
// check what it issued, and in tests.
func Verify(token string, pub *ecdsa.PublicKey, kid string, now time.Time, leeway time.Duration) (Claims, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return Claims{}, errors.New("identity: a token has three parts")
	}
	enc := base64.RawURLEncoding
	hb, err := enc.DecodeString(parts[0])
	if err != nil {
		return Claims{}, fmt.Errorf("identity: header: %w", err)
	}
	var h struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}
	if err := json.Unmarshal(hb, &h); err != nil {
		return Claims{}, fmt.Errorf("identity: header: %w", err)
	}
	if h.Alg != "ES256" || h.Kid != kid {
		return Claims{}, fmt.Errorf("identity: header alg %q kid %q, want ES256 and %q", h.Alg, h.Kid, kid)
	}
	sig, err := enc.DecodeString(parts[2])
	if err != nil || len(sig) != 64 {
		return Claims{}, errors.New("identity: malformed signature")
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	r, s := new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])
	if !ecdsa.Verify(pub, digest[:], r, s) {
		return Claims{}, errors.New("identity: the signature does not verify")
	}
	pb, err := enc.DecodeString(parts[1])
	if err != nil {
		return Claims{}, fmt.Errorf("identity: payload: %w", err)
	}
	var c Claims
	if err := json.Unmarshal(pb, &c); err != nil {
		return Claims{}, fmt.Errorf("identity: payload: %w", err)
	}
	t := now.Unix()
	if t+int64(leeway.Seconds()) < c.NotBefore || t-int64(leeway.Seconds()) >= c.Expiry {
		return Claims{}, errors.New("identity: the token is not valid at this time")
	}
	return c, nil
}
