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
- Flow: a task waits → dispatch starts a developer → PR → reviewer approves or asks for changes → gate passes `cage/gate` → GitHub auto-merges. Each round, dispatch decides whose turn each started task is (CI, the reviewer, the user, the merge, or the developer) and wakes the developer whenever it is the developer's, with one goal: make the PR ready for review, or ask a question. The gate passes only the head the developer ended as ready on.
- With a planner, dispatch starts it when fewer than 3 tasks are startable or started, and again only when goals.md changes, a task is added, or a task ends.
- A change to a key place (`.github/**`, and what the project's `policy/gate.rego` lists) also needs the user's approval. Only the user gives it.

## Where things are

- cages root: `cages.yaml` (issuer; `defaults` copied into new projects).
- Project directory `<cages root>/<project>/`: `cage.yaml`, `prompts/developer.md`, `prompts/reviewer.md`, `policy/gate.rego` (optional). Run cage commands here.
- Runtime data `~/.local/share/cage/projects/<project>/`: `state/` (task store, and `state/config/` that cage up writes; never edit it), `logs/` (`up.log`: everything cage up printed, the newest at the end; `access.jsonl`: the agents' requests through the proxy), `repos/` (base clone), `worktrees/` (one per task).

## Commands

- `cage project info`: the project's fixed facts as JSON. Use these values; never look them up or guess them.
- `cage project check [--json]`: each GitHub-side condition as holds, fails or undecided.
- `cage task add|list|show|cancel|move|depend|revise|retry`: the project's tasks. `retry` takes a task in `review_stuck` (or its review task) and starts the reviewer on the head again. Never touch the store's files.
- `cage up`: runs the project in the foreground until Ctrl-C.

## Task states

`waiting` (queued; starts when its dependencies are merged and a developer is free) · `running` · `pr_open` (waits for review, CI or the user) · `design_question` (the developer needs a decision: answer with `cage task revise NAME --body FILE`, which puts it back in the queue) · `review_stuck` (cage review gave up on the head: the reviewer ended without a review as often as it may; `cage task retry NAME` starts it again, and a new push does too) · `merged` · `closed` · `cancelled`.

## Why is it stuck?

- A task does not start: see `cage task show NAME` (dependencies, state); `developer.parallel: 0` in cage.yaml pauses dispatch; is `cage up` running?
- A PR does not merge: read the `cage/gate` check's text on the PR; it says what is missing (reviewer's approval, the user's approval, CI, a dependency, size).
- `cage up` will not start: run `cage project check` and fix what does not hold with the cage-ops-setup skill.
- The queue runs dry with a planner: `cage task list` prints the planner's state on stderr. `wait` or `reached`: it waits for a change (goals.md, a task added or ended); `stopped after N failed runs`: its answers could not be written (see `logs/up.log` and `state/planner/`), and a change of goals.md starts it again. Without `goals.md`, it is not started.

## Never

- Never loosen a guard without the user's explicit yes for that change: rulesets, `.github/ghmint/*.rego`, `policy/gate.rego`, the Apps in `cage.yaml`, the sandbox. cage cannot stop you; the user's approval is the only check.
- Never merge, approve, or bypass a ruleset for cage's PRs yourself.
- Never put secrets in a task.
