# Changelog

## [v0.23.1](https://github.com/yagihash/cage/compare/v0.23.0...v0.23.1) - 2027-01-01

### Bug Fixes
- fix(dispatch): stop a developer that only waits for its background by @yagihash in https://github.com/yagihash/cage/pull/466

## [v0.23.0](https://github.com/yagihash/cage/compare/v0.22.5...v0.23.0) - 2027-01-01

### Features
- feat: keep what the user decided (cage promise) by @yagihash in https://github.com/yagihash/cage/pull/461
- feat: tell the operator of a promise that nothing carries on by @yagihash in https://github.com/yagihash/cage/pull/464
### Dependencies
- chore(deps): update yagihash/actions action to v0.4.2 by @renovate[bot] in https://github.com/yagihash/cage/pull/465

## [v0.22.5](https://github.com/yagihash/cage/compare/v0.22.4...v0.22.5) - 2026-12-30

### Bug Fixes
- fix: read a task that moved while it was read again soon, without a warning by @yagihash in https://github.com/yagihash/cage/pull/460
### Dependencies
- fix(deps): update module github.com/charmbracelet/x/ansi to v0.12.2 by @renovate[bot] in https://github.com/yagihash/cage/pull/458

## [v0.22.4](https://github.com/yagihash/cage/compare/v0.22.3...v0.22.4) - 2026-12-29

### Bug Fixes
- fix: ask gh for its token again when GitHub refuses it by @yagihash in https://github.com/yagihash/cage/pull/456

## [v0.22.3](https://github.com/yagihash/cage/compare/v0.22.2...v0.22.3) - 2026-12-28

### Features
- feat: hold only the extra place's task when its model's limit is used up by @yagihash in https://github.com/yagihash/cage/pull/454

## [v0.22.2](https://github.com/yagihash/cage/compare/v0.22.1...v0.22.2) - 2026-12-28

### Features
- feat: name the model of the task in the extra place (cage task extra --model) by @yagihash in https://github.com/yagihash/cage/pull/453
### Bug Fixes
- fix(agent): resume a developer that went on after the pause and ended to wait by @yagihash in https://github.com/yagihash/cage/pull/451

## [v0.22.1](https://github.com/yagihash/cage/compare/v0.22.0...v0.22.1) - 2026-12-28

### Bug Fixes
- fix: do not start a task again while its developer is starting by @yagihash in https://github.com/yagihash/cage/pull/448
- fix: keep the gate's check on a pull request that merged during the round by @yagihash in https://github.com/yagihash/cage/pull/449

## [v0.22.0](https://github.com/yagihash/cage/compare/v0.21.1...v0.22.0) - 2026-12-27

### Features
- docs: set a goal that about 10 to 15 tasks reach by @yagihash in https://github.com/yagihash/cage/pull/445
- feat: tell the operator when a goal takes far more tasks than planned by @yagihash in https://github.com/yagihash/cage/pull/444
- feat: tell the operator when tagpr's release pull request merged by @yagihash in https://github.com/yagihash/cage/pull/447

## [v0.21.1](https://github.com/yagihash/cage/compare/v0.21.0...v0.21.1) - 2026-12-27

### Features
- feat: wake the gate and cage review by GitHub's events too by @yagihash in https://github.com/yagihash/cage/pull/442

## [v0.21.0](https://github.com/yagihash/cage/compare/v0.20.3...v0.21.0) - 2026-12-27

### Features
- feat: name the goals, and say which one each task is for (cage goal) by @yagihash in https://github.com/yagihash/cage/pull/433
- feat: tell the operator of a task that stays as it is for long (task_stalled) by @yagihash in https://github.com/yagihash/cage/pull/437
- feat: leave a note for a started task's developer (cage task note) by @yagihash in https://github.com/yagihash/cage/pull/435
- feat: tell the operator of what the planner asks (planner_ask) by @yagihash in https://github.com/yagihash/cage/pull/439
- feat: tell the operator of a goal with many tasks, or whose tasks grow (goal_tasks) by @yagihash in https://github.com/yagihash/cage/pull/440
- feat: tell the operator once, at a time or when a task has ended (cage remind) by @yagihash in https://github.com/yagihash/cage/pull/436
- feat: tell the operator of a task that waits and does not come to start by @yagihash in https://github.com/yagihash/cage/pull/441
### Bug Fixes
- fix: tell of the release pull request's wait once, not at every head by @yagihash in https://github.com/yagihash/cage/pull/434

## [v0.20.3](https://github.com/yagihash/cage/compare/v0.20.2...v0.20.3) - 2026-12-27

### Features
- feat: run one task beyond developer.parallel (cage task extra) by @yagihash in https://github.com/yagihash/cage/pull/432
### Dependencies
- chore(deps): update songmu/tagpr action to v1.22.1 by @renovate[bot] in https://github.com/yagihash/cage/pull/430

## [v0.20.2](https://github.com/yagihash/cage/compare/v0.20.1...v0.20.2) - 2026-12-25

### Features
- skills: say what one concern is by @yagihash in https://github.com/yagihash/cage/pull/427
- usage: count the compactions of the developers' sessions by @yagihash in https://github.com/yagihash/cage/pull/428

## [v0.20.1](https://github.com/yagihash/cage/compare/v0.20.0...v0.20.1) - 2026-12-24

