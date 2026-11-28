// Package policy evaluates Rego policies (OPA) that cage builds in or that a
// project adds. It knows nothing of what the policies decide.
package policy

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/open-policy-agent/opa/v1/ast"
	"github.com/open-policy-agent/opa/v1/rego"
)

// Module is one Rego file.
type Module struct {
	// Name is where it came from, for errors (a file name).
	Name string
	// Source is the Rego text.
	Source string
}

// Query is a prepared query over a set of modules.
type Query struct {
	q rego.PreparedEvalQuery
}

// Prepare compiles the modules and the query (such as data.cage.gate.decision).
// A module that does not compile is an error here, not at evaluation.
//
// Policies may use only deterministic built-ins: no http.send, no clock, no
// randomness, no DNS. A decision must follow from its input alone.
func Prepare(ctx context.Context, query string, modules ...Module) (*Query, error) {
	opts := []func(*rego.Rego){rego.Query(query), rego.StrictBuiltinErrors(true), rego.Capabilities(deterministic())}
	seen := map[string]bool{}
	for _, m := range modules {
		// OPA keeps modules by name: a second one would replace the first.
		if seen[m.Name] {
			return nil, fmt.Errorf("policy: two modules are named %q", m.Name)
		}
		seen[m.Name] = true
		opts = append(opts, rego.Module(m.Name, m.Source))
	}
	q, err := rego.New(opts...).PrepareForEval(ctx)
	if err != nil {
		return nil, fmt.Errorf("policy: %w", err)
	}
	return &Query{q: q}, nil
}

// deterministic is OPA's capabilities without the built-ins whose result
// does not follow from their arguments.
func deterministic() *ast.Capabilities {
	c := ast.CapabilitiesForThisVersion()
	kept := c.Builtins[:0]
	for _, b := range c.Builtins {
		if !b.Nondeterministic {
			kept = append(kept, b)
		}
	}
	c.Builtins = kept
	c.AllowNet = []string{}
	return c
}

// ErrUndefined is returned when the query has no value for the input.
var ErrUndefined = errors.New("policy: the query is undefined")

// Eval evaluates the query for input and returns its single value.
func (q *Query) Eval(ctx context.Context, input any) (any, error) {
	rs, err := q.q.Eval(ctx, rego.EvalInput(input))
	if err != nil {
		return nil, fmt.Errorf("policy: %w", err)
	}
	if len(rs) == 0 || len(rs[0].Expressions) == 0 {
		return nil, ErrUndefined
	}
	if len(rs) > 1 || len(rs[0].Expressions) > 1 {
		return nil, fmt.Errorf("policy: the query has %d results and %d expressions, want one of each", len(rs), len(rs[0].Expressions))
	}
	return rs[0].Expressions[0].Value, nil
}

// Package returns the package m declares, such as cage.project.
func Package(m Module) (string, error) {
	parsed, err := ast.ParseModule(m.Name, m.Source)
	if err != nil {
		return "", fmt.Errorf("policy: %w", err)
	}
	if parsed == nil {
		return "", fmt.Errorf("policy: %s is empty", m.Name)
	}
	return strings.TrimPrefix(parsed.Package.Path.String(), "data."), nil
}
