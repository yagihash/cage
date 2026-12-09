---
name: cage-ops-setup
license: MIT
description: Add a cage project to a cages repository (cage.yaml and prompts), and bring the target repository's GitHub side to where `cage project check` holds. Use when the user wants to create or re-create a cage project, or when `cage up` refuses to start. Needs cages.yaml (cage-ops-init makes it).
---

# Setting up a cage project

You are the operator, working with the user's own identity. Ask the user one question at a time, with your recommendation, for anything that is the user's to decide. Commit, push and open pull requests in the cages repository without asking; report what you did. Never guess an ID, a slug or a login: read it from a command or ask.

## First

Run `cage skill check "<this skill's base directory>/SKILL.md"`.
- Exit 0: go on.
- Exit 11: tell the user it could not be checked (what it printed), then go on.
- Any other exit: stop, and tell the user what it printed.

Work in the cages repository's root. If it has no `cages.yaml`, stop and tell the user to run the cage-ops-init skill first. For any command's flags, run `cage <command> --help`.

To re-set up a project whose `cage up` refuses to start, go straight to "The GitHub side".

## A new project

1. Ask the project's name (lowercase letters, digits, single hyphens) and its target repository (`owner/name`, exactly one). Confirm the repository exists: `gh repo view <owner/name> --json name`.
2. Make `<name>/` and write `<name>/cage.yaml`:
   ```yaml
   name: <name>
   repositories: [<owner/name>]
   github: <copy of defaults.github from cages.yaml, unless the user says otherwise>
   developer: {port: <port>, model: <model>, parallel: <n>}
   reviewer:  {port: <port>, model: <model>, parallel: <n>}
   # planner: {port: <port>, model: <model>}   # optional, see below
   ```
   - Ports: 1024–65535, different from each other and from every other project's ports (read the other `*/cage.yaml`). Suggest the next free pair from 18201.
   - Models: offer the aliases that `claude --help` names under `--model` (such as `fable`, `opus`, `sonnet`), with your recommendation for each role. Run the chosen alias once, `claude -p --model <alias> --max-turns 1 --output-format json "Reply with: ok"`, and tell the user the model it resolved to (the key of `modelUsage`), noting that an alias follows the latest model. Write the alias the user confirms.
   - `parallel`: suggest developer 1, reviewer 1 for a first project.
   - `planner` (optional): `{port: <port>, model: <model>}` turns on the planner, which stacks the next tasks toward `goals.md` and reorders the waiting ones. Ask the user whether they want it. Its port, like the others, differs from every port of every project, planner ports included (read all `*/cage.yaml` and suggest the next free one).
   - `allow_read` (optional): directories or files the agents need to read outside the worktree, such as a tool installed outside Homebrew. Write it only when the user names one. `~/.local/share/mise/installs/jactionlint` is always included.
   - `resources` (optional, on `developer`, `reviewer` or `planner`): how much of the Mac the role's agents may take. Without it they run under the QoS clamp `utility`, which keeps the user's Mac responsive; write `{qos: background}` (or `io: throttle`) only when the user finds a role still too heavy, and `{qos: off}` only when they want it unclamped. Write it only when the installed cage knows it (`cage version` is newer than 0.18.5): an older cage refuses the key and cannot start.
   - `env` (optional): environment variables the agents' commands need, such as `GOPRIVATE`, as `{NAME: "value"}` (quote every value); `developer.env` and `reviewer.env` add to it for one role. Write it only when the user names one, and never a secret: cage.yaml is committed. cage refuses names it sets or that could undo the sandbox.
   - `operator` (optional): `{approve: true}` leaves the review of the task pull requests that wait for the user to you, the operator, with `cage pr approve` (see cage-ops-usage). Ask the user whether they want it, and which pull requests it covers (for example, whether guard-loosening changes stay theirs); write it only with their yes, and only when `cage pr --help` works (an older cage refuses the `operator` key and cannot start). The operator's Approve counts as the user's for the gate.
   - `claude`: always write the real claude's path, not a bare name. `type -a claude` may list a wrapper first (cmux's shim, for example) that looks for the real one on PATH and fails inside the sandbox. Pick the entry that is Claude Code itself (usually `~/.local/bin/claude`, a link to the installed version; keep the link so updates follow) and confirm it with the user.
