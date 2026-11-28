# An example policy for a coding agent such as Claude Code behind `cage proxy`.
# The proxy evaluates data.cage.proxy for each request (ADR-019):
#   - a reason in deny refuses the request, whatever allows it
#   - otherwise allow lets it through
#   - otherwise policy.default in proxy.yaml applies
# input holds metadata only: role, scheme, host, port, method, path, query.
package cage.proxy

# Claude Code itself: the API, and its downloads.
allow if input.host in {"api.anthropic.com", "downloads.claude.ai"}

# GitHub: the API, git over HTTPS, and downloads of archives and release assets.
allow if input.host in {
	"api.github.com",
	"github.com",
	"codeload.github.com",
	"objects.githubusercontent.com",
	"raw.githubusercontent.com",
}

# Go modules.
allow if input.host in {"proxy.golang.org", "sum.golang.org"}

# Only HTTPS on the standard port.
deny contains "only HTTPS on port 443 is allowed" if {
	input.scheme != "https"
}

deny contains "only HTTPS on port 443 is allowed" if {
	input.port != 443
}
