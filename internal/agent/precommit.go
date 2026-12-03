package agent

// preCommitHook is the agents' pre-commit hook (ADR-012,
// ADR-20261203T172002Z-286630f7): gitleaks scans the staged changes, and
// a secret it finds stops the commit. Without gitleaks the commit stops
// too: nothing is committed unscanned. It catches mistakes, not an agent
// that means to leak: git commit --no-verify skips it. gitleaks reads the
// repository's own .gitleaks.toml and .gitleaksignore, as for the user.
const preCommitHook = `#!/bin/sh
# cage: scan the staged changes for secrets (ADR-20261203T172002Z-286630f7).
if ! command -v gitleaks >/dev/null 2>&1; then
  echo "cage: gitleaks (8.19 or later) is not on the agent's PATH, so nothing can be committed: tell the user" >&2
  exit 1
fi
gitleaks git --pre-commit --staged --redact --no-banner --verbose --exit-code 2
case $? in
0) exit 0 ;;
2) echo "cage: gitleaks found a secret in the staged changes: remove it, do not commit it" >&2 ;;
*) echo "cage: gitleaks failed (it needs 8.19 or later, and the repository's .gitleaks.toml must load), so nothing can be committed: tell the user" >&2 ;;
esac
exit 1
`
