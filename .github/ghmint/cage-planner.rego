package ghmint

# The planner's token comes from ghmint's default App, which may also be cage.yaml's gate.tagpr_app: a pull request that App
# opens from a tagpr-from-* branch is not reviewed (ADR-20261208T161220Z-4705b89e). Keep the planner unable to push
# branches or open pull requests; if it ever needs to, give it an App of its own.

# The planner role of cage (ADR-061): the planner agent, in its sandbox on the user's Mac, reads the
# repository's main and its recent pull requests to choose the next tasks toward the project's goals. cage writes the tasks;
# the planner writes nothing on GitHub. The ID token is signed by cage with the Secure Enclave key of the machine and verified
# against the JWKS published at the issuer (ADR-004, ADR-022).
issuer := "https://yagihash.github.io/cages"

# No app: ghmint gives its default App (ADR-003). The planner needs no App of its own, because it only reads; what it may do
# is bounded by the permissions below, not by the App.

# Read only, and only what the planner reads: the code and the pull requests. It cannot push, open, review or merge, and
# cage project check refuses any write here (ADR-019).
permissions := {
	"contents": "read",
	"pull_requests": "read",
}

# As for the dev role: sub is the machine (`cage key show` prints it); the other claims say what the token is for.
allow if {
	input.sub == "cage:machine:3ac8816edc56e64f611bbb9c1d16f8333c36c6f52abcf8176d83eeed091453e7"
	input.cage_role == "plan"
	input.repository == "yagihash/cage"
	input.repository_id == "1475119518"
	input.repository_owner_id == "1553908"
}
