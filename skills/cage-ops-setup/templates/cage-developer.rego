package ghmint

# The dev role of cage: the developer agent, in its sandbox on the user's Mac. The ID token is signed by cage with the Secure Enclave key
# of the machine and verified against the JWKS published at the issuer.
issuer := "{{issuer}}"

# The developer App, not the default one: its commits and pull requests are not the user's, so the user can review and
# approve them.
app := "{{app}}"

# No checks and no statuses: only the gate App may report the cage/gate check. workflows: GitHub
# refuses a push that touches .github/workflows without it. A change there still goes through the user: the gate always asks
# the user to approve a change under .github/**.
permissions := {
	"contents": "write",
	"pull_requests": "write",
	"issues": "write",
	"actions": "read",
	"workflows": "write",
}

# sub says which machine the token comes from; it is the SHA-256 of the machine's hardware UUID under a fixed prefix
# (`cage key show` prints it). The other claims say what the token is for. sub is self-asserted: this holds while
# the JWKS has the key of one machine only.
allow if {
	input.sub == "{{machine_subject}}"
	input.cage_role == "{{cage_role}}"
	input.repository == "{{owner}}/{{name}}"
	input.repository_id == "{{repo_id}}"
	input.repository_owner_id == "{{owner_id}}"
}
