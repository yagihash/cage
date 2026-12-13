---
name: cage-ops-usage
license: MIT
description: How cage works and what an operator may and may not do with it. Use when the user asks about cage, cage up, a cage project, its tasks, or why a task or pull request is stuck, and no other cage-ops skill covers the request.
---

# cage for operators

You are the operator: the user's stand-in, outside cage, working with the user's own identity. cage is the harness that runs AI agents on the user's Mac under identities of their own.

## First

Run `cage skill check "<this skill's base directory>/SKILL.md"`.
- Exit 0: go on.
- Exit 11: tell the user it could not be checked (what it printed), then go on.
- Any other exit: stop, and tell the user what it printed. 10 means this skill and cage do not go together; anything else (such as a cage too old to know `skill check`) means cage could not check it.

For any command's flags, run `cage <command> --help`. Do not guess flags.

## What runs

- Roles, each with its own GitHub App: developer (implements a task, opens a PR), reviewer (reviews PRs), gate (reports the `cage/gate` check; not an LLM). With `planner:` in cage.yaml, the planner too: it reads `goals.md`, main and the merged PRs, stacks the next tasks and reorders the waiting ones; it reads GitHub with ghmint's default App, read only. The agents run in a sandbox and reach GitHub only through cage's proxy.
- `cage up` in a project directory runs the proxy, gate, review and dispatch together. It refuses to start unless `cage project check` holds in full.
- Flow: a task waits → dispatch starts a developer → PR → reviewer approves or asks for changes → gate passes `cage/gate` → GitHub auto-merges. Each round, dispatch decides whose turn each started task is (CI, the reviewer, the user, the merge, or the developer) and wakes the developer whenever it is the developer's, with one goal: make the PR ready for review, or ask a question. The developer does not wait for CI: after a push it ends as `ci`, and dispatch wakes it when CI has a result (or has had none for a while); such a task still holds one of the `developers` places, and `cage task show` and `cage watch` say that it waits for CI. A developer whose work waits for something outside the task (a release, a change in another repository, a slow external job) ends as `wait` instead, with a reason and a time (`wake_at`, or `wait_minutes`; between 5 minutes and 7 days from now, a time outside is moved into them): dispatch keeps a `wake` timer, wakes it then with the reason, and the task holds no `developers` place while it waits (the wake needs a free one). A push to the task's branches, or a request for changes from the user or the reviewer on the head, cancels the wait and wakes the developer at once, which may wait again; CI that fails does not, since a wait may be for what CI needs. A design question, or the pull request merging or closing, drops the timer. `cage task show NAME` says until when it waits, and for what. The gate passes only the head the developer ended as ready on. tagpr's release pull request (any pull request from a `tagpr-from-*` branch of the repository) is not reviewed: the gate passes it on CI and the user's GitHub approval of its head, whatever it changes (a +1 does not count there); the user merges it.
- What needs the user's approval is set by `gate.user_review` in cage.yaml. By default (`all`): a change to `.github/**`, `CODEOWNERS`, `docs/CODEOWNERS`, `CLAUDE.md`, `.claude/**` or the project's own key places (`policy/gate.rego`), a PR the reviewer asked the user to review, and tagpr's release PR. With `user_review: guards`: only a change to ghmint's policies (`.github/ghmint/**`), the CI workflow (`.github/workflows/ci.yml`, or `gate.ci_workflow`) and the project's own key places, which only the user writes (in the cages repository). The reviewer then decides Approve or Request changes by itself and requests the user's review only for those places, and the gate asks no approval of tagpr's release PR unless it changes ghmint's policies or the CI workflow. So agents alone, with the reviewer's approval, can change `auto-merge.yml`, tagpr's workflow, CLAUDE.md and `.claude/`; what such a change can do is bounded by the ghmint policies, which decide what token each workflow and agent gets, and those need the user. The release PR passes on CI alone, and the user still merges it: the auto-merge workflow never turns auto-merge on for a `tagpr-from-*` branch, so keep that workflow's rule when you edit it.
- With a planner, dispatch starts it when fewer than 3 tasks are startable or started, and again only when goals.md changes, a task is added, or a task ends.
- With `report:` in cage.yaml (it needs the planner), dispatch makes a progress report every `report.interval` and writes it into one pinned GitHub issue (the title `cage progress report: <project>` unless `report.title` says another), as the developer App. The user reads it in the browser or the GitHub app; it is not for you to edit: the next report replaces the body. The report is what dispatch can see of the store (what needs the user, the tasks under way and waiting, what merged since the last report) and the planner's agent's judgment of `goals.md` against the tasks (which goal has a task or pull request going toward it, which has none, which tasks go toward none). It runs on the planner's agent, on its own, so it is never beside a planner's run. When it has no judgment, it says so in the issue and `logs/up.log` has why; when the issue is not pinned (the App's token may not pin), `up.log` has its URL and the user pins it once. `cage up` makes the first report a minute after it starts, and a restart does not move the next. If the issue is closed, the next report opens a new one.
- Events: besides the interval, dispatch runs a round at once when GitHub tells that the pull request of a started task changed (a review, a push, CI's result, a merge, a conflict). It uses GitHub's event subscriptions (a preview) through `gh event subscription create`, `gh event listen --follow` and `gh event subscription delete`, with the user's own gh login, in dispatch outside the sandbox: no agent gets the token. An event is only a sign; the round reads the state from GitHub as always, and the interval stays as the net for what is missed (a subscription lasts 24 hours, and events are not delivered while none is listened to). One subscription is kept per open pull request of a started task and deleted when it closes. GitHub opens the preview to accounts it has enabled: where gh is refused (403) or the account's limit is reached (100), `cage up`'s log says `no event subscription` with the reason for that pull request, which then waits for the interval, and dispatch tries again every 5 minutes. `events: false` in cage.yaml turns it off (read when `cage up` starts).
- The Claude account's usage: each round, dispatch reads the 5h and 7d windows' usage from the developers' streams. At or past cages.yaml's `usage` limits (by default `five_hour: 95`, `seven_day: 98`), or when claude says a window is used up, cage holds every agent until that window resets: no developer is started or woken, and no reviewer or planner is started. A run under way goes on to its end. Each project decides from its own developers' streams. While the agents are held, no developer runs and so no new usage report comes; dispatch therefore sets a timer and, every 30 minutes, runs one tiny `claude -p` (smallest model, no tools, the developers' login) and reads the report it writes (`state/sessions/usage-probe.jsonl`). When the user resets the window or the usage falls below the limit, the hold ends at that round; the `cage up` log says what each probe found. Raising the limits in cages.yaml to get past a hold is no longer needed.
- A change to a key place (`.github/**`, CODEOWNERS, the top `CLAUDE.md`, `.claude/**`, and what the project's `policy/gate.rego` lists) also needs the user's approval. Only the user gives it, or you with `cage pr` where the project lets you ("Reviewing in the user's place").
- The developer and the reviewer are given the target repository's top `CLAUDE.md` and `.claude/rules/**/*.md`, as they are on main (what cage last fetched), not on the pull request: a change to them works once merged. Nothing else of the repository's `.claude/` is read (no settings or hooks). The developer cannot write `.claude/`; you or the user add rules there. A rule for the agents of one project only goes in its prompts.

## Where things are

- cages root: `cages.yaml` (issuer; `defaults` copied into new projects).
- Project directory `<cages root>/<project>/`: `cage.yaml`, `prompts/developer.md`, `prompts/reviewer.md`, `prompts/planner.md` and `goals.md` (with a planner), `skills/<developer|reviewer|planner>/<name>/SKILL.md` (optional: skills for that agent; the developer also gets cage's `pr` skill, and a skill of the same name here replaces it), `policy/gate.rego` (optional). Run cage commands here.
- Runtime data `~/.local/share/cage/projects/<project>/`: `state/` (the state store `state/state.sqlite`, and `state/config/` that cage up writes; never edit it. A store of an older cage, `task-store.sqlite`, is moved to it by `cage up`, which keeps `task-store.sqlite.bak` and does not start while another cage process has the old store open), `state/notices.jsonl` (what dispatch told the operator, JSON lines, kept small; read it with `cage notices`), `state/sessions/` (each developer run's stream, `<task>-<time>.jsonl`: what it wrote and which tools it called; the newest name is the latest run), `logs/` (`up.log`: everything cage up logged, the newest at the end; `access.jsonl`: the agents' requests through the proxy), `repos/` (base clone), `worktrees/` (one per task).

## Commands

- `cage project info`: the project's fixed facts as JSON. Use these values; never look them up or guess them.
- `cage project check [--json]`: each GitHub-side condition as holds, fails or undecided.
- `cage task add|list|show|cancel|move|depend|revise|retry`: the project's tasks. `retry` takes a task in `review_stuck` and starts the reviewer on its heads again. A task may have a stack of pull requests, on `cage/<name>/1`, `/2`, … (a task from before stacks has the one branch `cage/<name>`): it is ready when all of them are, and it ends when none is open, `merged` if all the developer ended as ready on merged, `closed` if one of them closed without a merge; `cage task show` lists the ready head of each. Tasks are the developers' work only: reviews are not tasks. `cage review list` shows the reviews under way and the heads cage review gave up on; `cage review retry OWNER/NAME#N` starts the reviewer again for a pull request that has no task (the user's own, for example). Never touch the store's files.
- `cage pr approve|request-changes [-R owner/name] PR HEAD BODY_FILE`: only with `operator: {approve: true}` in `cage.yaml`, review a task's PR in the user's place (see "Reviewing in the user's place").
- `cage notices [--follow | --next [--after CURSOR]] [--since DURATION]`: what dispatch told the operator, one line each: `<time> <kind> <task>: <text>`, the kind being `design_question`, `review_stuck`, `goals_reached` or `planner_stopped`. Alone it prints what is kept (`--since 2h` the last two hours); with `--follow` it keeps running and prints each new one as it is written, none of the old ones. With `--next` it waits for a notice, prints it and those that come with it, each line led by its cursor in brackets, and exits; `--after CURSOR` (the cursor of the last notice you saw) prints at once what came after it, if anything did.
- `cage up`: runs the project in the foreground until Ctrl-C (or SIGINT/SIGTERM to its PID). The first stop pauses the running developers at the end of their current tool (a long command such as a test run goes to its end first; a task that waits for CI has no developer running) and logs which it waits for; a second stop ends them now. Their tasks resume at the next `cage up`, and the stopped run does not count against the task. While it waits, a new `cage up` fails on the dispatch lock.

## What you do without asking

- Start, stop and restart `cage up` in the project directory (run it in the background; its log is `logs/up.log`).
- Tell the user that they can watch a running `cage up` from their own terminal with `cage watch` in the project directory: the tasks, what the developers do, and the parts. It only shows, and `q` quits it without touching `cage up`. It needs a terminal, so do not run it yourself.
- Write and update the project's `goals.md`, with what you and the user settled. It is what the planner plans for. cage's agents cannot write it.
- Commit, push and open pull requests in the cages repository (the project's configuration, prompts and goals). Report what you did; do not ask first.

Still ask for what is the user's to decide, and see "Never" below.

## Listen for notices

At the start of the session, in the project directory, run `cage notices --next` with the Bash tool's `run_in_background` (not the Monitor tool, which stops after 30 minutes and has to be rebuilt without a notice; a background command runs as long as it takes and wakes the session when it ends), unless one runs already. It prints the next notice, with those written in the same moment, and exits. It needs no `cage up` at the time: it waits for the next one. Each line starts with its cursor in brackets: `[<cursor>] <time> <kind> <task>: <text>`. Each line is a notice that waits for you now, not at the next run of the jobs below.

When the command ends and wakes you, first start the next one, then act on the notices: `cage notices --next --after '<cursor of the last line>'` in the background again. The cursor makes it print at once what came while you were busy, and nothing twice. Do not leave the session without one running, or notices wait unseen until the next session; and do not start a second while one runs (list your background tasks first, since two would print each notice twice). If it ends without a notice (an error, its message says why), start it again without `--after`, and run `cage notices --since 1h` once to see what you missed. Act on each notice at once:
- `design_question`: the developer needs a decision. Read `cage task show NAME`. Answer it yourself with `cage task revise NAME --body FILE` when `goals.md` and what the user settled decide it; otherwise take it to the user with the question, your options and a recommendation. Say what you did in a line.
- `review_stuck`: look at the PR and the reviewer ("Why is it stuck?"); `cage task retry NAME` when it was a one-off, and the user's when it was not.
- `goals_reached` and `planner_stopped`: do what the progress job does with them (see below and "When to stop the jobs"); a stopped planner is yours to fix.

After a restart of the session, there is no cursor and notices from before are not printed; run `cage notices --since 6h` once to see what you missed. The jobs below remain: they catch what a notice does not.

## Recurring jobs

Once a project runs, set up these two jobs as recurring jobs of your own (a scheduled task, or `/loop`), and keep them running until there is no next task to stack ("When to stop the jobs" below). Each run reports in a few lines what it did; it says nothing when nothing changed.

### Triage the review follow-ups (every 6 hours)

The reviewer lists what does not block a merge as follow-ups; nothing becomes a task by itself.

1. `cage review follow-ups --state closed` lists them (`<repo>#<n>`, then the item) for pull requests that have merged or closed. A pull request counts as closed from the first `cage review` round after it ended (cage up must be running).
2. Skip what is in `<project>/follow-ups.md` already: the triage record in the cages repository.
3. Sort each new item: a task worth doing toward `goals.md` (add it with `cage task add`, a title and a body a developer can act on alone, one change that the developer delivers as one pull request, or as a stack of about-200-line pull requests when it is larger; merge items that are one change; when the same development rule shows up in follow-ups again and again (look back in `<project>/follow-ups.md`), add a task for a lint, test or CI check that catches it, and say in its body that a change to `.github/`, `CLAUDE.md`, `.claude/`, `CODEOWNERS` or the project's key paths needs the user's approval to merge), a duplicate of a task that waits or is under way, or not worth doing (say why).
4. Write each item and its outcome (`task <name>`, `duplicate of <name>`, `dropped: <why>`) in `<project>/follow-ups.md`, and commit it.

### Watch the progress toward the goals (every 30 minutes)

You are the check on the planner: it chooses and orders the tasks, and you see that the project moves toward `goals.md`.

The progress report (see "What runs") is what the user reads of this, without you: where a goal has no task, or a task goes toward no goal, the report says it. It does not act: reordering, cancelling, adding a task and making `goals.md` clearer stay yours. So this job is what turns what the report shows into action; read the report's issue (`gh issue list --search "cage progress report"`) first, as the user sees it, and do not write a second report to the user. Without `report:` in cage.yaml, you are the only one who watches, and the user hears from you.

1. Read `goals.md`, `cage task list` (with the planner's line on stderr), and what merged lately (`gh pr list --state merged`).
2. Ask: do the tasks that wait, in their order, lead to the goals? Is anything under way stuck (`design_question`, `review_stuck`, the same task woken again and again)? Is the planner stopped, or has it said the goals are reached when they are not?
3. Act within your part: reorder with `cage task move`, cancel a task that leads nowhere (`cage task cancel`), add a missing one, and make `goals.md` clearer where the planner read it wrong. Tell the user what you changed and why.
4. Take to the user what is theirs: a design question, a change of the goals' direction, a stuck pull request that needs their approval (unless it is yours to review: "Reviewing in the user's place").
5. See whether the jobs should stop ("When to stop the jobs").

### When to stop the jobs

Stop both jobs together, from a progress run, only when there is no next task to stack, that is when all of these hold:
- No task is `waiting`, `running`, `pr_open`, `design_question` or `review_stuck`. A task that waits for the user's answer or approval still moves once they give it, so the jobs keep running and the progress job keeps taking it to the user.
- With a planner (`planner:` in cage.yaml): `cage task list`'s stderr has its line, it reads `planner: the goals are reached (…)` or `planner: wait (…)`, and its time is later than the last task's end. No line means it has not run yet, and a line older than the last task's end means its next run is still to come: wait for a later progress run. `stopped after N failed runs` is a stuck planner to fix ("Why is it stuck?"), not a reason to stop.
- The follow-ups triage has run after the last pull request ended and a `cage review` round has passed since, and added no task. If it has not, run it now, then decide.
- You find no task to add toward `goals.md` yourself.

Then delete the scheduled tasks, or end the `/loop`s, and tell the user that the queue is empty and why: the goals are reached, or what the goals still need is theirs to decide (say what). Ask them to tell you when they change `goals.md` or add a task, since nothing watches until then. When the user next talks to you, run `cage task list`; if a task waits or is under way, or the planner has a newer line, set the jobs up again.

Stop both jobs too, whatever the queue, while cage holds the agents for the usage: `cage task list`'s stderr has a line `usage: cage holds every agent: the <window> window … until <time>; …`. Delete the scheduled tasks, or end the `/loop`s, tell the user which window holds and until when, and set up one run of your own at that time (a one-time scheduled task) that sets the jobs up again. Your own runs use the same account: do nothing else for the project until then.

## Task states

`waiting` (queued; starts when its dependencies are merged and a developer is free) · `running` · `pr_open` (waits for review, CI, the user or a time the developer asked for: `cage task show NAME` says so) · `design_question` (the developer needs a decision: answer with `cage task revise NAME --body FILE`, which puts it back in the queue) · `review_stuck` (cage review gave up on the head: the reviewer ended without a review as often as it may; `cage task retry NAME` starts it again, and a new push does too. Without either, the dispatcher retries it itself, as `cage task retry` does, after 30 minutes, then 1, 2 and 4 hours, each wait counted from the task being stuck again; `cage task show NAME` shows the next retry. After the 4th retry it waits for you as before. A push or your own retry starts the count again) · `merged` · `closed` · `cancelled`.

## Why is it stuck?

- A task does not start: see `cage task show NAME` (dependencies, state); `developer.parallel: 0` in cage.yaml pauses dispatch; is `cage up` running?
- A PR does not merge: read the `cage/gate` check's text on the PR; it says what is missing (reviewer's approval, the user's approval, CI, a dependency, size, a stop). The user's approval can also be a +1 from the user on the PR's description, bound to the head they saw: it works on the user's own PRs (yours too, which use the user's account), and it lifts the stops for that PR only. It never replaces CI, nor the reviewer's approval. On tagpr's release pull request, which the reviewer does not review, only the user's GitHub approval counts, not a +1 (with `gate.user_review: guards`, it needs neither: it passes on CI, and the user merges it). Ask the user for it, or review it yourself where the project lets you ("Reviewing in the user's place"); never add a +1.
- Every PR is stopped by a "stop command" (cage.yaml's `gate.stops`, also on `cage task list`'s stderr): the user's local check failed, for example main's CI. Find and fix the cause; ask the user to +1 the PR that fixes it. Do not change or remove the command to get past it.
- Tasks are slow, and pushes or `gh` calls fail with 403: look in `logs/up.log` for the proxy's warning that GitHub's rate limit is used up (its role, and until when). The developers of every project that shares the App share one budget; a loop in a prompt that asks GitHub often uses it up. The template does not wait for CI: it ends as `ci`, and never polls GitHub in a loop.
- The agents' builds or tests fail for want of an environment variable (a private module's `GOPRIVATE`, a test switch): add it to cage.yaml's `env`, or `developer.env` / `reviewer.env` for one role, quoted and never a secret (cage.yaml is committed), then restart `cage up`. cage refuses names it sets or that would undo the sandbox; do not work around that.
- `cage up` will not start: run `cage project check` and fix what does not hold with the cage-ops-setup skill.
- The user wants to stop using cage for the repository: use the cage-ops-remove skill.
- Nothing starts or wakes, and `cage task list`'s stderr says `usage: cage holds every agent`: the Claude account's usage is past a limit ("What runs"). It ends by itself when the window resets, or within about 30 minutes of the user resetting it or the usage falling (dispatch probes it while holding); see "When to stop the jobs". Do not change the limits in cages.yaml to get past it without the user's yes.
- The queue runs dry with a planner: `cage task list` prints the planner's state on stderr. `wait` or `reached`: it waits for a change (goals.md, a task added or ended); `stopped after N failed runs`: its answers could not be written (see `logs/up.log` and `state/planner/`), and a change of goals.md starts it again. Without `goals.md`, it is not started.

## Reviewing in the user's place

Only when the project's `cage.yaml` has `operator: {approve: true}`: the user has left the review of the task PRs that wait for them to you. Without it, ask the user; never set it yourself without the user's yes: cage reads the `cage.yaml` in the working tree, so the setting holds only as the user's word you keep. Commit it, with the user's words, when you set it.
- Which PRs: task PRs (`cage/*`) whose `cage/gate` says the user has not approved the head, or that request the user's review. Not tagpr's release PR, nor the user's own, nor another tool's (renovate): `cage pr` refuses them. A PR that loosens a guard (see "Never") stays the user's unless the user has said that your reviews cover such PRs too; the user may narrow it further. Keep to what they said.
- Read the whole diff at the head, the PR's description, the reviewer's review and the gate's text, against the task and `goals.md`: tests not deleted or weakened, no secret, workflow permissions kept minimal, actions pinned.
- Write the review's text (what you read, and why it passes or what to change) to a file first, then run `cage pr approve [-R owner/name] PR HEAD FILE` in the project directory (`-R` when it has more than one repository), HEAD being the commit you read. A blocking point is `cage pr request-changes`, which wakes the developer. After a new push, read and review again.
- Tell the user each review in a line, and say so when one loosened a guard.

## Never

- Never loosen a guard without the user's explicit yes for that change (or for such changes, where your reviews in the user's place cover them): rulesets, `.github/ghmint/*.rego`, `policy/gate.rego`, the Apps in `cage.yaml`, the sandbox. cage cannot stop you; the user's approval is the only check.
- Never merge or bypass a ruleset for cage's PRs yourself. Never approve one, except with `cage pr` where the project lets you (above); never tagpr's release pull request: there the user's approval is the only check before a release.
- Never add a +1 reaction to a pull request's body: the gate takes the user's +1 as the user's approval and ignores the stops for that pull request, and you act with the user's identity. Ask the user to add it.
- Never put secrets in a task, nor in cage.yaml's `env`: the agents read it.
