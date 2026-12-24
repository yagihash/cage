package ghmint

# The reviewer agent of cage, in its sandbox on the user's Mac: it reads pull requests, their code and their CI. It
# writes nothing: it reads code that anyone may have put in a pull request, and may run it (a build, a test), so a token
# that could post a review would let that code approve its own pull request. cage review, outside the sandbox, posts the
# review the agent decides, with cage-reviewer.rego's token. The ID token is signed by cage with the Secure Enclave key
# of the machine and verified against the JWKS published at the issuer.
issuer := "{{issuer}}"

app := "{{app}}"

# Read only: keep every permission at read. `cage project check` fails this policy when one is not.
permissions := {
	"pull_requests": "read",
	"contents": "read",
	"issues": "read",
	"checks": "read",
	"actions": "read",
}

# As for the other roles: sub is the machine (`cage key show` prints it); the other claims say what the token is for.
# cage_role is the reviewer's, as in cage-reviewer.rego: which of the two policies a token is asked with is cage's
# choice, outside the sandbox (the proxy asks with this one for the agent).
allow if {
	input.sub == "{{machine_subject}}"
	input.cage_role == "{{cage_role}}"
	input.repository == "{{owner}}/{{name}}"
	input.repository_id == "{{repo_id}}"
	input.repository_owner_id == "{{owner_id}}"
}
