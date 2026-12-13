package ghmint

# Keep the planner unable to push branches or open pull requests: a pull request from a tagpr-from-* branch skips the
# reviewer and waits only for the user's approval, whoever opened it.

# The planner role of cage: the planner agent, in its sandbox on the user's Mac, reads the
# repository's main and its recent pull requests to choose the next tasks toward the project's goals. cage writes the tasks;
# the planner writes nothing on GitHub. The ID token is signed by cage with the Secure Enclave key of the machine and verified
# against the JWKS published at the issuer.
issuer := "{{issuer}}"

# No app: ghmint gives its default App. The planner needs no App of its own, because it only reads; what it may do
# is bounded by the permissions below, not by the App.

# Read only, and only what the planner reads: the code and the pull requests. It cannot push, open, review or merge, and
# cage project check refuses any write here.
permissions := {
	"contents": "read",
	"pull_requests": "read",
}

# As for the dev role: sub is the machine (`cage key show` prints it); the other claims say what the token is for.
allow if {
	input.sub == "{{machine_subject}}"
	input.cage_role == "{{cage_role}}"
	input.repository == "{{owner}}/{{name}}"
	input.repository_id == "{{repo_id}}"
	input.repository_owner_id == "{{owner_id}}"
}
