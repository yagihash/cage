package proxy

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/open-policy-agent/opa/v1/ast"
	"github.com/open-policy-agent/opa/v1/rego"
)

// Policy modes.
const (
	// ModeEnforce refuses what the policy does not allow.
	ModeEnforce = "enforce"
	// ModeObserve relays everything and logs what enforce would refuse.
	ModeObserve = "observe"
)

// What happens to a request that no rule allows or denies.
const (
	DefaultDeny  = "deny"
	DefaultAllow = "allow"
)

// policyQuery is the package the policy files fill (ADR-019).
const policyQuery = "data.cage.proxy"

// PolicyInput is what the policy sees of a request: metadata only, never
// headers or bodies.
type PolicyInput struct {
	Role   string              `json:"role"`
	Scheme string              `json:"scheme"`
	Host   string              `json:"host"`
	Port   int                 `json:"port"`
	Method string              `json:"method"`
	Path   string              `json:"path"`
	Query  map[string][]string `json:"query"`
}

// Decision is what the policy decided about a request.
type Decision struct {
	Allowed bool
	// Reason says why a request is refused (or would be, in observe mode).
	Reason string
}

// Policy decides which requests the proxy relays.
type Policy struct {
	mode, fallback string
	query          rego.PreparedEvalQuery
}

// LoadPolicy compiles the .rego files in dir.
func LoadPolicy(ctx context.Context, cfg PolicyConfig) (*Policy, error) {
	files, err := filepath.Glob(filepath.Join(cfg.Dir, "*.rego"))
	if err != nil {
		return nil, err
	}
	var modules []func(*rego.Rego)
	var hasPackage, hasRule bool
	for _, f := range files {
		if strings.HasSuffix(f, "_test.rego") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		m, err := ast.ParseModule(f, string(b))
		if err != nil {
			return nil, err
		}
		// A typo in the package or rule names would otherwise load fine and
		// leave every decision to policy.default.
		if m.Package.Path.String() == policyQuery {
			hasPackage = true
			for _, r := range m.Rules {
				if name := r.Head.Name.String(); name == "allow" || name == "deny" {
					hasRule = true
				}
				if ref := r.Head.Ref(); len(ref) > 0 {
					if name := ref[0].Value.String(); name == "allow" || name == "deny" {
						hasRule = true
					}
				}
			}
		}
		modules = append(modules, rego.ParsedModule(m))
	}
	switch {
	case len(modules) == 0:
		return nil, fmt.Errorf("%s holds no policy (*.rego)", cfg.Dir)
	case !hasPackage:
		return nil, fmt.Errorf("no policy in %s declares package %s", cfg.Dir, strings.TrimPrefix(policyQuery, "data."))
	case !hasRule:
		return nil, fmt.Errorf("the policy in %s defines neither allow nor deny in package %s", cfg.Dir, strings.TrimPrefix(policyQuery, "data."))
	}
	q, err := rego.New(append(modules, rego.Query(policyQuery))...).PrepareForEval(ctx)
	if err != nil {
		return nil, fmt.Errorf("the policy in %s: %w", cfg.Dir, err)
	}
	return &Policy{mode: cfg.mode(), fallback: cfg.fallback(), query: q}, nil
}

// Decide evaluates the policy for in. A rule in deny refuses the request
// whatever allows it; otherwise allow lets it through; otherwise the
// configured default applies. An evaluation error refuses the request.
func (p *Policy) Decide(ctx context.Context, in PolicyInput) Decision {
	rs, err := p.query.Eval(ctx, rego.EvalInput(in))
	if err != nil {
		return Decision{Reason: "the policy failed: " + err.Error()}
	}
	var result map[string]any
	if len(rs) > 0 && len(rs[0].Expressions) > 0 {
		result, _ = rs[0].Expressions[0].Value.(map[string]any)
	}
	if reasons := denyReasons(result["deny"]); len(reasons) > 0 {
		return Decision{Reason: "denied by the policy: " + strings.Join(reasons, "; ")}
	}
	if allow, _ := result["allow"].(bool); allow {
		return Decision{Allowed: true}
	}
	if p.fallback == DefaultAllow {
		return Decision{Allowed: true}
	}
	return Decision{Reason: fmt.Sprintf("no rule allows %s %s://%s%s", in.Method, in.Scheme, net.JoinHostPort(in.Host, strconv.Itoa(in.Port)), in.Path)}
}

// Enforce reports whether refusals are enforced rather than only logged.
func (p *Policy) Enforce() bool { return p.mode == ModeEnforce }

// denyReasons reads deny, a set of strings (or anything else, which counts as one reason).
func denyReasons(v any) []string {
	switch d := v.(type) {
	case nil:
		return nil
	case []any:
		out := make([]string, 0, len(d))
		for _, r := range d {
			out = append(out, fmt.Sprint(r))
		}
		sort.Strings(out)
		return out
	case bool:
		if d {
			return []string{"deny is true"}
		}
		return nil
	default:
		return []string{fmt.Sprint(d)}
	}
}

// errNonCanonicalPath refuses a path the policy and upstream could read
// differently: dot-segments, empty segments, or encoded slashes, backslashes
// and dots. The policy sees the path as decoded, while the request goes
// upstream as sent; a server that resolves "/allowed/../secret" or
// "/a%2Fb" would serve something the policy did not decide on.
var errNonCanonicalPath = errors.New("the path has dot-segments, empty segments or encoded separators")

func canonicalPath(u *url.URL) error {
	escaped := strings.ToLower(u.EscapedPath())
	for _, enc := range []string{"%2f", "%5c", "%2e"} {
		if strings.Contains(escaped, enc) {
			return errNonCanonicalPath
		}
	}
	p := u.Path
	if p == "" || p == "*" {
		return nil
	}
	if strings.Contains(p, "\\") || strings.Contains(p, "//") {
		return errNonCanonicalPath
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "." || seg == ".." {
			return errNonCanonicalPath
		}
	}
	return nil
}

// newPolicyInput builds the policy input of r, relayed to target (a normalized host:port).
func newPolicyInput(r *http.Request, scheme, target string) (PolicyInput, error) {
	if err := canonicalPath(r.URL); err != nil {
		return PolicyInput{}, err
	}
	host, port, err := net.SplitHostPort(target)
	if err != nil {
		return PolicyInput{}, err
	}
	n, err := strconv.Atoi(port)
	if err != nil {
		return PolicyInput{}, errors.New("bad port in " + target)
	}
	query := map[string][]string(r.URL.Query())
	if query == nil {
		query = map[string][]string{}
	}
	return PolicyInput{Scheme: scheme, Host: host, Port: n, Method: r.Method, Path: r.URL.Path, Query: query}, nil
}
