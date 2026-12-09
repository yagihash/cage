# The gate's built-in rules (ADR-029). A project adds the places where a
# change needs the user's approval in package cage.project
# (key_paths := {"docs/adr/**"}); it cannot take any away. Where only a
# change to an existing file needs the user, it names the place in
# key_paths_existing (ADR-043): a file there that the pull request adds
# does not need the user. It may also
# set a limit on the size of the code a pull request changes (ADR-041):
# max_code_lines := 400, and not_code := {"*_test.go", "**/*_test.go"}, the
# globs of the files that are not code (a glob with "**/" does not match a
# file at the root: give both).
package cage.gate

# Changes here always need the user's approval: ghmint's policies,
# workflows, and the like, CODEOWNERS wherever GitHub reads it, and the
# repository's memory, which cage gives its agents
# (ADR-083).
builtin_key_paths := {".github/**", "CODEOWNERS", "docs/CODEOWNERS", "CLAUDE.md", ".claude/**"}

key_paths := builtin_key_paths | {p | some p in data.cage.project.key_paths}

key_paths_existing := {p | some p in data.cage.project.key_paths_existing}

# Any change to these needs the user.
any_change_files contains f if {
	some f in input.files
	some p in key_paths
	glob.match(p, ["/"], f)
}

# A file the pull request adds. A renamed file is not added (and its old
# path is not either: it is in input.files only as a previous path).
added(f) if {
	some c in input.changes
	c.path == f
	c.status == "added"
}

# Only a change to an existing file needs the user (ADR-043): a modified,
# removed or renamed file, on both of a rename's paths.
existing_change_files contains f if {
	some f in input.files
	some p in key_paths_existing
	glob.match(p, ["/"], f)
	not added(f)
}

key_files := any_change_files | existing_change_files

# Why each of those files needs the user, for the decision's reasons.
key_reasons contains msg if {
	some f in any_change_files
	msg := sprintf("%s is in a place where any change needs the user", [f])
}

key_reasons contains msg if {
	some f in existing_change_files
	not f in any_change_files
	msg := sprintf("%s changes an existing decision", [f])
}

key_change if count(key_files) > 0

needs_user if {
	key_change
	not input.release
}

# The lines (additions plus deletions) of the changed files that are not
# in not_code. Without a max_code_lines in the project's policy there is
# no limit.
not_code := {p | some p in data.cage.project.not_code}

is_not_code(path) if {
	some p in not_code
	glob.match(p, ["/"], path)
}

code_lines := sum([n | some c in input.changes; not is_not_code(c.path); n := c.additions + c.deletions])

missing contains msg if {
	not input.release
	limit := data.cage.project.max_code_lines
	code_lines > limit
	msg := sprintf("the code changes %d lines; the limit is %d", [code_lines, limit])
}

needs_user if {
	input.reviewer_requested_user
	not input.release
}

missing contains "the pull request is a draft" if input.draft

# A cage task's pull request passes only on the head its developer ended as
# ready on, while the task is started (ADR-057): not a
# design question's, a revised or cancelled task's, nor a head pushed since.
missing contains "the task is not started: it waits, waits for a design decision, or was cancelled" if {
	input.cage_task
	not input.task_started
}

missing contains "the developer has not ended as ready on the head commit" if {
	input.cage_task
	input.task_started
	not input.task_ready
}

missing contains msg if {
	not input.base_is_default
	input.base != ""
	msg := sprintf("the base is %s, not the default branch", [input.base])
}

missing contains "the base branch is unknown" if input.base == ""

missing contains "ci-ok has not passed on the head commit" if not input.ci_ok

missing contains "the reviewer has not approved the head commit" if {
	not input.release
	not input.reviewer_approved
}

# tagpr's release pull request (opened by the App that runs tagpr, from
# a tagpr-from-* branch of the repository) is not reviewed: it passes on
# CI while it adds to or changes CHANGELOG.md alone. Any other change in
# it, which tagpr does not make (removing CHANGELOG.md included), needs
# the user's +1 on its description, bound to this head; neither the key
# places nor the size of the code ask anything more of it.
changelog_only if {
	count(input.files) > 0
	every f in input.files {
		f == "CHANGELOG.md"
	}
	every c in input.changes {
		c.path == "CHANGELOG.md"
		c.status != "removed"
	}
}

missing contains msg if {
	input.release
	not changelog_only
	not input.user_plus_one
	msg := release_msg
}

default release_msg := "the release pull request changes more than CHANGELOG.md: the user's +1 on its description is needed"

release_msg := "the release pull request changes no file: the user's +1 on its description is needed" if {
	count(input.files) == 0
	not input.user_plus_one_unbound
}

release_msg := unbound_msg if input.user_plus_one_unbound

# The user's +1 on the pull request's body, bound to this head, stands for
# the user's approval, also of their own pull request, and lifts the stops
# for this pull request (ADR-065). Nothing else.
missing contains msg if {
	needs_user
	input.author_is_user
	not input.user_plus_one
	msg := own_pull_msg
}

default own_pull_msg := "the user's approval is needed, and the user cannot approve their own pull request: +1 its description"

own_pull_msg := unbound_msg if input.user_plus_one_unbound

# The user's +1 is there, but stands for no head the gate can tell the
# user saw: it was there when the gate first saw this head, or a commit
# was pushed after it.
unbound_msg := "the user's +1 does not count for this head (it was there before the gate saw the head, or a commit came after it): remove it and add it again"

# The user's change request stands until the user approves or dismisses
# it, whatever the pull request changes (a dismissal by anyone else does
# not count).
missing contains "the user requested changes" if {
	input.user_requested_changes
	not input.user_plus_one
}

missing contains msg if {
	some line in input.unreadable_dependencies
	msg := sprintf("cannot read %q: write Depends-On: #N", [line])
}

missing contains msg if {
	needs_user
	not input.author_is_user
	not input.user_approved
	not input.user_plus_one
	msg := user_approval_msg
}

default user_approval_msg := "the user has not approved the head commit"

user_approval_msg := sprintf("the user has not approved the head commit (%s)", [concat("; ", sort(key_reasons))]) if {
	count(key_reasons) > 0
	not input.user_plus_one_unbound
}

user_approval_msg := unbound_msg if input.user_plus_one_unbound

missing contains msg if {
	some n in input.unmerged_dependencies
	msg := sprintf("#%d (Depends-On) is not merged", [n])
}

# A stop (the Mac's tests, a scheduled workflow, the monitor) holds every
# pull request.
missing contains msg if {
	not input.user_plus_one
	some st in input.stops
	msg := sprintf("stopped by %s: %s", [st.source, st.reason])
}

decision := {
	"pass": count(missing) == 0,
	"missing": sort(missing),
	"key_files": shown_key_files,
	"needs_user": needs_user,
}

default needs_user := false

# A release pull request asks nothing of the key places: the check does
# not name them.
default shown_key_files := []

shown_key_files := sort(key_files) if not input.release
