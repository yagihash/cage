package proxy

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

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
	Role   string `json:"role"`
	Scheme string `json:"scheme"`
	Host   string `json:"host"`
	Port   int    `json:"port"`
	Method string `json:"method"`
	// Path is the path as sent, still percent-encoded: what upstream receives.
	Path string `json:"path"`
	// NormalizedPath is Path decoded, with dot-segments and repeated slashes
	// resolved. Rules can match either or both: the proxy cannot know how
	// upstream reads a path.
	NormalizedPath string `json:"normalized_path"`
	// Query is the query parsed into names and values. Parsing is lossy:
	// pairs that do not parse (a ";" separator, a bad escape) are left out.
	Query map[string][]string `json:"query"`
	// RawQuery is the query as sent: what upstream receives. A rule that
	// denies by the query should match it too.
	RawQuery string `json:"raw_query"`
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
	// os.ReadDir, not filepath.Glob: a directory name may hold glob characters.
	entries, err := os.ReadDir(cfg.Dir)
	if err != nil {
		return nil, err
	}
	var modules []func(*rego.Rego)
	var hasPackage, hasRule bool
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".rego") || strings.HasSuffix(name, "_test.rego") {
			continue
		}
		f := filepath.Join(cfg.Dir, name)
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
	opts := append(modules,
		rego.Query(policyQuery),
		// A built-in that fails must refuse the request, not make a deny rule quietly not match.
		rego.StrictBuiltinErrors(true),
		rego.Capabilities(policyCapabilities()),
	)
	q, err := rego.New(opts...).PrepareForEval(ctx)
	if err != nil {
		return nil, fmt.Errorf("the policy in %s: %w", cfg.Dir, err)
	}
	return &Policy{mode: cfg.mode(), fallback: cfg.fallback(), query: q}, nil
}

// Decide evaluates the policy for in. A rule in deny refuses the request
// whatever allows it; otherwise allow lets it through; otherwise the
// configured default applies. An evaluation error refuses the request.
func (p *Policy) Decide(ctx context.Context, in PolicyInput) Decision {
	d := p.decide(ctx, in)
	// Every reason goes to the logs, and OPA's errors quote the operands they failed on.
	d.Reason = sanitizeReason(d.Reason, in)
	return d
}

func (p *Policy) decide(ctx context.Context, in PolicyInput) Decision {
	rs, err := p.query.Eval(ctx, rego.EvalInput(in))
	if err != nil {
		return Decision{Reason: "the policy failed: " + err.Error()}
	}
	var result map[string]any
	if len(rs) > 0 && len(rs[0].Expressions) > 0 {
		result, _ = rs[0].Expressions[0].Value.(map[string]any)
	}
	reasons, err := denyReasons(result["deny"])
	if err != nil {
		return Decision{Reason: "the policy failed: " + err.Error()}
	}
	if len(reasons) > 0 {
		return Decision{Reason: "denied by the policy: " + strings.Join(reasons, "; ")}
	}
	switch allow := result["allow"].(type) {
	case nil:
	case bool:
		if allow {
			return Decision{Allowed: true}
		}
	default:
		// A set or a string here is a mistake that would otherwise leave every decision to the default.
		return Decision{Reason: fmt.Sprintf("the policy failed: allow must be a boolean, not %T", allow)}
	}
	if p.fallback == DefaultAllow {
		return Decision{Allowed: true}
	}
	return Decision{Reason: fmt.Sprintf("no rule allows %s %s://%s%s", in.Method, in.Scheme, net.JoinHostPort(in.Host, strconv.Itoa(in.Port)), in.Path)}
}

// Enforce reports whether refusals are enforced rather than only logged.
func (p *Policy) Enforce() bool { return p.mode == ModeEnforce }

// denyReasons reads deny: a set of strings, or a boolean. Anything else is
// an error, so that a slip such as `default deny := {}` (an empty object, not
// a set) is reported rather than read as a reason.
func denyReasons(v any) ([]string, error) {
	switch d := v.(type) {
	case nil:
		return nil, nil
	case []any:
		out := make([]string, 0, len(d))
		for _, r := range d {
			str, ok := r.(string)
			if !ok {
				return nil, fmt.Errorf("deny must be a set of strings, and holds a %T", r)
			}
			out = append(out, str)
		}
		sort.Strings(out)
		return out, nil
	case bool:
		if d {
			return []string{"deny is true"}, nil
		}
		return nil, nil
	default:
		return nil, fmt.Errorf("deny must be a set of strings or a boolean, not %T", d)
	}
}

// maxReasonLength caps a reason written by the policy, which goes into the logs.
const maxReasonLength = 256

// sanitizeReason keeps a reason from carrying the query, which the logs
// never keep (ADR-018): the raw query and the values in it are redacted, and
// so are well-known credential formats. Only then is the reason cut to a
// bounded length, on a character boundary, so that a credential is never
// cut short of the length its pattern needs.
func sanitizeReason(reason string, in PolicyInput) string {
	if reason == "" {
		return ""
	}
	if len(in.RawQuery) >= 4 {
		reason = strings.ReplaceAll(reason, in.RawQuery, redacted)
	}
	for _, values := range in.Query {
		for _, v := range values {
			if len(v) >= 4 {
				reason = strings.ReplaceAll(reason, v, redacted)
			}
		}
	}
	reason = (&Redactor{}).String(reason)
	if len(reason) > maxReasonLength {
		cut := maxReasonLength
		for cut > 0 && !utf8.RuneStart(reason[cut]) {
			cut--
		}
		reason = reason[:cut] + "..."
	}
	return reason
}

// normalizePath is the path as a server that decodes and resolves it would
// read it: percent-decoded (%2F included), dot-segments resolved, repeated
// slashes collapsed, a trailing slash kept. The proxy relays the path as
// sent; whether upstream reads it like this is up to upstream (ADR-019).
func normalizePath(escaped string) string {
	decoded, err := url.PathUnescape(escaped)
	if err != nil {
		decoded = escaped // a malformed escape: normalize what was sent
	}
	if decoded == "" {
		return "/"
	}
	cleaned := path.Clean("/" + decoded)
	if strings.HasSuffix(decoded, "/") && cleaned != "/" {
		cleaned += "/"
	}
	return cleaned
}

// newPolicyInput builds the policy input of r, relayed to target (a normalized host:port).
func newPolicyInput(r *http.Request, scheme, target string) (PolicyInput, error) {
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
	escaped := r.URL.EscapedPath() // what ReverseProxy sends upstream
	return PolicyInput{
		Scheme: scheme, Host: host, Port: n, Method: r.Method,
		Path: escaped, NormalizedPath: normalizePath(escaped), Query: query, RawQuery: r.URL.RawQuery,
	}, nil
}
