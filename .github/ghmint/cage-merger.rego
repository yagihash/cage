package ghmint

# The token cage gate merges with (ADR-20261204T133125Z-6d536242): in the round it passes a pull request into the default
# branch, the gate merges it. GitHub refuses auto-merge for stacked pull requests, so cage merges. Not the gate App: the App
# that reports the required cage/gate check gets no merge rights (ADR-009). The ID token is signed by cage with the Secure
# Enclave key of the machine and verified against the JWKS published at the issuer (ADR-004, ADR-022).
issuer := "https://yagihash.github.io/cages"

# No app: ghmint gives its default App (ADR-003).

# What a merge needs. The ruleset still decides what may merge: cage/gate must pass on the head.
permissions := {
	"contents": "write",
	"pull_requests": "write",
}

# As for the gate role: sub is the machine (`cage key show` prints it); the other claims say what the token is for.
allow if {
	input.sub == "cage:machine:3ac8816edc56e64f611bbb9c1d16f8333c36c6f52abcf8176d83eeed091453e7"
	input.cage_role == "merge"
	input.repository == "yagihash/cage"
	input.repository_id == "1475119518"
	input.repository_owner_id == "1553908"
}
