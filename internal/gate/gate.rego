# The gate's built-in rules (ADR-029). A project adds the places where a
# change needs the user's approval in package cage.project
# (key_paths := {"docs/adr/**"}); it cannot take any away.
package cage.gate

# Changes here always need the user's approval: ghmint's policies,
# workflows, and the like, and CODEOWNERS wherever GitHub reads it.
builtin_key_paths := {".github/**", "CODEOWNERS", "docs/CODEOWNERS"}

key_paths := builtin_key_paths | {p | some p in data.cage.project.key_paths}

key_files contains f if {
	some f in input.files
	some p in key_paths
	glob.match(p, ["/"], f)
}

key_change if count(key_files) > 0

needs_user if key_change

needs_user if input.reviewer_requested_user

# Once the auditor has stepped in (ADR-031), the user decides: the user's
# approval takes the reviewer's place.
needs_user if input.audited

missing contains "the pull request is a draft" if input.draft

missing contains msg if {
	not input.base_is_default
	input.base != ""
	msg := sprintf("the base is %s, not the default branch", [input.base])
}

missing contains "the base branch is unknown" if input.base == ""

missing contains "ci-ok has not passed on the head commit" if not input.ci_ok

missing contains "the reviewer has not approved the head commit" if {
	not input.audited
	not input.reviewer_approved
}

missing contains "the user's approval is needed, and the user cannot approve their own pull request: merge it with the bypass" if {
	needs_user
	input.author_is_user
}

# The user's change request stands until the user approves or dismisses
# it, whatever the pull request changes (a dismissal by anyone else does
# not count).
missing contains "the user requested changes" if input.user_requested_changes

missing contains msg if {
	some line in input.unreadable_dependencies
	msg := sprintf("cannot read %q: write Depends-On: #N", [line])
}

missing contains "the user has not approved the head commit" if {
	needs_user
	not input.author_is_user
	not input.user_approved
}

missing contains msg if {
	some n in input.unmerged_dependencies
	msg := sprintf("#%d (Depends-On) is not merged", [n])
}

# A stop (the Mac's tests, a scheduled workflow, the monitor) holds every
# pull request.
missing contains msg if {
	some st in input.stops
	msg := sprintf("stopped by %s: %s", [st.source, st.reason])
}

decision := {
	"pass": count(missing) == 0,
	"missing": sort(missing),
	"key_files": sort(key_files),
	"needs_user": needs_user,
}

default needs_user := false
