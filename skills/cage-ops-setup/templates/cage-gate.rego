package ghmint

# The gate role of cage: cage gate on the user's Mac reads pull requests and reports the cage/gate check,
# which main's ruleset requires from this App only. The ID token is signed by cage with the Secure Enclave key of the machine
# and verified against the JWKS published at the issuer.
issuer := "{{issuer}}"

app := "{{app}}"

# Read the pull requests, their files, reviews and timeline, the CI's check runs, and the workflow runs and jobs those
# check runs are of (actions: the CI check counts only as a job of the pull request's own run of the CI workflow); write
# only check runs. Nothing that changes code, pull requests or settings: the gate decides, GitHub's auto-merge merges.
permissions := {
	"checks": "write",
	"actions": "read",
	"pull_requests": "read",
	"contents": "read",
	"issues": "read",
}

# As for the dev role: sub is the machine (`cage key show` prints it); the other claims say what the token is for.
allow if {
	input.sub == "{{machine_subject}}"
	input.cage_role == "{{cage_role}}"
	input.repository == "{{owner}}/{{name}}"
	input.repository_id == "{{repo_id}}"
	input.repository_owner_id == "{{owner_id}}"
}
