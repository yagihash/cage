package ghmint

# The gate role of cage (ADR-009, ADR-029): cage gate on the user's Mac reads pull requests and reports the cage/gate check,
# which main's ruleset requires from this App only. The ID token is signed by cage with the Secure Enclave key of the machine
# and verified against the JWKS published at the issuer (ADR-004, ADR-022).
issuer := "https://yagihash.github.io/cages"

app := "yagihash-cage-gate"

# Read the pull requests, their files, reviews and timeline, and the CI's check runs; write only check runs. Nothing that
# changes code, pull requests or settings: the gate decides, and merges with another token, ghmint's default App's
# (cage-merger.rego), never this App's (ADR-009).
permissions := {
	"checks": "write",
	"pull_requests": "read",
	"contents": "read",
	"issues": "read",
}

# As for the dev role: sub is the machine (`cage key show` prints it); the other claims say what the token is for.
allow if {
	input.sub == "cage:machine:3ac8816edc56e64f611bbb9c1d16f8333c36c6f52abcf8176d83eeed091453e7"
	input.cage_role == "gate"
	input.repository == "yagihash/cage"
	input.repository_id == "1475119518"
	input.repository_owner_id == "1553908"
}
