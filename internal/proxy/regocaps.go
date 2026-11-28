package proxy

import "github.com/open-policy-agent/opa/v1/ast"

// allowedBuiltins lists the OPA built-in functions a proxy policy may use:
// side-effect-free ones only (ADR-019). A built-in OPA adds later stays
// unavailable until it is listed here. Taken from the allowlist of
// yagihash/ghmint (internal/regocaps), with to_number, net.cidr_contains,
// net.cidr_intersects and urlquery.* added for deciding on destinations,
// time.now_ns removed, and names this OPA does not have (difference,
// object.values, unify) left out.
var allowedBuiltins = map[string]bool{
	// Comparison
	"eq": true, "neq": true, "lt": true, "gt": true, "lte": true, "gte": true,
	// Arithmetic
	"plus": true, "minus": true, "mul": true, "div": true, "rem": true,
	"abs": true, "ceil": true, "floor": true, "round": true, "numbers.range": true,
	"to_number": true,
	// Aggregates
	"count": true, "sum": true, "product": true, "max": true, "min": true,
	"all": true, "any": true, "sort": true,
	// String
	"concat": true, "contains": true, "endswith": true, "startswith": true,
	"lower": true, "upper": true, "split": true, "trim": true,
	"trim_left": true, "trim_right": true, "trim_prefix": true, "trim_suffix": true,
	"replace": true, "indexof": true, "indexof_n": true,
	"substring": true, "format_int": true, "sprintf": true,
	"strings.count": true, "strings.replace_n": true, "strings.reverse": true,
	"strings.any_prefix_match": true, "strings.any_suffix_match": true,
	// Regex / Glob
	"regex.match": true, "regex.is_valid": true, "regex.split": true,
	"regex.find_n": true, "regex.replace": true, "regex.template_match": true,
	"glob.match": true, "glob.quote_meta": true,
	// Array / Set / Object
	"array.concat": true, "array.slice": true, "array.reverse": true,
	"intersection": true, "union": true,
	"object.get": true, "object.keys": true,
	"object.union": true, "object.union_n": true,
	"object.remove": true, "object.filter": true, "object.subset": true,
	// JSON / Encoding
	"json.marshal": true, "json.unmarshal": true, "json.is_valid": true,
	"json.filter": true, "json.remove": true,
	"base64.encode": true, "base64.decode": true,
	"base64url.encode": true, "base64url.decode": true,
	"urlquery.decode": true, "urlquery.encode": true,
	// Network addresses (computed, never resolved)
	"net.cidr_contains": true, "net.cidr_intersects": true,
	// Types
	"is_number": true, "is_string": true, "is_boolean": true,
	"is_array": true, "is_set": true, "is_object": true, "is_null": true,
	"type_name": true,
	// Time: parsing and arithmetic only. time.now_ns is left out, so that the
	// same request always gets the same decision (ADR-019).
	"time.parse_rfc3339_ns": true, "time.parse_ns": true,
	"time.format": true, "time.date": true, "time.clock": true,
	"time.weekday": true, "time.add_date": true, "time.diff": true,
	// OPA internals required for evaluation
	"assign": true, "equal": true, "internal.print": true,
	// `in` operator (x in xs → internal.member_2, k, v in obj → internal.member_3)
	"internal.member_2": true, "internal.member_3": true,
}

// policyCapabilities returns the OPA capabilities restricted to allowedBuiltins.
func policyCapabilities() *ast.Capabilities {
	caps := ast.CapabilitiesForThisVersion()
	kept := caps.Builtins[:0]
	for _, b := range caps.Builtins {
		if allowedBuiltins[b.Name] {
			kept = append(kept, b)
		}
	}
	caps.Builtins = kept
	return caps
}