### Features
- Keep the reviewer's prompt cache for 5 minutes, not an hour by @yagihash in https://github.com/yagihash/cage/pull/409
### Bug Fixes
- Count only CI and files of the pull request's present base and head by @yagihash in https://github.com/yagihash/cage/pull/407
- Post no verdict on a pull request whose base or head moved meanwhile by @yagihash in https://github.com/yagihash/cage/pull/406
- planner: do not follow a link in the place of its clone by @yagihash in https://github.com/yagihash/cage/pull/411
- gate: leave no pass on a pull request that was not decided by @yagihash in https://github.com/yagihash/cage/pull/412
- agent run: keep the worktree of a task whose start is refused by @yagihash in https://github.com/yagihash/cage/pull/413
- task end: a merge into another branch is not the end of the work by @yagihash in https://github.com/yagihash/cage/pull/414
- release: build without credentials, and check what is published by @yagihash in https://github.com/yagihash/cage/pull/415
- git checks: recognise every layout git accepts, and read alternates with care by @yagihash in https://github.com/yagihash/cage/pull/416
- agent: do not open Homebrew's var, nor /dev to the Read tool by @yagihash in https://github.com/yagihash/cage/pull/417
- review: do not let the developer change what the next review starts from by @yagihash in https://github.com/yagihash/cage/pull/418
- Count CI from before a change of the base again by @yagihash in https://github.com/yagihash/cage/pull/420
- Refuse requests that revoke or return a role's token by @yagihash in https://github.com/yagihash/cage/pull/423
- Rotate the proxy's access log by @yagihash in https://github.com/yagihash/cage/pull/424
- state, cli: keep adds during a move, and let reading commands only read by @yagihash in https://github.com/yagihash/cage/pull/419
- Check more of a project's settings, and give stop commands less by @yagihash in https://github.com/yagihash/cage/pull/421
- Wake the developer when CI never runs, and other dispatcher fixes by @yagihash in https://github.com/yagihash/cage/pull/422
- Read again only what changed after a merge of the base, and count CI of a reopened branch by @yagihash in https://github.com/yagihash/cage/pull/426
### Other changes
- Remove the progress report by @yagihash in https://github.com/yagihash/cage/pull/410

## [v0.20.0](https://github.com/yagihash/cage/compare/v0.19.18...v0.20.0) - 2026-12-24

### Bug Fixes
- Close three ways around the gate: option injection by a task's title, a forged ci-ok, and fork pull requests (changes defaults) by @yagihash in https://github.com/yagihash/cage/pull/397
- Make the reviewer's worktree anew for each review, and read .git only as small regular files by @yagihash in https://github.com/yagihash/cage/pull/399
- proxy: refuse addresses with a zone, relay the query unchanged, and keep token times on the wall clock by @yagihash in https://github.com/yagihash/cage/pull/401
- gate: take a pass back from a commit that is no longer the head, review all of a pull request whose merge base moved, and more key places (changes defaults) by @yagihash in https://github.com/yagihash/cage/pull/402
- dispatch: wake the developer for a new change request, tell its end again, bound the planner's answer (changes defaults) by @yagihash in https://github.com/yagihash/cage/pull/403
- Tighten cage's CI and release checks, and the auto-merge template and setup order by @yagihash in https://github.com/yagihash/cage/pull/398
- review: the reviewer agent's token only reads, and cage review posts its verdict (needs a new ghmint policy and the new reviewer prompt) by @yagihash in https://github.com/yagihash/cage/pull/404
- Do not count approvals from before a base change; keep the gate's passes in the store (state store form 20) by @yagihash in https://github.com/yagihash/cage/pull/405

## [v0.19.18](https://github.com/yagihash/cage/compare/v0.19.17...v0.19.18) - 2026-12-24

### Bug Fixes
- Let git push --force-with-lease through git-remote-cage by @yagihash in https://github.com/yagihash/cage/pull/396
### Dependencies
- fix(deps): update module charm.land/bubbletea/v2 to v2.4.1 by @renovate[bot] in https://github.com/yagihash/cage/pull/393
- fix(deps): update module github.com/open-policy-agent/opa to v1.23.3 by @renovate[bot] in https://github.com/yagihash/cage/pull/395

## [v0.19.17](https://github.com/yagihash/cage/compare/v0.19.16...v0.19.17) - 2026-12-23

### Features
- skills: say what to commit and how to fill in a template in the pr skill by @yagihash in https://github.com/yagihash/cage/pull/392
### Bug Fixes
- completion: offer the missing values, and only names a command takes by @yagihash in https://github.com/yagihash/cage/pull/389
### Dependencies
- fix(deps): update module github.com/charmbracelet/x/ansi to v0.12.1 by @renovate[bot] in https://github.com/yagihash/cage/pull/390

## [v0.19.16](https://github.com/yagihash/cage/compare/v0.19.15...v0.19.16) - 2026-12-22

### Features
- agent: choose each role's effort in cage.yaml by @yagihash in https://github.com/yagihash/cage/pull/387

## [v0.19.15](https://github.com/yagihash/cage/compare/v0.19.14...v0.19.15) - 2026-12-22

### Features
- planner: fixed-size input; read task bodies through its proxy by @yagihash in https://github.com/yagihash/cage/pull/384
### Bug Fixes
- skills: make the prompts agree with each other and with cage by @yagihash in https://github.com/yagihash/cage/pull/385

