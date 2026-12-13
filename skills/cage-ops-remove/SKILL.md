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

1. Ask which project (the name of a directory of the cages repository) and so which target repository. In the project directory, run `cage project info` and keep its JSON: the repository, the roles with their `ghmint_policy` names, and the cages repository. If the cages repository is not at hand, ask the user where it is and which repository manages the target's settings (yagihash's is `yagihash/.github`, with gh-infra under `repos/`), and read its conventions (`CLAUDE.md`, `README.md`, the comments in its files).
2. Is `cage up` running for the project? `cage task list` and `logs/up.log` under `~/.local/share/cage/projects/<project>/` tell (read them; never edit that directory). `pgrep -fl "cage up"` shows the process.
3. What is open: `cage task list`, and `gh pr list -R <owner/name> --state open --json number,title,headRefName,author` for the `cage/*` branches and the `tagpr-from-*` ones.
4. Tell the user the order below, and that the project stops working at step 2: from then on cage starts nothing and `cage/gate` reports nothing.

## 2. Stop the project

1. Stop `cage up`. If you started it, send SIGINT to its PID, and wait for it to end: the first stop pauses the running developers at the end of their current tool, and says which it waits for. If you did not start it, ask the user to press Ctrl-C in its terminal. Never kill a process you did not start.
2. If you are the operator, delete your recurring jobs for the project (the follow-ups triage, the progress watch) and end the `cage notices --follow` monitor.
3. Tasks that wait (`waiting` or `design_question`): `cage task cancel NAME` for each, with the user's yes.
4. Tasks with an open pull request (`running`, `pr_open`, `review_stuck`): `cage task cancel` does not take them. Ask the user, for each pull request, one question: close it (`gh pr close`, with a comment that cage is being removed), or hand it over, which means it stays open and the user finishes it by hand: the reviewer no longer comes, so it is reviewed and merged like any other pull request once `cage/gate` is no longer required (step 3). Recommend closing the ones that are not nearly done. Before handing a pull request over, turn its auto-merge off (`gh pr merge --disable-auto`): once `cage/gate` is no longer required (step 3), a green one could otherwise merge before the user has looked at it. The task's state in the store changes only when `cage up` next reads the pull request, which it will not: it may stay `pr_open` for good, and that is harmless (never edit the store). Do not delete the `cage/*` branches yourself; list them for the user (step 6).
5. tagpr's release pull request (a `tagpr-from-*` branch) is not a task: leave it, tagpr keeps it.

## 3. The settings repository's pull request (first)

First ask the user, if the repository releases with tagpr, whether tagpr stays on ghmint's token after cage (recommend: no, put it back to the form the settings repository distributes). The answer decides the tagpr items here and in step 4.

It goes first because it takes `cage/gate` out of what the target repository needs to merge: without cage up nothing reports it, and the target repository's own pull requests (step 4) could not merge. Read the settings repository's entry for the target repository and its history (`git log -p` on it, and the entries of other repositories) to see the form from before cage, and open one pull request that brings it back to that form, or to the settings repository's default where there was none. Ask the user which when the two differ. Some tools (gh-infra among them) replace a ruleset of the same name whole: write it in full. Keep the rest as it is.

