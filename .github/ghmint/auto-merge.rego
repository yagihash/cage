package ghmint

# Turns on auto-merge for pull requests (ADR-009, ADR-029): .github/workflows/auto-merge.yml runs `gh pr merge --auto`. Turning
# auto-merge on guards nothing: the required cage/gate check decides whether GitHub merges. The default App, not one of cage's:
# cage's Apps take no part in merging (ADR-009). Not GITHUB_TOKEN: a merge by GITHUB_TOKEN starts no other workflow, so tagpr
# would not run on the merge.
issuer := "https://token.actions.githubusercontent.com"

# Enabling auto-merge needs write access to the contents; GitHub then merges as this App.
# This App may also be cage.yaml's gate.tagpr_app, whose tagpr-from-* pull requests are not reviewed
# (ADR-20261208T161220Z-4705b89e): auto-merge.yml must only pass a pull request's number to gh pr merge,
# and never push a branch or open a pull request with this token.
permissions := {"contents": "write", "pull_requests": "write"}

# Only that workflow, as defined on main (pull_request_target runs the default branch's definition, which a pull request
# cannot change), in its own environment, which only main may use. The owner and repository IDs are pinned (immutable subject
# claims), so a recycled name cannot satisfy the rule.
allow if {
	input.sub == "repo:yagihash@1553908/cage@1475119518:environment:auto-merge"
	input.event_name == "pull_request_target"
	input.job_workflow_ref == "yagihash/cage/.github/workflows/auto-merge.yml@refs/heads/main"
}
