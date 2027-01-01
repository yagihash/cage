---
name: cage-ops-remove
license: MIT
description: Take a repository out of cage's management, by pull requests. Stops the project's `cage up`, settles its tasks and pull requests, and opens the pull requests that undo cage-ops-setup in the settings repository, the target repository and the cages repository, then lists what only the user can do. Use when the user wants to stop using cage for a repository, or to delete a cage project. Any agent that can reach the target repository may use it, the operator or not.
---

# Removing a repository from cage

You are an agent working with the user's own identity: the operator, or any other agent that can reach the target repository. Ask the user one question at a time, with your recommendation, for anything that is the user's to decide. Every change to a repository goes in a pull request that the user reviews and merges; you change nothing by `gh api` or in the browser. Never guess an ID, a slug or a login: read it from a command or ask.

This undoes what the cage-ops-setup skill did, so read it for what each part is.

## First

Run `cage skill check "<this skill's base directory>/SKILL.md"`.
- Exit 0: go on.
- Exit 11: tell the user it could not be checked (what it printed), then go on.
- Any other exit: stop, and tell the user what it printed.

For any command's flags, run `cage <command> --help`.

## 1. Where things stand

1. Ask which repository (`owner/name`) and whether a project of the cages repository manages it. If one does (a directory of the cages repository), run `cage project info` in the project directory and keep its JSON: the repository, the roles with their `ghmint_policy` names, and the cages repository. If the cages repository is not at hand, ask the user where it is and which repository manages the target's settings (yagihash's is `yagihash/.github`, with gh-infra under `repos/`), and read its conventions (`CLAUDE.md`, `README.md`, the comments in its files).
   - **No project** (the user already removed it, or there never was one): there is no `cage project info`, so read what is left from the target repository alone, with `gh` as the user, and take the names from it:
     - `gh api repos/<owner>/<name>/contents/.github/ghmint -q '.[].name'`: the policies (a 404 means none are left: go on to the rulesets). A `cage-*.rego` whose `input.cage_role` is `dev`, `review`, `gate` or `plan` is a cage role's policy; read it to be sure (its `issuer` is the cages repository's, and it names the machine in `sub`). `auto-merge.rego` goes with `.github/workflows/auto-merge.yml`; `tagpr.rego` is tagpr's. Their names stand in for `roles`' `ghmint_policy` below.
     - `gh api repos/<owner>/<name>/rulesets` (then `.../rulesets/<id>`): a required `cage/gate` status check with its `integration_id`, the signed-commits ruleset, and bypass actors that are cage's Apps (the Apps named in the `cage-*.rego` policies' `app`).
     - the settings repository's entry for the repository, as in step 3.
     - `gh api repos/<owner>/<name>/branches --paginate -q '.[].name | select(startswith("cage/"))'` and `gh pr list -R <owner>/<name> --state open --json number,title,headRefName,author`: the `cage/*` branches and pull requests, and the `tagpr-from-*` ones.
     - the top `CLAUDE.md` and `.claude/`, as in step 4.
     - A repository may keep some of these files for another reason, such as the live setup of something other than cage, or files that templates were copied from. Ask the user, for each file, whether it goes, and delete it only with their yes.
2. Is `cage up` running for the project? `cage task list` and `logs/up.log` under `~/.local/share/cage/projects/<project>/` tell (read them; never edit that directory). `pgrep -fl "cage up"` shows the process. With no project there is no `cage up` and no task to look at: go on.
3. What is open: `cage task list` (with a project), and `gh pr list -R <owner/name> --state open --json number,title,headRefName,author` for the `cage/*` branches and the `tagpr-from-*` ones.
4. Tell the user the order below, and that the project stops working at step 2: from then on cage starts nothing and `cage/gate` reports nothing. With no project, say that step 2's items 1 to 3 and step 5 are skipped, and that only what is on GitHub changes.

## 2. Stop the project

With no project, skip items 1 to 3 (no `cage up`, no recurring jobs, no tasks) and do item 4 for the open `cage/*` pull requests with `gh` alone (ignore what it says of the task store): close or hand over each with the user's yes, then items 5 and 6 (item 6 turns auto-merge off before step 3).

