#!/bin/sh
# PreToolUse hook (Bash): before `gh pr create`, have Claude check whether the
# skills and the docs need updating for the change. The first try is refused
# with what to check; once checked, the command is run again prefixed with
# CAGE_DOCS_CHECKED=1.
set -eu
if ! command -v jq >/dev/null 2>&1; then
	echo "pr-docs-check: jq is needed to read the command" >&2
	exit 2
fi
cmd=$(jq -r '.tool_input.command // ""' | tr -s ' \t\n' '   ')
# gh running `pr create` (or its alias `pr new`), with global flags between,
# at the start of the command or after ; & | (: not the words in a message.
if ! printf '%s\n' "$cmd" | grep -Eq '(^|[;&|(]) *([A-Za-z_][A-Za-z0-9_]*=[^ ]* +)*gh( +-[^ ]+( +[^ -][^ ]*)?)* +pr +(create|new)( |$)'; then
	exit 0
fi
case "$cmd" in
"CAGE_DOCS_CHECKED=1 "*) exit 0 ;;
esac
reason='Before opening this pull request, check whether its change needs updates elsewhere in this repository, and make them in the same pull request (or say in its body why none are needed):
- skills/ (cage-ops-init, cage-ops-setup, cage-ops-usage): commands, flags, configuration, operator workflows, and behaviour the operator relies on.
- README.md: configuration (cage.yaml and the generated files), commands, setup.
- docs/design.md and docs/roadmap.md (in Japanese): the design as built, and what is done.
- docs/adr: a new decision needs an ADR draft (docs/adr/draft, in Japanese); a replaced one needs its Status line.
- Help and usage strings, and shell completion (internal/cli/completion.go).
Then run the same command again, starting with CAGE_DOCS_CHECKED=1 (as its first word).'
jq -n --arg r "$reason" '{hookSpecificOutput: {hookEventName: "PreToolUse", permissionDecision: "deny", permissionDecisionReason: $r}}'
