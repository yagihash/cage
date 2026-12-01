#!/bin/sh
# PreToolUse hook (Bash): before `gh pr create`, have Claude check whether the
# skills and the docs need updating for the change. The first try is refused
# with what to check; once checked, the command is run again prefixed with
# CAGE_DOCS_CHECKED=1.
set -eu
cmd=$(jq -r '.tool_input.command // ""')
case "$cmd" in
*"gh pr create"*) ;;
*) exit 0 ;;
esac
case "$cmd" in
*CAGE_DOCS_CHECKED=1*) exit 0 ;;
esac
reason='Before opening this pull request, check whether its change needs updates elsewhere in this repository, and make them in the same pull request (or say in its body why none are needed):
- skills/ (cage-ops-init, cage-ops-setup, cage-ops-usage): commands, flags, configuration, operator workflows, and behaviour the operator relies on.
- README.md: configuration (cage.yaml and the generated files), commands, setup.
- docs/design.md and docs/roadmap.md (in Japanese): the design as built, and what is done.
- docs/adr: a new decision needs an ADR draft (docs/adr/draft, in Japanese); a replaced one needs its Status line.
- Help and usage strings, and shell completion (internal/cli/completion.go).
Then run the same command again, prefixed with CAGE_DOCS_CHECKED=1.'
jq -n --arg r "$reason" '{hookSpecificOutput: {hookEventName: "PreToolUse", permissionDecision: "deny", permissionDecisionReason: $r}}'