## [v0.19.14](https://github.com/yagihash/cage/compare/v0.19.13...v0.19.14) - 2026-12-22

### Features
- skills: one concern per pull request, no size target, no stacks by @yagihash in https://github.com/yagihash/cage/pull/382

## [v0.19.13](https://github.com/yagihash/cage/compare/v0.19.12...v0.19.13) - 2026-12-22

### Features
- skills: ask the user with AskUserQuestion, once by @yagihash in https://github.com/yagihash/cage/pull/380

## [v0.19.12](https://github.com/yagihash/cage/compare/v0.19.11...v0.19.12) - 2026-12-21

### Features
- Record each agent run's tokens and cost; add cage usage by @yagihash in https://github.com/yagihash/cage/pull/378

## [v0.19.11](https://github.com/yagihash/cage/compare/v0.19.10...v0.19.11) - 2026-12-21

### Features
- skills: tidy prompts, goals and memory in the 6-hour job by @yagihash in https://github.com/yagihash/cage/pull/374
- agent: compact sessions at compact_window, 150k by default by @yagihash in https://github.com/yagihash/cage/pull/375
- skills: size tasks so that a developer's session stays short by @yagihash in https://github.com/yagihash/cage/pull/376
- skills: developer waits on long local commands in one call, not with sleep by @yagihash in https://github.com/yagihash/cage/pull/377
### Dependencies
- chore(deps): update Go modules and tidy go.sum by @yagihash in https://github.com/yagihash/cage/pull/371
### Other changes
- ci: drop octocov by @yagihash in https://github.com/yagihash/cage/pull/373

## [v0.19.10](https://github.com/yagihash/cage/compare/v0.19.9...v0.19.10) - 2026-12-20

### Bug Fixes
- task: remove the files of cancelled tasks by @yagihash in https://github.com/yagihash/cage/pull/370
### Other changes
- Remove cicd-sensor/cicd-sensor-action by @yagihash in https://github.com/yagihash/cage/pull/368

## [v0.19.9](https://github.com/yagihash/cage/compare/v0.19.8...v0.19.9) - 2026-12-19

### Features
- config: read Go modules from a shared cache with go_mod_cache by @yagihash in https://github.com/yagihash/cage/pull/367
### Dependencies
- chore(deps): replace actions/attest-build-provenance action with actions/attest v4.2.2 by @renovate[bot] in https://github.com/yagihash/cage/pull/357
- chore(deps): update yagihash/actions action to v0.3.0 by @renovate[bot] in https://github.com/yagihash/cage/pull/359
- chore(deps): update actions/setup-go action to v7 by @renovate[bot] in https://github.com/yagihash/cage/pull/363
- chore(deps): update yagihash/actions action to v0.4.0 by @renovate[bot] in https://github.com/yagihash/cage/pull/366
### Other changes
- ci: replace actions/attest-build-provenance with actions/attest by @yagihash in https://github.com/yagihash/cage/pull/356
- ci: follow the rename of jactionlint to arbitre by @yagihash in https://github.com/yagihash/cage/pull/365

## [v0.19.8](https://github.com/yagihash/cage/compare/v0.19.7...v0.19.8) - 2026-12-16

### Features
- task: cancel a task in any state with cancel --force by @yagihash in https://github.com/yagihash/cage/pull/354

## [v0.19.7](https://github.com/yagihash/cage/compare/v0.19.6...v0.19.7) - 2026-12-14

### Features
- review: read a head again on the developer's rereview comment by @yagihash in https://github.com/yagihash/cage/pull/352

## [v0.19.6](https://github.com/yagihash/cage/compare/v0.19.5...v0.19.6) - 2026-12-14

### Features
- gate: need the user's approval of the release PR in the guards mode too by @yagihash in https://github.com/yagihash/cage/pull/348
### Other changes
- docs: bring the skills, README and design docs up to v0.19 by @yagihash in https://github.com/yagihash/cage/pull/349

## [v0.19.5](https://github.com/yagihash/cage/compare/v0.19.4...v0.19.5) - 2026-12-14

### Bug Fixes
- fix(dispatch): let CI that is queued or running wait up to 2 hours by @yagihash in https://github.com/yagihash/cage/pull/345
- fix(dispatch): read the CI check, App and workflow from the config by @yagihash in https://github.com/yagihash/cage/pull/347

## [v0.19.4](https://github.com/yagihash/cage/compare/v0.19.3...v0.19.4) - 2026-12-13

### Bug Fixes
- fix(dispatch): read a question left in the report by @yagihash in https://github.com/yagihash/cage/pull/343

## [v0.19.3](https://github.com/yagihash/cage/compare/v0.19.2...v0.19.3) - 2026-12-13

### Features
- feat(notice): user_review notices when a PR waits for the user by @yagihash in https://github.com/yagihash/cage/pull/341

## [v0.19.2](https://github.com/yagihash/cage/compare/v0.19.1...v0.19.2) - 2026-12-13

### Features
- feat(notices): add --next and --after for a background wake-up by @yagihash in https://github.com/yagihash/cage/pull/339

## [v0.19.1](https://github.com/yagihash/cage/compare/v0.19.0...v0.19.1) - 2026-12-13

### Bug Fixes
- docs(skills): cage-ops-remove says a settings tool may leave an environment by @yagihash in https://github.com/yagihash/cage/pull/338
### Other changes
- chore: stop managing yagihash/cage with cage by @yagihash in https://github.com/yagihash/cage/pull/336

