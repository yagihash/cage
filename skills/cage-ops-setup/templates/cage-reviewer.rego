package ghmint

# The reviewer role of cage: the reviewer agent, in its sandbox on the user's Mac, reads pull requests and
# their CI, and submits GitHub reviews (Approve or Request changes); it asks the user for a review when the change needs a
# person. cage review reads pull requests with the same token, to find the ones that wait for a review. The ID token is
# signed by cage with the Secure Enclave key of the machine and verified against the JWKS published at the issuer.
issuer := "{{issuer}}"

app := "{{app}}"

# Reviews and review requests need pull_requests: write. Nothing that changes code or settings: no contents: write, so the
# reviewer cannot push, and no checks write: the gate's check is the gate's. checks: read lets it
# read whether CI passed. It cannot merge either: merging needs
# contents: write.
permissions := {
	"pull_requests": "write",
	"contents": "read",
	"issues": "read",
	"checks": "read",
	"actions": "read",
}

# As for the dev role: sub is the machine (`cage key show` prints it); the other claims say what the token is for.
allow if {
	input.sub == "{{machine_subject}}"
	input.cage_role == "{{cage_role}}"
	input.repository == "{{owner}}/{{name}}"
	input.repository_id == "{{repo_id}}"
	input.repository_owner_id == "{{owner_id}}"
}
