package ghmint

# The dev role of cage, developing cage itself (ADR-002, ADR-003). The ID token is signed by cage with the Secure Enclave key
# of the machine and verified against the JWKS published at the issuer (ADR-004, ADR-022).
issuer := "https://yagihash.github.io/cages"

# The developer App, not the default one: its commits and pull requests are not the user's, so the user can review and
# approve them (ADR-002).
app := "yagihash-cage-developer"

# No checks and no statuses: only the gate App may report the cage/gate check (ADR-009, ADR-019, ADR-032). workflows: GitHub
# refuses a push that touches .github/workflows without it. A change there still goes through the user: the gate always asks
# the user to approve a change under .github/** (ADR-006, ADR-029).
permissions := {
	"contents": "write",
	"pull_requests": "write",
	"issues": "write",
	"actions": "read",
	"workflows": "write",
}

# sub says which machine the token comes from; it is the SHA-256 of the machine's hardware UUID under a fixed prefix
# (`cage key show` prints it). The other claims say what the token is for. sub is self-asserted (ADR-022): this holds while
# the JWKS has the key of one machine only.
allow if {
	input.sub == "cage:machine:3ac8816edc56e64f611bbb9c1d16f8333c36c6f52abcf8176d83eeed091453e7"
	input.cage_role == "dev"
	input.repository == "yagihash/cage"
	input.repository_id == "1475119518"
	input.repository_owner_id == "1553908"
}