## [v0.19.0](https://github.com/yagihash/cage/compare/v0.18.10...v0.19.0) - 2026-12-13

### Features
- feat(gate): add gate.user_review: guards by @yagihash in https://github.com/yagihash/cage/pull/320
- feat: tell the operator at once of design questions and other notices by @yagihash in https://github.com/yagihash/cage/pull/321
- feat(dispatch): timers, and the automatic retry of a review_stuck task by @yagihash in https://github.com/yagihash/cage/pull/322
- feat(dispatch): probe the Claude usage while the agents are held by @yagihash in https://github.com/yagihash/cage/pull/324
- feat(dispatch): let a developer end by waiting until a time by @yagihash in https://github.com/yagihash/cage/pull/326
- feat(dispatch): wake rounds from gh event subscriptions by @yagihash in https://github.com/yagihash/cage/pull/332
- feat(github): publish an issue that cage keeps up to date by @yagihash in https://github.com/yagihash/cage/pull/323
- feat(dispatch): render the progress report as Markdown by @yagihash in https://github.com/yagihash/cage/pull/329
- feat(dispatch): make the progress report on a timer and write it as an issue by @yagihash in https://github.com/yagihash/cage/pull/330
- feat: write the progress report to a pinned issue (cage.yaml report) by @yagihash in https://github.com/yagihash/cage/pull/327
- Add the cage-ops-remove skill by @yagihash in https://github.com/yagihash/cage/pull/334
- feat(skills): setup writes from templates; remove handles a repository with no project by @yagihash in https://github.com/yagihash/cage/pull/335
### Bug Fixes
- fix(agent): turn off Claude Code's auto memory for every agent by @yagihash in https://github.com/yagihash/cage/pull/317
- fix(dispatch): later timers are not held back by one that stayed due; warn on an events change by @yagihash in https://github.com/yagihash/cage/pull/333
### Other changes
- chore: stop keeping ADRs and remove them with every reference by @yagihash in https://github.com/yagihash/cage/pull/318

## [v0.18.10](https://github.com/yagihash/cage/compare/v0.18.9...v0.18.10) - 2026-12-12

### Bug Fixes
- fix(quota): take the usage report claude wrote last, so a reset window lifts the hold by @yagihash in https://github.com/yagihash/cage/pull/316
### Other changes
- ci: list uncategorized changes under Other changes by @yagihash in https://github.com/yagihash/cage/pull/314

## [v0.18.9](https://github.com/yagihash/cage/compare/v0.18.8...v0.18.9) - 2026-12-11

### Bug Fixes
- fix(agent): resume a developer that went on after the pause and asked only that cage stopped by @yagihash in https://github.com/yagihash/cage/pull/312

## [v0.18.8](https://github.com/yagihash/cage/compare/v0.18.7...v0.18.8) - 2026-12-11

### Features
- feat(quota): decide when to hold the agents for the Claude account's usage by @yagihash in https://github.com/yagihash/cage/pull/306
- feat(quota): read the usage windows from the developers' streams by @yagihash in https://github.com/yagihash/cage/pull/307
- feat(dispatch): hold the developers and the planner past the usage limits by @yagihash in https://github.com/yagihash/cage/pull/308
- feat(review): hold the reviewer too, and say the hold in cage task list by @yagihash in https://github.com/yagihash/cage/pull/309

## [v0.18.7](https://github.com/yagihash/cage/compare/v0.18.6...v0.18.7) - 2026-12-11

### Features
- feat(skills): stop the operator's recurring jobs when no next task is left by @yagihash in https://github.com/yagihash/cage/pull/304

## [v0.18.6](https://github.com/yagihash/cage/compare/v0.18.5...v0.18.6) - 2026-12-09

### Features
- feat(agent): run the agents under a QoS clamp, utility by default by @yagihash in https://github.com/yagihash/cage/pull/301
### Bug Fixes
- fix(prompts): name every place the gate holds, drop ADR numbers from agent text by @yagihash in https://github.com/yagihash/cage/pull/303

## [v0.18.5](https://github.com/yagihash/cage/compare/v0.18.4...v0.18.5) - 2026-12-09

### Features
- feat(gate): tell tagpr's release pull request by its branch alone by @yagihash in https://github.com/yagihash/cage/pull/297
- feat(cli): cage pr approve / request-changes, the operator's review in the user's place by @yagihash in https://github.com/yagihash/cage/pull/298
- feat(skills): development rules in the agents' prompt templates by @yagihash in https://github.com/yagihash/cage/pull/300

## [v0.18.4](https://github.com/yagihash/cage/compare/v0.18.3...v0.18.4) - 2026-12-09

### Features
- feat(gate): tagpr's release pull request needs the user's approval by @yagihash in https://github.com/yagihash/cage/pull/293

## [v0.18.3](https://github.com/yagihash/cage/compare/v0.18.2...v0.18.3) - 2026-12-09

### Features
- feat(gate): pass tagpr's release pull request without a review by @yagihash in https://github.com/yagihash/cage/pull/289
- docs(skills): move tagpr to a ghmint token in setup, and ship auto-merge's jactionlint baseline by @yagihash in https://github.com/yagihash/cage/pull/290

## [v0.18.2](https://github.com/yagihash/cage/compare/v0.18.1...v0.18.2) - 2026-12-08