1. Stop `cage up`. If you started it, send SIGINT to its PID, and wait for it to end: the first stop pauses the running developers at the end of their current tool (one that only waits for a command in the background is stopped at once), and says which it waits for. If you did not start it, ask the user to press Ctrl-C in its terminal. Never kill a process you did not start.
2. If you are the operator, delete your recurring jobs for the project (the 6-hour follow-ups triage and tidy, the progress watch) and end the background `cage notices --next` command.
3. Tasks that wait (`waiting` or `design_question`): `cage task cancel NAME` for each, with the user's yes.
4. Tasks that have started (`running`, `pr_open`, `review_stuck`): a plain `cage task cancel` does not take them. A `running` task with no pull request: `cage task cancel --force NAME`, with the user's yes. For the others, ask the user, for each pull request, one question: close it (`cage task cancel --force NAME` closes every open pull request of the task with a comment and cancels the task; from the project directory, with a cage that has `--force`, else `gh pr close` with a comment that cage is being removed), or hand it over, which means it stays open and the user finishes it by hand: the reviewer no longer comes, so it is reviewed and merged like any other pull request once `cage/gate` is no longer required (step 3). Recommend closing the ones that are not nearly done. Before handing a pull request over, turn its auto-merge off (`gh pr merge --disable-auto`): once `cage/gate` is no longer required (step 3), a green one could otherwise merge before the user has looked at it. The state of a handed-over task in the store changes only when `cage up` next reads the pull request, which it will not: it may stay `pr_open` for good, and that is harmless (never edit the store). Do not delete the `cage/*` branches yourself; list them for the user (step 6).
5. tagpr's release pull request (a `tagpr-from-*` branch) is not a task: leave it, tagpr keeps it.
6. Take auto-merge away before `cage/gate` stops being required (step 3), with the user's yes. Until the target repository's pull request (step 4) removes the auto-merge workflow, it still turns auto-merge on for every pull request that is opened or made ready, anyone's included (a fork's, a dependency bot's), and with `cage/gate` no longer required such a pull request merges on the other checks alone, before anyone looked at it. So, in this order: disable the workflow (`gh workflow disable auto-merge.yml -R <owner>/<name>`; it stays in the repository, and runs nothing; whether a workflow is on is not something a settings repository holds, so this one change is made with `gh`, and no ruleset or repository setting is), then turn auto-merge off on every open pull request that has it, not only those handed over (`gh pr list -R <owner>/<name> --state open --json number,autoMergeRequest -q '.[] | select(.autoMergeRequest != null) | .number'`, and `gh pr merge --disable-auto` for each). Check that the list is empty before step 3. If the user keeps the workflow (step 4), enable it again only when they say so (`gh workflow enable`), and tell them what it then does.

## 3. The settings repository's pull request (first)

Only after step 2's item 6: the auto-merge workflow is disabled and no open pull request has auto-merge on. It goes before the target repository's pull request because it takes `cage/gate` out of what the target repository needs to merge: without cage up nothing reports it, and the target repository's own pull requests (step 4) could not merge. Read the settings repository's entry for the target repository and its history (`git log -p` on it, and the entries of other repositories) to see the form from before cage, and open one pull request that brings it back to that form, or to the settings repository's default where there was none. Ask the user which when the two differ. Some tools (gh-infra among them) replace a ruleset of the same name whole: write it in full. Keep the rest as it is.