3. Write `<name>/prompts/developer.md` and `<name>/prompts/reviewer.md` from `templates/developer.md` and `templates/reviewer.md` in this skill's directory, and with a planner, `<name>/prompts/planner.md` from `templates/planner.md`. Fill each `{{...}}`: `{{repo}}` is `owner/name`, `{{developer_app}}` and `{{reviewer_app}}` are the slugs, `{{user}}` is the login. Then ask the user what the project is and its rules (language, build and test commands, commit style) and write them into the `## Project` section of each. Each template has a `## Development rules` section, the same in all three but for a last line for its role: go through it with the user, and write their changes, and rules of their own (such as which dependencies need their yes), in every one of the three alike. Leave the rest of the templates as they are: cage reads parts of what the agents write. The developer is given cage's `pr` skill (labels for tagpr and release notes) with no file to write; skills of the project go in `<name>/skills/<developer|reviewer|planner>/<skill>/SKILL.md`, and one named `pr` replaces cage's.
   - With a planner, talk with the user about the goals and write them in `<name>/goals.md`: what the project should do when it is done, and what matters most. You keep it up to date with the user later (ADR-063); cage's agents cannot write it, and the planner is not started without it.
4. Run `cage project info` in `<name>/`. It validates the configs; fix what it reports. Keep its JSON: it has every value the next step fills in.

## The GitHub side

Run `cage project check --json` in the project directory. For each check that does not hold, fix it as below, then run the check again. Stop when every check holds, then start `cage up` yourself in the background, set up the recurring jobs of the cage-ops-usage skill (follow-ups, progress), and tell the user it runs.

