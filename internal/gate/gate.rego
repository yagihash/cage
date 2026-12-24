# The gate's built-in rules. A project adds the places where a
# change needs the user's approval in package cage.project
# (key_paths := {"docs/adr/**"}); it cannot take any away. Where only a
# change to an existing file needs the user, it names the place in
# key_paths_existing: a file there that the pull request adds
# does not need the user. It may also
# set a limit on the size of the code a pull request changes:
# max_code_lines := 400, and not_code := {"*_test.go", "**/*_test.go"}, the
# globs of the files that are not code (a glob with "**/" does not match a
# file at the root: give both).
package cage.gate

# Changes here always need the user's approval: ghmint's policies,
# workflows, and the like, CODEOWNERS wherever GitHub reads it, the
# repository's memory, which cage gives its agents, and tagpr's settings
# (.tagpr names commands that tagpr runs with its token). ".github" and
# ".claude" by themselves are those names as one entry of the tree, a
# symbolic link or a submodule: GitHub lists such a change under the name
# alone, which "/**" does not match, and it replaces the whole directory.
builtin_key_paths := {".github/**", ".github", "CODEOWNERS", "docs/CODEOWNERS", "CLAUDE.md", ".claude/**", ".claude", ".tagpr"}

# The guards mode (cage.yaml's gate.user_review: guards) asks the user for
# fewer things: only a change to what decides what the agents' tokens may do
# (ghmint's policies) or what checks them (the CI workflow, input.ci_workflow).
# The rest of .github/ (auto-merge.yml, tagpr's workflow), CLAUDE.md, .claude/
# and CODEOWNERS no longer need the user, since a token reaches no further
# than the ghmint policy lets it. The project's own key_paths stay. Two
# more places stand with the guards: ".github" as one entry of the tree,
# which replaces the policies and the CI workflow with whatever it points
# to, and .tagpr, whose commands run with the token a policy gives to the
# tagpr workflow, whatever that workflow's file says.
guards if input.user_review == "guards"

guard_paths contains ".github/ghmint/**"

guard_paths contains ".github"

guard_paths contains ".tagpr"

guard_paths contains input.ci_workflow

key_paths contains p if {
	not guards
	some p in builtin_key_paths
}

key_paths contains p if {
	guards
	some p in guard_paths
}

key_paths contains p if some p in data.cage.project.key_paths

key_paths_existing := {p | some p in data.cage.project.key_paths_existing}

# Key places match in any case: macOS's file system does not tell claude.md
# from CLAUDE.md, so on the user's Mac the one is the other. The match as
# written stays beside it: folding [!A] narrows it. upper first takes in
# the letters whose only fold is by way of the capital (a long s).
fold(s) := lower(upper(s))

in_place(p, f) if glob.match(p, ["/"], f)

in_place(p, f) if glob.match(fold(p), ["/"], fold(f))

# Any change to these needs the user.
any_change_files contains f if {
	some f in input.files
	some p in key_paths
	in_place(p, f)
}

# A file the pull request adds. A renamed file is not added (and its old
# path is not either: it is in input.files only as a previous path).
added(f) if {
	some c in input.changes
	c.path == f
	c.status == "added"
}

# Only a change to an existing file needs the user: a modified,
# removed or renamed file, on both of a rename's paths. One added at the
# place in another case is not let off: on a Mac it may take an existing
# file's place.
existing_change_files contains f if {
	some f in input.files
	some p in key_paths_existing
	in_place(p, f)
	not added_as_written(f)
}

added_as_written(f) if {
	added(f)
	some p in key_paths_existing
	glob.match(p, ["/"], f)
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

needs_user if key_change

# A pull request from another repository (a fork's) is not the project's
# own: anyone may open one, and nothing it holds was written under the
# project's roles. It needs the user, in both modes, whatever it changes.
needs_user if input.outside

key_reasons contains "the pull request comes from another repository" if input.outside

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

# In the guards mode the reviewer decides by itself: its request for the
# user's review asks nothing of the gate.
needs_user if {
	not guards
	input.reviewer_requested_user
}

missing contains "the pull request is a draft" if input.draft

# A cage task's pull request passes only on the head its developer ended as
# ready on, while the task is started: not a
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

# tagpr's release pull request (a pull request from a tagpr-from-*
# branch of the repository, whoever opened it) is not reviewed by the
# reviewer: it passes on CI and the user's approval of this head, which
# the user gives with a GitHub review. The +1 on its description does
# not stand for that approval, and neither the key places nor the size
# of the code ask anything more of it. One the user opened cannot pass:
# the user cannot approve it. The guards mode asks the same, whatever the
# release pull request changes: merging it publishes a release, which is
# the user's to decide.
needs_user if input.release

missing contains "the user has not approved the head commit of tagpr's release pull request" if {
	input.release
	not input.author_is_user
	not input.user_approved
}

missing contains "the user opened this pull request from a tagpr-from-* branch, and cannot approve it: let tagpr open the release pull request" if {
	input.release
	input.author_is_user
}

# The user's +1 on the pull request's body, bound to this head, stands for
# the user's approval, also of their own pull request (not of tagpr's
# release pull request, above), and lifts the stops for this pull request. Nothing else.
missing contains msg if {
	needs_user
	not input.release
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
	not input.release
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
