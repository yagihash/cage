package ghmint

# The reviewer role of cage (ADR-009, ADR-029): the reviewer agent, in its sandbox on the user's Mac, reads pull requests and
# their CI, and submits GitHub reviews (Approve or Request changes); it asks the user for a review when the change needs a
# person. cage review reads pull requests with the same token, to find the ones that wait for a review. The ID token is
# signed by cage with the Secure Enclave key of the machine and verified against the JWKS published at the issuer (ADR-004,
# ADR-022).
issuer := "https://yagihash.github.io/cages"

app := "yagihash-cage-reviewer"

# Reviews and review requests need pull_requests: write. Nothing that changes code or settings: no contents: write, so the
# reviewer cannot push, and no checks write: the gate's check is the gate's (ADR-019, ADR-032). checks: read lets it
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
	input.sub == "cage:machine:3ac8816edc56e64f611bbb9c1d16f8333c36c6f52abcf8176d83eeed091453e7"
	input.cage_role == "review"
	input.repository == "yagihash/cage"
	input.repository_id == "1475119518"
	input.repository_owner_id == "1553908"
}
