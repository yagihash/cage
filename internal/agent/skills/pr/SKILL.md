---
name: pr
description: Commit and push a cage task's work, and open or update its pull request with its labels. Use it before you commit, and every time you create a pull request or change one's title, body or labels.
---

# Pull requests in a cage project

The project's prompt (the developer prompt you were started with) says how the task's pull requests are made: draft first, the sections of the body, the branch name. It wins over this skill. This skill adds what the prompt does not say: what to commit, the repository's template, and the labels.

## Committing

- Commit only what belongs to the task: read `git status` and `git diff` first, and stage the files by name, not with `git add -A` or `git add .`. Leave out untracked files that a run left behind (logs, build output) and anything that may hold a secret (`.env`, keys). Generated files that the repository keeps go in with the change they come from.
- A merge commit is not such a commit: keep all that the merge staged, and stage only the files whose conflicts you resolved. Taking the other side's files out would undo them on the default branch.
- After a push that changes what the pull request does, check that its title and body still say what it does: the reviewer reviews against them.

## Opening and updating

- Open the pull request as a draft (`gh pr create --draft`), with the body the prompt asks for. Give the labels below in the same `gh pr create` (`--label a --label b`), not afterwards.
- When the repository has a pull request template (`pull_request_template.md` in `.github/`, `docs/` or the root, or one of several in a `PULL_REQUEST_TEMPLATE/` directory, in any case), fill it in: `gh pr create --body` does not. Keep its order and its checklist, and tick only what is done. Keep its headings, except that one that means the same as a section the prompt asks for takes the prompt's name; add the prompt's sections it lacks. Write N/A under a heading that does not apply, but take out a `Depends-On:` line that does not: cage's gate reads it, and holds the pull request when it names no pull request.
- To change an open pull request, read its current body first (`gh pr view <n> --json body -q .body`) and change only what needs it: `gh pr edit --body` replaces all of it, and a review or the user may have added to it. Keep the title within 70 characters.
- Never open a browser, merge or approve.

## Labels

A label that the repository does not have is not created and not given: `gh label list --limit 1000 --json name -q '.[].name'` says which exist. Check the labels again whenever the change grows or shrinks, and move them with one `gh pr edit <n> --add-label ... --remove-label ...`.

### Version labels (tagpr)

Only when the repository has a `.tagpr` file or a tagpr workflow in `.github/workflows/`:

1. The label names are `majorLabels` and `minorLabels` in `.tagpr` when set, else `major` and `minor`.
2. Judge the change by semantic versioning:
   - **major**: it breaks compatibility (a public API, a configuration or a behaviour that users rely on).
   - **minor**: a backwards-compatible feature.
   - **patch**: a fix or a small change. Give no label.
3. Give the minor label for a minor change.
4. Never give the major label yourself: the user approves it. When the change is major, open the pull request without it, say why in `## Scope`, and end with `status: "question"` that asks the user whether to add it, with your reason.

### Release note labels

Only when the repository has `.github/release.yml` (read the default branch's copy: `gh api "repos/{owner}/{repo}/contents/.github/release.yml" -q .content | base64 -d`):

1. Its `changelog.categories[].labels` name the labels, and each category's `title` says what it is for.
2. Give the **one** label of the category the change fits best. When none fits clearly, give none.
3. Never give the label of a category whose labels are `*`: it collects what no other category takes.
4. A label under `changelog.exclude.labels` is for what the release notes should leave out (dependency updates, CI changes); give it only for such a change.
5. A version label above is a separate thing: it may be given with the release note label. When a category here names the major label too, that label still needs the user's approval.