### Bug Fixes
- fix(remotehelper): send text files in the tree's request, and wait out rate limits by @yagihash in https://github.com/yagihash/cage/pull/287

## [v0.18.1](https://github.com/yagihash/cage/compare/v0.18.0...v0.18.1) - 2026-12-08

### Features
- docs(skills): tell the operator where an environment variable for the agents goes by @yagihash in https://github.com/yagihash/cage/pull/284

## [v0.18.0](https://github.com/yagihash/cage/compare/v0.17.0...v0.18.0) - 2026-12-08

### Features
- feat(config): pass environment variables to the agents from cage.yaml's env by @yagihash in https://github.com/yagihash/cage/pull/282

## [v0.17.0](https://github.com/yagihash/cage/compare/v0.16.1...v0.17.0) - 2026-12-07

### Features
- feat(agent): give the developer and the reviewer the repository's CLAUDE.md and .claude/rules by @yagihash in https://github.com/yagihash/cage/pull/281
### Bug Fixes
- fix(workflow): never turn auto-merge on for tagpr's release pull request by @yagihash in https://github.com/yagihash/cage/pull/279

## [v0.16.1](https://github.com/yagihash/cage/compare/v0.16.0...v0.16.1) - 2026-12-06

### Features
- feat: show which tasks wait for CI in cage watch and cage task show by @yagihash in https://github.com/yagihash/cage/pull/277

## [v0.16.0](https://github.com/yagihash/cage/compare/v0.15.0...v0.16.0) - 2026-12-06

### Features
- feat(state): keep the heads a developer waits for CI on, and wakes that are not counted by @yagihash in https://github.com/yagihash/cage/pull/273
- feat(dispatch): wait for CI on the heads a developer ended to wait on, and wake it on the result by @yagihash in https://github.com/yagihash/cage/pull/274
- feat(agent): the developer ends as ci after a push, and does not wait for CI by @yagihash in https://github.com/yagihash/cage/pull/275
### Bug Fixes
- fix: spare the developers' GitHub budget, say when it is used up, and keep stacks open by @yagihash in https://github.com/yagihash/cage/pull/270

## [v0.15.0](https://github.com/yagihash/cage/compare/v0.14.0...v0.15.0) - 2026-12-06

### Features
- feat(dispatch): do not count a run cage stopped, nor hold its resume to the same head by @yagihash in https://github.com/yagihash/cage/pull/266
- feat(up): pause the developers at the end of their current tool at the first stop by @yagihash in https://github.com/yagihash/cage/pull/267
- feat(tui): group the tasks by what they wait for, and say their states in words by @yagihash in https://github.com/yagihash/cage/pull/269

## [v0.14.0](https://github.com/yagihash/cage/compare/v0.13.1...v0.14.0) - 2026-12-05

### Features
- feat(tui): show the pull requests in a pane at the top of the right column by @yagihash in https://github.com/yagihash/cage/pull/259

## [v0.13.1](https://github.com/yagihash/cage/compare/v0.13.0...v0.13.1) - 2026-12-05

### Bug Fixes
- fix(tui): keep the pull requests in the order they were written by @yagihash in https://github.com/yagihash/cage/pull/257

## [v0.13.0](https://github.com/yagihash/cage/compare/v0.12.0...v0.13.0) - 2026-12-05

### Features
- feat(tui): list the open pull requests of the tasks, as links by @yagihash in https://github.com/yagihash/cage/pull/255

## [v0.12.0](https://github.com/yagihash/cage/compare/v0.11.0...v0.12.0) - 2026-12-05

### Features
- feat(agent): give agents skills as a plugin, with cage's pr skill for the developer by @yagihash in https://github.com/yagihash/cage/pull/253

## [v0.11.0](https://github.com/yagihash/cage/compare/v0.10.1...v0.11.0) - 2026-12-05

### Features
- feat(review): ask the user for a review again after the reviewer approves by @yagihash in https://github.com/yagihash/cage/pull/251
### Bug Fixes
- fix(up): read the cages repository's origin from a linked worktree by @yagihash in https://github.com/yagihash/cage/pull/249
- fix(skills): the reviewer asks the user for a review only after it approves by @yagihash in https://github.com/yagihash/cage/pull/252

## [v0.10.1](https://github.com/yagihash/cage/compare/v0.10.0...v0.10.1) - 2026-12-05

### Bug Fixes
- fix(tui): line up the task list's names and states in columns by @yagihash in https://github.com/yagihash/cage/pull/247

## [v0.10.0](https://github.com/yagihash/cage/compare/v0.9.2...v0.10.0) - 2026-12-05

### Features
- feat(dispatch): run developers with stream-json and keep the stream by @yagihash in https://github.com/yagihash/cage/pull/237
- feat(tui): read up.log for the screen: parts, the latest run and its pid by @yagihash in https://github.com/yagihash/cage/pull/238
- feat(tui): read the tasks and a developer's latest events for the screen by @yagihash in https://github.com/yagihash/cage/pull/239
- feat(tui): the screen, and cage watch to show it beside a running cage up by @yagihash in https://github.com/yagihash/cage/pull/241
- feat(tui): cage up shows the screen on a terminal; Ctrl-C stops it as before by @yagihash in https://github.com/yagihash/cage/pull/242
### Bug Fixes
- fix(gate): pass with a new check run, not by completing the waiting one by @yagihash in https://github.com/yagihash/cage/pull/232
- fix(adrnumber): rewrite links to drafts from any directory by @yagihash in https://github.com/yagihash/cage/pull/235