- The ruleset on the default branch: no required `cage/gate` status check (and with it the gate App's `integration_id`); the approvals, bypass actors and other rules as before cage. Whatever else the repository's CI needs (`ci-ok`) stays.
- Approvals: the number of approving reviews and the code owners' review back to the form from before cage.
- The ruleset that requires signed commits on all branches: cage added it for its agents. Ask the user whether it stays (recommend: leave it when the settings repository's other entries have it; otherwise remove it).
- Bypass: none of cage's Apps (developer, reviewer, gate) is in a ruleset's bypass actors; if one is, take it out. ghmint's App stays where the tagpr rulesets have it.
- tagpr rulesets: leave them (the restriction of release tags and `tagpr-*` branches to ghmint's App, and "Allow GitHub Actions to create and approve pull requests" off). tagpr stays on ghmint's token: that setup runs the release pull request's CI and keeps tags from anyone else, and nothing in it needs cage.
- Environments: keep `auto-merge` for now; delete it in a later pull request once the target repository's workflow is gone (step 4). Before listing environments, read the live ones (`gh api repos/<owner>/<name>/environments`) and keep each that exists, with its live values, so that applying the settings drops none.
- Actions policies: if the settings repository restricts the events workflows may run on, and has an entry that allows `pull_request_target` for `auto-merge.yml` of this repository, remove it when the workflow goes.
- File sets: if the target repository is in a file set that distributes the auto-merge workflow (for gh-infra, a `fileset-*.yaml`), take it out of that file set, with the workflow gone in step 4. Read how the tool treats a file that leaves a set (it may delete it, or leave it).
- Auto-merge allowed and merge commits allowed: the repository's other settings stay as the settings repository's default has them.

If the user manages settings by hand, show the exact changes and let the user make them.

Ask the user to review and merge it. Go on after it is merged.

## 4. The target repository's pull request

One pull request on the target repository (`gh` as the user), from a branch of your own (not `cage/*`), with these changes. Check each file against the repository before you remove it.

- **ghmint policies for cage's roles**: delete `.github/ghmint/<ghmint_policy>.rego` for each role in `roles`, or with no project for each cage role policy found in step 1 (usually `cage-developer`, `cage-reviewer`, `cage-reviewer-read`, `cage-gate`, and `cage-planner` when there was a planner); a `cage-*.rego` that fits no role is listed for the user, not deleted. With them gone, ghmint hands cage no token for the repository.
- **auto-merge**: the workflow `.github/workflows/auto-merge.yml` and its policy `.github/ghmint/auto-merge.rego` exist for cage's `cage/gate` flow. Ask the user whether they go or stay (recommend: delete both). Say what staying means: the workflow turns auto-merge on for every pull request into the default branch (not tagpr's release one), which then merges as soon as the repository's own rulesets are satisfied. When the workflow goes, remove its entries in `.github/arbitre.yaml` and `.github/arbitre-baseline.json` (`jactionlint` in place of `arbitre` in a repository set up before the tool was renamed) as well (the one `dangerous-triggers` entry; delete both files when nothing else is in them).
- **tagpr**: leave it. `.github/workflows/tagpr.yml`, `.github/ghmint/tagpr.rego` and `.tagpr` stay: tagpr keeps running on ghmint's token. What cage did with tagpr's release pull request (the gate's rule for `tagpr-from-*`, the auto-merge workflow leaving it alone) goes with the gate and the auto-merge workflow.
- **ci-ok**: it is the user's CI. Leave it, and the workflow that makes it.
- **CLAUDE.md and `.claude/`**: cage's agents are given the top `CLAUDE.md` and `.claude/rules/**/*.md`, and the user or the operator wrote them. Read them: leave what is for any agent or person, and list what only makes sense under cage (the `cage/` branches, ghmint, the gate, the reviewer's rules) for the user to decide. Delete a line only with their yes.
- Anything else that names cage (docs, a CODEOWNERS entry for the Apps): list it, and change it only with the user's yes.

The title says what it does (such as `Stop managing this repository with cage`), and the description lists each change and what it leaves, with the reason. Ask the user to review and merge it, and go on after.

Once it is merged, and if the settings repository keeps the `auto-merge` environment, open a small pull request there that takes it out (read the live environments first, as above). Read whether the settings tool deletes an environment that leaves the manifest: some do not (gh-infra, yagihash's, leaves it). If it does not, the live environment stays after the apply: add it to step 6 for the user to delete by hand, and say so in the pull request.

## 5. The cages repository's pull request

With no project, skip this step: there is no directory to delete. (If `cages.yaml` or the pins still name the repository, list that for the user.)

In the cages repository, open a pull request (the operator does so without asking and reports it; any other agent asks the user first):

- Delete the project's directory `<project>/` (`cage.yaml`, `prompts/`, `skills/`, `goals.md`, `later-goals.md`, `policy/`, `follow-ups.md`). The history keeps them.
- `cages.yaml`: it is shared by every project, so keep it as it is while another `*/cage.yaml` exists. When the project was the last one and the user is done with cage, ask whether to remove `cages.yaml`, `.pages/` (the JWKS) and the installed cage skills (`gh skill`'s pins); recommend keeping `cages.yaml` and `.pages/` (the machine's key and the issuer still hold for the next project) and removing only what names the project.
- Anything else that names the project (a README, a pin file): list it, and change it only with the user's yes.

This does not wait for the pull requests above, but do the reads of steps 6 and 7 that need the project directory (`cage task list`, `cage project info`) before it is merged and pulled.

## 6. What only the user can do

Tell the user, in one list at the end, what is left for them (offer each; do not do it):

- **GitHub Apps**: remove the target repository from the Apps' installations (developer, reviewer, gate, and ghmint's default App if only cage used it for the planner). An App that still serves another project stays installed there. Delete an App only when no project uses it.
- **An old progress report's issue**: an older cage could write a progress report into a pinned issue, which nothing updates any more. Look for an open issue by the developer App (`gh issue list -R <owner>/<name> --search "author:app/<developer App's slug>"`; its title is `cage progress report: <project>` unless `report.title` in an earlier `cage.yaml` said another); if there is one, unpin it and close it.
- **Event subscriptions**: `cage up` deletes each when its pull request closes, and they end after 24 hours. Check `gh event subscription list` and delete what is left with `gh event subscription delete ID`.
- **Branches**: the `cage/*` branches that closed or merged pull requests left (`gh api repos/<owner>/<name>/branches --paginate -q '.[].name | select(startswith("cage/"))'` lists them).
- **Runtime data** (with a project, or one that was removed before): `~/.local/share/cage/projects/<project>/` (the store, the logs, the base clone, the worktrees) holds the project's history; delete it by hand when it is no longer wanted. cage never deletes it, and neither do you.
- **Settings by hand**: any repository setting or ruleset the user manages outside code.
- **Environments the settings tool leaves**: the `auto-merge` environment, when the tool does not delete what leaves its manifest (step 4): Settings → Environments, or `gh api -X DELETE repos/<owner>/<name>/environments/auto-merge`.
- **Machine and cage**: the machine's key (`cage key create`), the JWKS on GitHub Pages and the `brew` package stay for other projects; they are the user's to remove when they leave cage altogether.

## 7. Check it is done

After the pull requests are merged, read these (read only):

- `gh api repos/<owner>/<name>/rules/branches/<default branch>` has no `cage/gate` among the required status checks, and `gh api repos/<owner>/<name>/rulesets` (then `.../rulesets/<id>`, for `bypass_actors`) shows none of cage's Apps among a ruleset's bypass actors. A new pull request on the repository shows no `cage/gate` check.
- `gh api repos/<owner>/<name>/contents/.github/ghmint` lists none of cage's policies, so ghmint mints no token for a cage role (and, if you removed it, none for auto-merge; `tagpr.rego` stays).
- no open pull request has auto-merge on unless the user turned it on (`gh pr list --state open --json number,autoMergeRequest`), and the auto-merge workflow is gone, or disabled (`gh workflow list -R <owner>/<name> --all`) when the user kept the file.
- the open pull requests (`gh pr list --state open --json number,headRefName`, the names starting with `cage/`) are only those the user handed over; a task's state in `cage task list` that lags behind its pull request is expected (step 2), and `cage up` is not running.
- `cage project check` fails now, which is right (with a project; without one there is nothing to run): the project no longer holds its conditions, so `cage up` refuses to start for it.

Report each, and what is still open from step 6.

## Never

- Never change a ruleset or a repository setting directly (`gh api`, the browser); propose it as a pull request on the settings repository.
- Never merge a pull request yourself, and never bypass a ruleset to get one merged.
- Never remove `ci-ok`, or anything of the repository's own CI, release or tests.
- Never delete the runtime data (`~/.local/share/cage/`), the machine's key, or an App.
- Never stop a process you did not start, and never start `cage up` for a project you are removing.
- Never close a pull request, cancel a task or delete a `cage/*` branch without the user's yes.