- **ghmint policies** (`.github/ghmint/<ghmint_policy>.rego` in the target repository, one per role in `roles`): write them from the examples in yagihash/cage's `.github/ghmint/`, at the tag of the installed cage (`cage version` prints `cage X.Y.Z`: read `gh api 'repos/yagihash/cage/contents/.github/ghmint/<file>?ref=vX.Y.Z' -q .content | base64 -d`; use `main` for a `dev` cage). Replace the issuer, the App, the repository and owner IDs, `machine_subject` (as `sub`) and `cage_role` with the values from `cage project info` (it also prints `cage_host`, a claim the examples do not check: leave it out); keep everything else, in particular: never give the developer or reviewer `checks` or `statuses` write. The planner's policy (`cage-planner`, with a planner only) names no `app`, so ghmint uses its default App: keep it so, and keep its permissions read only; ghmint's default App must be installed on the target repository; the user's token cannot read App installations, so ask the user to check it on the App's installation settings (it also shows once the planner gets a token, or the auto-merge workflow runs). Open a pull request on the target repository with them (`gh` as the user) and ask the user to review and merge it.
- **CI**: the target repository needs a check named `ci-ok` that passes when CI passes. If it has none, propose a workflow (see `.github/workflows/ci.yml` in yagihash/cage) in the same kind of pull request.
- **Auto-merge**: a workflow and its ghmint policy (`.github/workflows/auto-merge.yml` and `.github/ghmint/auto-merge.rego` in yagihash/cage). The workflow turns auto-merge on for pull requests that are not drafts and go into the default branch, and off for those into any other branch; an upper pull request of a stack gets it once its base becomes the default branch. tagpr's release pull request (a `tagpr-from-*` branch of the repository) never gets it: a release is the user's to merge. This is needed, not optional: once tagpr pushes with an App's token (not `GITHUB_TOKEN`), its pull request runs CI, and the gate passes it after the user's approval, so it would merge, and publish a release, by itself. A project set up with an earlier workflow (one that turned auto-merge on whatever the base, or for the release pull request) needs the workflow replaced. Its environment is restricted to the default branch; that is a repository setting, so it goes in the settings repository's pull request below.
  - The workflow runs on `pull_request_target`, which jactionlint reports as `dangerous-triggers`. If the target repository's CI runs jactionlint (yagihash's common CI does), add its baseline in the same pull request: `.github/jactionlint.yaml` with `baseline: auto` and a comment that names the finding, and `.github/jactionlint-baseline.json`, written by running `jactionlint --baseline-write` in the repository's root once `auto-merge.yml` is in place (use the binary under `~/.local/share/mise/installs/jactionlint/<version>/`; the `latest` shim can fail). The one entry it records is that trigger in `auto-merge.yml`; any other entry is a real finding to fix, not to record. yagihash/cage's own two files are the model.
  - If the settings repository restricts the events workflows may run on (yagihash's does, as Actions policies), the target repository needs `pull_request_target` allowed for `auto-merge.yml`; rivus-bench's entry is the model.
- **tagpr** (only when the target repository releases with tagpr): a cage-managed repository runs tagpr with a ghmint token. A release pull request that tagpr makes with `GITHUB_TOKEN` runs no CI, so it cannot pass `ci-ok`, and "Allow GitHub Actions to create and approve pull requests" has to stay on for it. Whatever the settings repository distributed (yagihash's distributes the `GITHUB_TOKEN` form), change it here, in the target repository's pull request:
  - Add `.github/ghmint/tagpr.rego` from `templates/tagpr.rego` in this skill's directory. Fill `{{owner}}` and `{{name}}` from the repository's `name`, `{{owner_id}}`, `{{repo_id}}` and `{{default_branch}}` from `cage project info`'s `repositories`. The subject has the same form as the one you wrote in `auto-merge.rego`; for a repository whose OIDC subject has no IDs (made before GitHub added them), use that form here too.
  - In `.github/workflows/tagpr.yml`, change only the tagpr job, and keep the rest of the file (a repository's own release jobs): `permissions: {contents: read, id-token: write}`; a first step `yagihash/ghmint-action` (pinned as in `auto-merge.yml`) with `scope: ${{ github.repository }}` and `policy: tagpr`; its token passed to `actions/checkout` (`token:`, with `persist-credentials: false`) and to tagpr (`GITHUB_TOKEN`). Leave `.tagpr` as it is.
  - After that pull request is merged and a tagpr run has passed with the new token, the settings repository's pull request (below) restricts release tags and `tagpr-*` branches to ghmint's App, and turns "Allow GitHub Actions to create and approve pull requests" off. Not before: a tagpr still on `GITHUB_TOKEN` can make neither tags nor branches once they are restricted.
  - A release pull request that tagpr opened with `GITHUB_TOKEN` before this keeps that author when tagpr updates it, and its CI runs on the App's pushes. cage tells the release pull request by its `tagpr-from-*` branch, not its author, so leave it open.
- **Repository settings and rulesets** are managed as code, never changed with `gh api` or in the browser by you. Ask the user, once, which repository manages them (yagihash's is `yagihash/.github`, with gh-infra under `repos/`), read its conventions (`CLAUDE.md`, `README.md`, the comments in its files), and open a pull request there that the user reviews and merges. The target repository needs:
  - Auto-merge allowed; merge commits allowed.
  - A ruleset on the default branch that requires the `cage/gate` status check with `integration_id` set to the gate App's ID.
  - One ruleset that requires signed commits on all branches (`~ALL`, no exclusions).
  - Neither ruleset has the developer or reviewer App among its bypass actors.
  - With tagpr (after its token is changed, see above): a ruleset that lets only ghmint's App create and update release tags (`refs/tags/v*`), ghmint's App among the bypass actors of the ruleset that protects release tags, a ruleset that lets only ghmint's App create, update and delete `tagpr-*` branches, and "Allow GitHub Actions to create and approve pull requests" off (yagihash's: no `actions.can_approve_pull_requests: true` in the entry). cage's own entry is the model.
  - The environments the workflows use (`auto-merge`, and those of the repository's own workflows). Before listing environments in the settings repository, read the live ones (`gh api repos/<owner>/<name>/environments`) and keep each that exists, with its live values, so that applying the settings does not drop one.
  Some tools (gh-infra among them) replace a ruleset of the same name whole rather than merging it: adding `cage/gate` to a default ruleset then means writing that ruleset, and any other default it replaces, in full in the repository's entry. The settings repository's conventions say so; read them before writing.
  If the user manages settings by hand, show the exact change and let the user make it.
- **Files the settings repository distributes**: before adding a workflow (CI, auto-merge) to the target repository by pull request, check whether the settings repository already distributes it (for gh-infra, a `fileset-*.yaml`). If so, add the target repository to that file set in the settings repository's pull request instead. tagpr is the exception: change it in the target repository as above, and do not use a migration of the settings repository that rewrites `tagpr.yml` whole (yagihash's `migrate-tagpr`): it would drop the repository's own release jobs.
- **App IDs** (`app-developer`, `app-reviewer`, `app-gate`): cage read the App by its slug and its ID is not the one in `cage.yaml`. Show the user what cage found, ask them to confirm it on the App's settings page, and with their yes fix `cage.yaml` (and `cages.yaml`'s defaults, if they came from there). Anything set up from the wrong ID (the gate's required check in a ruleset) must be fixed too.
- **The cages repository** (`cages-repository-closed`): the cages repository has a `.github/ghmint/*.rego` whose issuer is cage's, so an agent could get a token for it. Show the user which file it is and ask how to remove it or change its issuer; change it only with their yes.
- **undecided**: cage could not tell (for example, many rulesets, or bypass actors it cannot see). Read what it printed, look at the repository's rulesets with the user, and decide together whether the condition holds. `cage up` will not start until cage itself sees every check hold.

## Never

- Never change a ruleset or a repository setting directly (`gh api`, the browser); propose it as a pull request on the settings repository.
- Never change a ghmint policy or `cage.yaml`'s Apps without the user's explicit yes for that change.
- Never merge a pull request yourself.
- Never edit `~/.local/share/cage/`.