## [v0.9.2](https://github.com/yagihash/cage/compare/v0.9.1...v0.9.2) - 2026-12-04

### Bug Fixes
- fix(auto-merge): turn it on only for pull requests into the default branch by @yagihash in https://github.com/yagihash/cage/pull/225

## [v0.9.1](https://github.com/yagihash/cage/compare/v0.9.0...v0.9.1) - 2026-12-04

### Bug Fixes
- fix(git): read only git's stdout and keep git's maintenance off the clones by @yagihash in https://github.com/yagihash/cage/pull/223

## [v0.9.0](https://github.com/yagihash/cage/compare/v0.8.0...v0.9.0) - 2026-12-04

### Features
- feat(state): keep a task's ready heads per pull request by @yagihash in https://github.com/yagihash/cage/pull/215
- feat(agent): tell a task's branch by one rule, stacked or not by @yagihash in https://github.com/yagihash/cage/pull/217
- feat(github): read a task's branches and open pull requests by @yagihash in https://github.com/yagihash/cage/pull/218
- feat(dispatch): decide a task's turn over its stack of pull requests by @yagihash in https://github.com/yagihash/cage/pull/219
- feat(dispatch): end a task by its stack's pull requests by @yagihash in https://github.com/yagihash/cage/pull/220
- feat: make new tasks on cage/<name>/1 and tell developers how to stack by @yagihash in https://github.com/yagihash/cage/pull/221

## [v0.8.0](https://github.com/yagihash/cage/compare/v0.7.0...v0.8.0) - 2026-12-03

### Features
- feat(agent): scan agents' commits for secrets with gitleaks by @yagihash in https://github.com/yagihash/cage/pull/210

## [v0.7.0](https://github.com/yagihash/cage/compare/v0.6.0...v0.7.0) - 2026-12-03

### Features
- feat(agent): choose task names' words at random, from larger lists by @yagihash in https://github.com/yagihash/cage/pull/209
### Bug Fixes
- fix(agent): remove trees with read-only directories by @yagihash in https://github.com/yagihash/cage/pull/207

## [v0.6.0](https://github.com/yagihash/cage/compare/v0.5.0...v0.6.0) - 2026-12-02

## [v0.5.0](https://github.com/yagihash/cage/compare/v0.4.0...v0.5.0) - 2026-12-01

### Features
- feat(ghmint): give the developer's example policy workflows: write by @yagihash in https://github.com/yagihash/cage/pull/175
- feat(config): the planner's cage.yaml section, proxy role and policy check by @yagihash in https://github.com/yagihash/cage/pull/176
- feat(task): write a planner's answer in one transaction by @yagihash in https://github.com/yagihash/cage/pull/177
- feat(cli): run the planner on a fresh clone of main and read its answer by @yagihash in https://github.com/yagihash/cage/pull/179
- feat(task): keep the planner's state in the task store and show it in cage task list by @yagihash in https://github.com/yagihash/cage/pull/180
- feat(dispatch): start the planner when few tasks are under way by @yagihash in https://github.com/yagihash/cage/pull/181

## [v0.4.0](https://github.com/yagihash/cage/compare/v0.3.0...v0.4.0) - 2026-12-01

### Features
- feat(up): keep a log of everything cage up prints, in logs/up.log by @yagihash in https://github.com/yagihash/cage/pull/156
- feat(up): log everything cage up shows through cage's logger by @yagihash in https://github.com/yagihash/cage/pull/157
- feat(dispatch): count wakes per task, and count wakes that did not start by @yagihash in https://github.com/yagihash/cage/pull/162
- feat(dispatch): check how a developer's run ended by @yagihash in https://github.com/yagihash/cage/pull/163
- feat(dispatch): read a started task's pull request once a round, as a snapshot by @yagihash in https://github.com/yagihash/cage/pull/164
- feat(dispatch): decide whose turn a started task is, and write the one goal by @yagihash in https://github.com/yagihash/cage/pull/165
- feat(dispatch): wake the developer by whose turn the task is, not by reasons by @yagihash in https://github.com/yagihash/cage/pull/167
- feat(gate): pass a cage task's pull request only on the head its developer ended as ready on by @yagihash in https://github.com/yagihash/cage/pull/168
- feat(review): keep the head cage review gave up on in the task store by @yagihash in https://github.com/yagihash/cage/pull/169
- feat(task): a task whose head cage review gave up on is review_stuck by @yagihash in https://github.com/yagihash/cage/pull/170
- feat(config): allow_read in cage.yaml; mise's jactionlint readable and on PATH by @yagihash in https://github.com/yagihash/cage/pull/172

## [v0.3.0](https://github.com/yagihash/cage/compare/v0.2.0...v0.3.0) - 2026-11-30