- The ruleset on the default branch: no required `cage/gate` status check (and with it the gate App's `integration_id`); the approvals, bypass actors and other rules as before cage. Whatever else the repository's CI needs (`ci-ok`) stays.
- Approvals: the number of approving reviews and the code owners' review back to the form from before cage.
- The ruleset that requires signed commits on all branches: cage added it for its agents. Ask the user whether it stays (recommend: leave it when the settings repository's other entries have it; otherwise remove it).
- Bypass: none of cage's Apps (developer, reviewer, gate) is in a ruleset's bypass actors; if one is, take it out. ghmint's App leaves the bypass actors only with the tagpr rulesets below.
- tagpr rulesets (only when tagpr goes back to `GITHUB_TOKEN`; otherwise leave them): the rulesets that let only ghmint's App create and update release tags and `tagpr-*` branches go, or loosen to the form of the settings repository's default, and "Allow GitHub Actions to create and approve pull requests" goes back on (the default's `actions.can_approve_pull_requests`), as the tagpr form of step 4 needs it. This pull request has to be merged before the one in step 4 changes tagpr: a tagpr on `GITHUB_TOKEN` can make neither tags nor branches while they are restricted.
- Environments: keep `auto-merge` for now; delete it in a later pull request once the target repository's workflow is gone (step 4). Before listing environments, read the live ones (`gh api repos/<owner>/<name>/environments`) and keep each that exists, with its live values, so that applying the settings drops none.
- Actions policies: if the settings repository restricts the events workflows may run on, and has an entry that allows `pull_request_target` for `auto-merge.yml` of this repository, remove it when the workflow goes.
- File sets: if the target repository is in a file set that distributes the auto-merge workflow (for gh-infra, a `fileset-*.yaml`), take it out of that file set, with the workflow gone in step 4. Read how the tool treats a file that leaves a set (it may delete it, or leave it).
- Auto-merge allowed and merge commits allowed: the repository's other settings stay as the settings repository's default has them.

If the user manages settings by hand, show the exact changes and let the user make them.

Ask the user to review and merge it. Go on after it is merged.

## 4. The target repository's pull request

One pull request on the target repository (`gh` as the user), from a branch of your own (not `cage/*`), with these changes. Check each file against the repository before you remove it.

- **ghmint policies for cage's roles**: delete `.github/ghmint/<ghmint_policy>.rego` for each role in `roles` (`cage-developer`, `cage-reviewer`, `cage-gate`, and `cage-planner` when there was a planner). With them gone, ghmint hands cage no token for the repository.
- **auto-merge**: the workflow `.github/workflows/auto-merge.yml` and its policy `.github/ghmint/auto-merge.rego` exist for cage's `cage/gate` flow. Ask the user whether they go or stay (recommend: delete both). Say what staying means: the workflow turns auto-merge on for every pull request into the default branch (not tagpr's release one), which then merges as soon as the repository's own rulesets are satisfied. When the workflow goes, remove its entries in `.github/jactionlint.yaml` and `.github/jactionlint-baseline.json` as well (the one `dangerous-triggers` entry; delete both files when nothing else is in them).
- **tagpr** (only when the repository releases with tagpr): put the tagpr job of `.github/workflows/tagpr.yml` back to the form the settings repository distributes (yagihash's: `GITHUB_TOKEN`, with the permissions its template has: read what it distributes, and its other repositories' `tagpr.yml`), and keep the rest of the file, the repository's own release jobs. Delete `.github/ghmint/tagpr.rego`. If the user chose in step 3 to keep tagpr on ghmint's token, change nothing here and keep its policy; otherwise put it back, so that the repository matches the others. Leave `.tagpr`.
- **ci-ok**: it is the user's CI. Leave it, and the workflow that makes it.
- **CLAUDE.md and `.claude/`**: cage's agents are given the top `CLAUDE.md` and `.claude/rules/**/*.md`, and the user or the operator wrote them. Read them: leave what is for any agent or person, and list what only makes sense under cage (the `cage/` branches, ghmint, the gate, the reviewer's rules) for the user to decide. Delete a line only with their yes.
- Anything else that names cage (docs, a CODEOWNERS entry for the Apps): list it, and change it only with the user's yes.

The title says what it does (such as `Stop managing this repository with cage`), and the description lists each change and what it leaves, with the reason. Ask the user to review and merge it, and go on after.

Once it is merged, and if the settings repository keeps the `auto-merge` environment, open a small pull request there that deletes it (read the live environments first, as above).

## 5. The cages repository's pull request

In the cages repository, open a pull request (the operator does so without asking and reports it; any other agent asks the user first):

- Delete the project's directory `<project>/` (`cage.yaml`, `prompts/`, `skills/`, `goals.md`, `policy/`, `follow-ups.md`). The history keeps them.
- `cages.yaml`: it is shared by every project, so keep it as it is while another `*/cage.yaml` exists. When the project was the last one and the user is done with cage, ask whether to remove `cages.yaml`, `.pages/` (the JWKS) and the installed cage skills (`gh skill`'s pins); recommend keeping `cages.yaml` and `.pages/` (the machine's key and the issuer still hold for the next project) and removing only what names the project.
- Anything else that names the project (a README, a pin file): list it, and change it only with the user's yes.

This does not wait for the pull requests above, but do the reads of steps 6 and 7 that need the project directory (`cage task list`, `cage project info`, `report:` in `cage.yaml`) before it is merged and pulled.

## 6. What only the user can do

Tell the user, in one list at the end, what is left for them (offer each; do not do it):

- **GitHub Apps**: remove the target repository from the Apps' installations (developer, reviewer, gate, and ghmint's default App if only cage used it for the planner). An App that still serves another project stays installed there. Delete an App only when no project uses it.
- **The progress report's issue** (only with `report:` in cage.yaml): unpin it and close it. Its title is `cage progress report: <project>` unless `report.title` says another.
- **Event subscriptions**: dispatch deletes each when its pull request closes, and they end after 24 hours. Check `gh event subscription list` and delete what is left with `gh event subscription delete ID`.
- **Branches**: the `cage/*` branches that closed or merged pull requests left (`gh api repos/<owner>/<name>/branches --paginate -q '.[].name | select(startswith("cage/"))'` lists them).
- **Runtime data**: `~/.local/share/cage/projects/<project>/` (the store, the logs, the base clone, the worktrees) holds the project's history; delete it by hand when it is no longer wanted. cage never deletes it, and neither do you.
- **Settings by hand**: any repository setting or ruleset the user manages outside code.
- **Machine and cage**: the machine's key (`cage key create`), the JWKS on GitHub Pages and the `brew` package stay for other projects; they are the user's to remove when they leave cage altogether.

## 7. Check it is done

After the pull requests are merged, read these (read only):

- `gh api repos/<owner>/<name>/rules/branches/<default branch>` has no `cage/gate` among the required status checks, and `gh api repos/<owner>/<name>/rulesets` (then `.../rulesets/<id>`, for `bypass_actors`) shows none of cage's Apps among a ruleset's bypass actors. A new pull request on the repository shows no `cage/gate` check.
- `gh api repos/<owner>/<name>/contents/.github/ghmint` lists none of cage's policies, so ghmint mints no token for a cage role (and, if you removed it, none for auto-merge or tagpr).
- the open pull requests (`gh pr list --state open --json number,headRefName`, the names starting with `cage/`) are only those the user handed over; a task's state in `cage task list` that lags behind its pull request is expected (step 2), and `cage up` is not running.
- `cage project check` fails now, which is right: the project no longer holds its conditions, so `cage up` refuses to start for it.

Report each, and what is still open from step 6.

## Never

- Never change a ruleset or a repository setting directly (`gh api`, the browser); propose it as a pull request on the settings repository.
- Never merge a pull request yourself, and never bypass a ruleset to get one merged.
- Never remove `ci-ok`, or anything of the repository's own CI, release or tests.
- Never delete the runtime data (`~/.local/share/cage/`), the machine's key, or an App.
- Never stop a process you did not start, and never start `cage up` for a project you are removing.
- Never close a pull request, cancel a task or delete a `cage/*` branch without the user's yes.