### Features
- feat(cli): cage up runs the proxy, the gate, review and dispatch in one process by @yagihash in https://github.com/yagihash/cage/pull/145
- feat: cage project info and check, and cage up starts only when the GitHub side holds by @yagihash in https://github.com/yagihash/cage/pull/147
- feat(cli): cage task works on the project's tasks in a project directory by @yagihash in https://github.com/yagihash/cage/pull/148
- feat: cage skill check, the cage-ops-usage skill, and a README by @yagihash in https://github.com/yagihash/cage/pull/149
- feat(cli): cage completion for bash, zsh and fish by @yagihash in https://github.com/yagihash/cage/pull/150
- feat(cli): cage jwks export reads the issuer from cages.yaml by @yagihash in https://github.com/yagihash/cage/pull/152
- feat(project): check that each App ID in cage.yaml is the App's by @yagihash in https://github.com/yagihash/cage/pull/154
- feat(skills): cage-ops-init and cage-ops-setup, and a README around them by @yagihash in https://github.com/yagihash/cage/pull/155

## [v0.2.0](https://github.com/yagihash/cage/compare/v0.1.17...v0.2.0) - 2026-11-30

### Features
- feat(config): write the parts' configuration from cages.yaml and cage.yaml by @yagihash in https://github.com/yagihash/cage/pull/143
- feat: name the user and the Apps in cage.yaml, with no defaults in the parts by @yagihash in https://github.com/yagihash/cage/pull/144

## [v0.1.17](https://github.com/yagihash/cage/compare/v0.1.16...v0.1.17) - 2026-11-30

## [v0.1.16](https://github.com/yagihash/cage/compare/v0.1.15...v0.1.16) - 2026-11-30

### Bug Fixes
- fix(dispatch): count wakes until a reason is mended, from a code review by @yagihash-cage-developer[bot] in https://github.com/yagihash/cage/pull/134
- fix(dispatch): resume and fall back only when the session is gone, from a code review by @yagihash-cage-developer[bot] in https://github.com/yagihash/cage/pull/132

## [v0.1.15](https://github.com/yagihash/cage/compare/v0.1.14...v0.1.15) - 2026-11-29

## [v0.1.14](https://github.com/yagihash/cage/compare/v0.1.13...v0.1.14) - 2026-11-29

### Features
- feat(tools): add adrnumber, which numbers draft ADRs at release by @yagihash-cage-developer[bot] in https://github.com/yagihash/cage/pull/112
- feat(regomark): make the random part of a draft ID 8 hex digits by @yagihash-cage-developer[bot] in https://github.com/yagihash/cage/pull/115
- feat(task): keep review tasks apart from developer tasks by @yagihash-cage-developer[bot] in https://github.com/yagihash/cage/pull/104
- feat(dispatch): keep task states in step with GitHub each round by @yagihash-cage-developer[bot] in https://github.com/yagihash/cage/pull/124
- feat(dispatch): wake the developer for the user's change requests by @yagihash-cage-developer[bot] in https://github.com/yagihash/cage/pull/125
- feat(dispatch): wake a developer once per head commit, and log every wake by @yagihash-cage-developer[bot] in https://github.com/yagihash/cage/pull/126
- feat(adr): keep the draft ID of a numbered ADR by @yagihash-cage-developer[bot] in https://github.com/yagihash/cage/pull/122
- feat(task): answer a design question by revising the task by @yagihash-cage-developer[bot] in https://github.com/yagihash/cage/pull/128
### Bug Fixes
- fix(agent): tell whether a developer runs without refusing a starting agent by @yagihash-cage-developer[bot] in https://github.com/yagihash/cage/pull/127
- fix(tools): adrnumber accepts 8-digit draft IDs by @yagihash-cage-developer[bot] in https://github.com/yagihash/cage/pull/131

## [v0.1.13](https://github.com/yagihash/cage/compare/v0.1.12...v0.1.13) - 2026-11-29

### Features
- feat(dispatch): wake the developer for real by @yagihash-cage-developer[bot] in https://github.com/yagihash/cage/pull/116

## [v0.1.12](https://github.com/yagihash/cage/compare/v0.1.11...v0.1.12) - 2026-11-29

### Features
- feat(gate): let a pull request that adds an ADR merge without the user, and say which file needs the user by @yagihash-cage-developer[bot] in https://github.com/yagihash/cage/pull/107

## [v0.1.11](https://github.com/yagihash/cage/compare/v0.1.10...v0.1.11) - 2026-11-29

### Features
- refactor(github): move the CI and timeline reads out of internal/gate, and forbid the gate importing internal/github by @yagihash-cage-developer[bot] in https://github.com/yagihash/cage/pull/109
- feat(regomark): accept draft ADRs with a provisional ID by @yagihash-cage-developer[bot] in https://github.com/yagihash/cage/pull/113
### Bug Fixes
- fix(task): -- ends the flags of cage task by @yagihash-cage-developer[bot] in https://github.com/yagihash/cage/pull/110

## [v0.1.10](https://github.com/yagihash/cage/compare/v0.1.9...v0.1.10) - 2026-11-29

### Features
- feat(dispatch): add the changes-requested reason by @yagihash-cage-developer[bot] in https://github.com/yagihash/cage/pull/102
- feat(gate): stop a pull request whose code changes too many lines by @yagihash-cage-developer[bot] in https://github.com/yagihash/cage/pull/105
- feat(dispatch): start a developer on a waiting task, and keep its session by @yagihash-cage-developer[bot] in https://github.com/yagihash/cage/pull/106
### Bug Fixes
- fix(dispatch): fix the conflict and ci-failed reasons, from the review of #97 and #98 by @yagihash-cage-developer[bot] in https://github.com/yagihash/cage/pull/103

## [v0.1.9](https://github.com/yagihash/cage/compare/v0.1.8...v0.1.9) - 2026-11-29

### Features
- feat(dispatch): wake the developer when CI failed on the task's pull request by @yagihash-cage-developer[bot] in https://github.com/yagihash/cage/pull/98
- feat(dispatch): add the conflict reason by @yagihash-cage-developer[bot] in https://github.com/yagihash/cage/pull/97
- feat(task): give the task store one order and dependencies, with ADR-039 by @yagihash-cage-developer[bot] in https://github.com/yagihash/cage/pull/95

## [v0.1.8](https://github.com/yagihash/cage/compare/v0.1.7...v0.1.8) - 2026-11-29

### Features
- feat(task): add the task store, cage task, and store-given task names by @yagihash-cage-developer[bot] in https://github.com/yagihash/cage/pull/90
- feat(dispatch): add the dispatcher's frame, cage dispatch, and ADR-037 by @yagihash-cage-developer[bot] in https://github.com/yagihash/cage/pull/93
- feat(review): run several reviewers at once, each pull request in its own worktree by @yagihash-cage-developer[bot] in https://github.com/yagihash/cage/pull/91

## [v0.1.7](https://github.com/yagihash/cage/compare/v0.1.6...v0.1.7) - 2026-11-29

### Features
- feat(agent): give each task a name, a worktree and its own files by @yagihash-cage-developer[bot] in https://github.com/yagihash/cage/pull/82
- feat(review): keep the reviewer's follow-ups from its report, and do not review closed pull requests by @yagihash-cage-developer[bot] in https://github.com/yagihash/cage/pull/88
### Bug Fixes
- fix(agent): a base clone may keep its objects, as ADR-028 asks by @yagihash in https://github.com/yagihash/cage/pull/86
- fix(gate): a dismissed approval is no change request, and follow-ups from #76 and #82 by @yagihash-cage-developer[bot] in https://github.com/yagihash/cage/pull/87
- fix(archtest): skip dot directories, and restore runReview's doc comment by @yagihash-cage-developer[bot] in https://github.com/yagihash/cage/pull/89

## [v0.1.6](https://github.com/yagihash/cage/compare/v0.1.5...v0.1.6) - 2026-11-29

### Features
- test(testenv): skip the tests that open ports where the sandbox refuses them by @yagihash-cage-developer[bot] in https://github.com/yagihash/cage/pull/70
- ci: tests that open ports must run in CI (CAGE_REQUIRE_PORTS=1) by @yagihash in https://github.com/yagihash/cage/pull/69
- ci: lint and test in one macOS job, with a 10-minute timeout by @yagihash in https://github.com/yagihash/cage/pull/78
- feat(agent): stop the processes the agent leaves when it ends by @yagihash-cage-developer[bot] in https://github.com/yagihash/cage/pull/76
### Bug Fixes
- fix(review): clean up the follow-ups that #63's reviews left for later by @yagihash-cage-developer[bot] in https://github.com/yagihash/cage/pull/64
- fix(agent): stop git printing "not a git repository" after a fetch by @yagihash-cage-developer[bot] in https://github.com/yagihash/cage/pull/67
- fix(review): retry a failed hand-over, and stop follow-ups at the rate limit by @yagihash-cage-developer[bot] in https://github.com/yagihash/cage/pull/72
- fix(review): small nits in testenv and the hand-over retry from the reviews by @yagihash-cage-developer[bot] in https://github.com/yagihash/cage/pull/74

## [v0.1.5](https://github.com/yagihash/cage/compare/v0.1.4...v0.1.5) - 2026-11-29

### Features
- feat(review): review against what makes main worse, and hand a looping review to the user by @yagihash in https://github.com/yagihash/cage/pull/63
### Bug Fixes
- fix(agent): let git write .git, and check that the worktree stays a plain clone by @yagihash in https://github.com/yagihash/cage/pull/60

## [v0.1.4](https://github.com/yagihash/cage/compare/v0.1.3...v0.1.4) - 2026-11-28

### Features
- feat(review): start the reviewer agent on pull requests that wait for it by @yagihash in https://github.com/yagihash/cage/pull/58

## [v0.1.3](https://github.com/yagihash/cage/compare/v0.1.2...v0.1.3) - 2026-11-28

### Features
- feat(agent): bound the agent's tools with dontAsk, and give staticcheck a cache by @yagihash in https://github.com/yagihash/cage/pull/51
- feat(gate): decide whether a pull request may be merged by @yagihash in https://github.com/yagihash/cage/pull/54
- feat(gate): watch pull requests and report the cage/gate check by @yagihash in https://github.com/yagihash/cage/pull/55
- feat(ci): turn on auto-merge for every ready pull request by @yagihash in https://github.com/yagihash/cage/pull/56
- ci: check only the licenses on Go changes, build the release on the release PR by @yagihash in https://github.com/yagihash/cage/pull/57
### Bug Fixes
- fix(cli): show each command's summary and flags in its --help by @yagihash-cage-developer[bot] in https://github.com/yagihash/cage/pull/50

## [v0.1.2](https://github.com/yagihash/cage/compare/v0.1.1...v0.1.2) - 2026-11-28

## [v0.1.1](https://github.com/yagihash/cage/compare/v0.1.0...v0.1.1) - 2026-11-28

## [v0.1.0](https://github.com/yagihash/cage/commits/v0.1.0) - 2026-11-28
