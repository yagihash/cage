# cage

cage is a harness that lets AI coding agents develop software on your Mac. Each agent runs in a sandbox, as a GitHub App of its own, separate from you.

- **developer**: implements a task and opens a pull request.
- **reviewer**: reviews pull requests. Its agent, in the sandbox, has a token that only reads; it says what its review is, and `cage review`, outside the sandbox, posts it on the commit the agent read.
- **gate**: decides whether a pull request may be merged, and reports the `cage/gate` check. It is not an LLM.
- **planner** (optional): reads the project's goals and stacks the next tasks, and reorders the waiting ones. It only reads GitHub.

GitHub's auto-merge merges only the pull requests that pass `cage/gate`. The AI that wrote a change never merges it itself, and you review the AI's pull requests as a reviewer, not as their author.

Where a pull request needs your approval, you can approve it on GitHub, or add a +1 reaction to its description. The +1 counts for the head you saw, until a new commit is pushed; if the check says your +1 does not count (you added it before the gate saw the head, or a commit came after it), remove it and add it again. An approval or a +1 given before the pull request's base branch was changed does not count either, yours or the reviewer's: it was of what the pull request would have merged into its earlier base, so the reviewer reviews the head again in full, and you approve again. It also works on your own pull requests, which you cannot approve on GitHub, and it lets that one pull request through while a stop holds the rest. The reviewer's approval and CI are still required, except that tagpr's release pull request (below) needs no reviewer's approval.

tagpr's release pull request, a pull request from a `tagpr-from-*` branch of the repository (whoever opened it), is not reviewed by the reviewer. The gate passes it on CI and your approval of its head on GitHub, whatever it changes; a +1 does not stand for that approval there, so one you open yourself cannot pass. Before you approve it, check that tagpr opened it. You still merge it yourself.

The design is in [docs/design.md](docs/design.md) (in Japanese).

## Requirements

- macOS on Apple Silicon (the key lives in the Secure Enclave), and [Homebrew](https://brew.sh/)
- [gh](https://cli.github.com/), logged in as you (used for setup and checks)
- [Claude Code](https://docs.anthropic.com/en/docs/claude-code)
- [gitleaks](https://github.com/gitleaks/gitleaks) 8.19 or later (`brew install gitleaks`, in `/opt/homebrew/bin` or a directory of the agent's `path`): the agents' pre-commit hook scans what they commit for secrets, and refuses every commit when gitleaks is missing.
- [ghmint](https://github.com/yagihash/ghmint): exchanges ID tokens for GitHub App tokens. Run one that can mint tokens for cage's three Apps, and, for the planner, for its default App (installed on the target repository too).
- Three GitHub Apps (developer, reviewer, gate), installed on the target repository. Note each App's slug and ID (shown on the App's settings page).
- A cages repository: a git repository that holds cage's configuration and publishes the JWKS on GitHub Pages.

## Getting started

cage is set up and run by an *operator*: Claude Code working in your cages repository with your own identity, guided by cage's operator skills. The skills ask you for what only you can decide (your Apps, ports, models), fill in the rest from `cage project info`, and open pull requests for the GitHub side; cage checks the result. The operator commits to the cages repository, starts `cage up`, and keeps the project's goals with you, without asking each time.

### 1. Install cage and create the machine's key

```sh
brew install yagihash/tap/cage
cage key create     # create a key in the Secure Enclave (once per machine)
```

### 2. Install the operator skills in the cages repository

```sh
mkdir cages && cd cages && git init   # or clone your existing cages repository
gh skill install yagihash/cage --all --agent claude-code --pin "v$(cage version | cut -d' ' -f2)"
```

The skills are released with cage's tags; `--pin` installs the ones that go with your cage. Each skill checks this itself first (`cage skill check`).

| Skill | What it does |
|---|---|
| `cage-ops-init` | Once per cages repository: works out the issuer (the GitHub Pages URL), writes `cages.yaml` with the defaults new projects copy (your login and the three Apps), and exports the JWKS to `.pages/`. |
| `cage-ops-setup` | Per project: writes `<project>/cage.yaml` and the agents' prompts, then brings the target repository's GitHub side to where `cage project check` holds: ghmint policies, CI and auto-merge by pull request on the target repository, and repository settings and rulesets by pull request on the repository you manage them in. Then it starts `cage up` and the operator's recurring jobs. Also used to fix a project whose `cage up` refuses to start. |
| `cage-ops-usage` | How cage works, what the operator does without asking and what it must never do, how it listens for cage's notices (`cage notices --next`) and acts on each, and its recurring jobs: turning the reviewers' follow-ups into tasks, and watching the progress toward the goals (the check on the planner). Also for working out why a task or a pull request is stuck. |
| `cage-ops-remove` | To stop managing a repository with cage: stops the project's `cage up`, settles its tasks and open pull requests with you, then opens the pull requests that undo the setup: the settings repository (no required `cage/gate`, cage's rulesets and bypass), the target repository (cage's ghmint policies, auto-merge, tagpr's token) and the cages repository (`<project>/`). It ends with the list of what only you can do (the Apps' installations, event subscriptions, runtime data). Any agent that can reach the target repository may use it. |

### 3. Set up with Claude Code

Start Claude Code at the root of the cages repository, and ask it in your own words:

1. "Initialize this cages repository for cage." (`cage-ops-init`) Publish `.pages/` on GitHub Pages when it asks you to.
2. "Add a cage project named `practice` for `<owner>/<repo>`." (`cage-ops-setup`) Review and merge the pull requests it opens.

It is done when `cage project check` reads `holds` on every line, in the project directory (a line that reads `warning` keeps nothing from starting; settle it with the user first).

### 4. Add tasks and run

In the project directory (the operator adds tasks and starts `cage up` for you, too):

```sh
cage task add "Write the README" --body task.md   # queue a task; see --help for order and dependencies
cage up                                            # runs in the foreground, showing the screen on a terminal; Ctrl-C stops it
cage goal add G1                                   # optional: name a goal, so that cage counts the tasks of each
cage goal show G1                                  # how its tasks stand, and what the operator decided when they were many
cage promise add TEXT --kind later --goal G2       # keeps what you decided (a policy, or work put off), so that no goal ends with it forgotten; list, show, move, link and close
cage watch                                         # in another terminal: the tasks, what the developers do, and the parts; q quits
cage notices --follow                              # prints each design question, stuck review, planner stop, ask of the planner or "goals reached", promise that no goal or task carries on, and PR that waits for your review, as cage raises it
cage remind add TEXT --when-ended TASK             # has cage tell TEXT, once, in cage notices when the task has ended; --at TIME (a date, a time, 3h, 2d) at a time; list and drop
cage notices --next [--after CURSOR]               # waits for the next one, prints it with a cursor for the next call, and exits
cage usage [--since 24h]                           # the tokens, the cost (USD) and the compactions of the agents' runs, summed by role and by task
```

Ctrl-C (or SIGINT, SIGTERM) pauses the developers that run at the end of their current tool, and stops `cage up` once they have paused; it logs which it waits for. A developer that has ended its turn and only waits for a command it runs in the background is stopped at once, as no tool of its would end the wait; that command ends with it, and the developer is woken at the next start and told so. A second Ctrl-C (or a SIGHUP, when the terminal goes away) stops them now. Either way their tasks stay running, and their sessions are resumed at the next `cage up`; a run cage stopped is not counted against the task. The proxy stops last, so that the developers it waits for keep their network.

`cage up` starts only when every line of `cage project check` reads `holds` or `warning`. What it logs goes to `~/.local/share/cage/projects/<project>/logs/up.log` (rotated at 10 MB, five old files kept). On a terminal it shows the screen instead of the log lines, and an error that ends it names that log; elsewhere (in the background, or with the output redirected) it prints the lines as well. It runs the proxy, gate, review and dispatch. Dispatch starts a developer on each waiting task, and, with a planner and `goals.md`, the planner when few tasks are left. Once a pull request is open, the reviewer reviews it, gate decides on it, and auto-merge merges it.

When the reviewer requests changes that need no change to the code, the developer answers in a comment on the pull request whose body starts with `<!-- cage:rereview -->`, and the reviewer reads the same head again with that answer, instead of the developer pushing an empty commit (which would run all of CI again). Only the developer App's comments count. After an Approve such a comment is not read. Once the reviewer has requested changes three times in a row, on new commits or again on the same head, cage review hands the pull request to you, as it does after three rounds of pushes.

## What the setup makes

For reference, and for setting up without the skills:

```
cages/
  cages.yaml               # the issuer, and the defaults new projects copy
  .pages/                  # the JWKS and the OIDC discovery document, on GitHub Pages
  practice/
    cage.yaml
    prompts/developer.md   # instructions for the developer
    prompts/reviewer.md    # instructions for the reviewer
    prompts/planner.md     # with a planner: instructions for the planner
    skills/<role>/<name>/SKILL.md  # optional: skills for the developer, reviewer or planner
    goals.md               # with a planner: what the project is for; you or the operator write it
    policy/gate.rego       # optional: the project's gate policy
    later-goals.md         # the operator's notes of the goals after these; no agent is given it
    follow-ups.md          # the operator's record of the reviewers' follow-ups it sorted
```

```yaml
# cages.yaml
version: 1
github:
  issuer: https://<owner>.github.io/<cages>   # the GitHub Pages URL, without a trailing /
  # audience: sts.example.com                 # ghmint's host name; sts.yagihash.dev if omitted
  # endpoint: https://sts.example.com/token   # ghmint's token endpoint; https://<audience>/token if omitted
# usage: {five_hour: 95, seven_day: 98}       # hold every agent at this percent of the Claude account's usage window; these if omitted
defaults:
  github:
    user: <your login>
    apps:
      developer: {slug: <developer App>, id: <App ID>}
      reviewer:  {slug: <reviewer App>,  id: <App ID>}
      gate:      {slug: <gate App>,      id: <App ID>}
```

```yaml
# practice/cage.yaml
name: practice                       # same as the directory's name
repositories: [<owner>/<repo>]       # exactly one, for now
claude: ~/.local/bin/claude          # Claude Code itself (see below)
github: {user: ..., apps: ...}       # as defaults in cages.yaml
developer: {port: 18201, model: sonnet, parallel: 1}   # parallel: 0 stops new tasks from starting (cage task extra NAME runs one beyond it, with --model on another model)
                                     # each role may add resources: {qos: background, io: throttle}, compact_window: 200000 and effort: high (see below)
reviewer:  {port: 18202, model: opus,   parallel: 1}
allow_read: [~/tools/some-tool]      # optional: more directories or files the agents may read
go_mod_cache: ~/.cache/cage-practice/gomod  # optional: a Go module cache the agents read modules from before the network
env: {GOPRIVATE: example.com/*}      # optional: environment variables for the agents' commands; developer.env and reviewer.env add to it
planner:   {port: 18203, model: opus}  # optional: the planner (see below)
gate:                                # optional (see below)
  stops:                             # local commands that stop every pull request while they fail
    - {name: main-ci, command: [scripts/main-ci-ok.sh], every: 10m}
    - {name: regress, command: [make, regress], on_main: true, timeout: 1h}
  user_review: guards                # optional: ask you only for ghmint's policies and the CI workflow (see below)
goal_tasks: {limit: 15, step: 10}   # optional: tell the operator of a goal with more tasks left than that, and each step more (these if omitted; see cage goal)
events: false                       # optional: no GitHub event subscriptions; dispatch, the gate and cage review read on the interval alone (on by default; needs gh)
operator: {approve: true}            # optional: the operator reviews cage's pull requests in your place (see below)
```

- Ports differ between projects that run at the same time.
- `model` is passed to `claude --model`: an alias (`fable`, `opus`, `sonnet`) follows the latest model; a full model name stays fixed.
- `effort` (on `developer`, `reviewer` and `planner`) is passed to `claude --effort`: `low`, `medium`, `high`, `xhigh` or `max`. A higher level thinks and checks more, and uses more tokens and time. Without it, Claude Code uses its own default for the model (`medium` on Opus 5.6 and Sonnet 5.6). A level the model does not have runs as the highest one below it. A review and a planner's run are each stopped after 30 minutes, whatever the level, so `xhigh` or `max` on the reviewer or the planner can run out of time and fail.
- `claude` is the path of Claude Code itself. Without it, cage looks `claude` up on PATH, and that may find a wrapper (a terminal's shim, for example) that looks for the real claude on PATH again and fails inside the sandbox. `type -a claude` lists every `claude` on PATH.
- `allow_read` lists directories (with everything under them) or files that every agent of the project may read in the sandbox, read only. Each is absolute or starts with `~/`. `~/.local/share/mise/installs/arbitre` is always included, and its `latest` is on the agents' PATH, so the agents run the arbitre the user installed with mise (the same goes for `jactionlint`, its former name). Of Homebrew, the agents read what it installs and its configuration (`/opt/homebrew/etc`: keep no password there), but not `/opt/homebrew/var`, the data of its services; name a directory under it here if an agent needs one. An entry that would open the home directory, a temp directory, cage's own files or a place that holds credentials (`~/.ssh`, `~/.config`, `~/.aws`, `~/.gnupg`, `~/Library`, `~/.claude`, and anything under them) is refused when the agent starts.
- `go_mod_cache` is a Go module cache (a `GOMODCACHE` you filled, for example with `go mod download` in the repository) that the developer's and the reviewer's go commands read modules from before the network. cage adds it to `allow_read`, read only, and sets `GOPROXY` to its `cache/download`, then `https://proxy.golang.org,direct`: a module it lacks still comes from the network. Each task still has its own module cache, into which the go command extracts what it uses, so a task never changes what another builds. It must have `cache/download` when `cage up` starts, and `env`, `developer.env` and `reviewer.env` may not set `GOPROXY` beside it. Two limits: the cache's version lists answer for the modules it has, so `go get -u` or `@latest` finds no version newer than the cache's (an agent that updates dependencies runs that command with `GOPROXY=https://proxy.golang.org,direct`); and modules matched by `GOPRIVATE` or `GONOPROXY` skip `GOPROXY`, so the cache is not read for them.
- `compact_window` (on `developer` and `reviewer`) is the context size, in tokens, at which Claude Code compacts the role's session: cage writes it as the agent's `autoCompactWindow` setting. It is 150000 by default, and at least 100000. Without it, Claude Code compacts a session on a 1M-context model only near 367k, and a developer's session, resumed at each wake, grows toward that while every call reads all of it. A smaller window makes each call cheaper; each compaction reads the whole session once, and loses what its summary leaves out.
- `resources` (on `developer`, `reviewer` and `planner`) is how much of the Mac the role's agents, and everything they start (builds, tests, git), may take. They run under macOS's `taskpolicy` with a QoS clamp, so what you work with always comes first: `qos` is `utility` by default, or `background` (slower, efficiency cores only), `maintenance`, or `off` (no clamp). `io: throttle` also throttles their disk I/O. The clamp is an inherited default, not a hard wall: a process can put a weaker clamp on what it starts, and work handed to launchd (Docker Desktop, for example) is not covered. The default applies to agents started once the new cage is installed; a change to `resources` (`qos: off` included) applies to agents started after `cage up` starts again.
- `env` sets environment variables for the commands the developer and the reviewer run (not the planner); `developer.env` and `reviewer.env` set them for one role, and win over `env` for the same name. Each value is a YAML string: quote numbers such as `"3.10"`, or cage refuses them. Write the values themselves: cage does not pass on its own environment, and `cage.yaml` is committed, so keep secrets out. Names that cage sets or that could undo the sandbox (`PATH`, `HOME`, the proxies and the CA, `GIT_*`, `GH_*`, `CLAUDE*`, `ANTHROPIC_*`, `SSH_*`, `LD_*`, `DYLD_*`, `OPENSSL_*`, `NODE_OPTIONS`, `NODE_TLS_REJECT_UNAUTHORIZED`, `BASH_ENV`, `ENV`, `GODEBUG`, `CAGE_TASK_PROXY`, cage's Go caches and `GOFLAGS`) are refused.
- `planner` turns on the project's planner. It needs `prompts/planner.md` in the project directory, and a ghmint policy `cage-planner` in the target repository: write it from the cage-ops-setup skill's `templates/cage-planner.rego`, which names no App, so ghmint uses its default App, read only. `cage project check` refuses a planner policy that names an App or gives any write. The planner plans for `goals.md` in the project directory, which you or the operator write (cage's agents cannot); without it, the planner is not started. `cage dispatch` starts it when fewer than 3 tasks are startable or started, and again only when goals.md changes, a task is added, or a task ends. It adds tasks and reorders the waiting ones; `cage task list` says how it stands. It is started with the tasks that have not ended (name, title, state, place in the queue and dependencies, no bodies) and, of those that ended, the 20 that ended last and those the others depend on, so its input stays about the same size however many tasks end. It reads the rest itself, in its sandbox, with `cage task show NAME` and `cage task list --ended` (`--since`, `--grep`): these ask the planner's proxy, at `http://cage.invalid/`, where cage answers from the state store, read only, on the planner's listener only (the sandbox cannot open the store, and the other agents' proxies do not answer there).
- `gate.tagpr_app`, written for cage 0.18.3 and 0.18.4, is accepted and ignored: tagpr's release pull request is told by its `tagpr-from-*` branch alone.
- `operator.approve` lets the operator review the project's task pull requests in your place, with your gh login: `cage pr approve [-R owner/name] [--base BRANCH] PR HEAD BODY_FILE` (and `cage pr request-changes`) in the project directory. The review is bound to HEAD, the commit the operator read, and once the pull request's base was changed, to `--base`, the branch the diff was read against. It refuses without this setting, for another gh login, and unless the pull request is open, on a `cage/*` branch of the repository, opened by the developer App, with its head still at HEAD; it never merges or adds a +1. The operator's Approve counts as yours for the gate, key places included: which pull requests you leave to it is between you and the operator. cage reads `cage.yaml` as it is in the project directory: the operator sets it only with your yes, and commits it.
- `gate.user_review` is `all` by default: your approval is needed for a change to `.github/**`, `CODEOWNERS`, `docs/CODEOWNERS`, `CLAUDE.md`, `.claude/**` and `.tagpr` (and to `.github` or `.claude` as a single entry, a symbolic link or a submodule), and to the key places the project's `policy/gate.rego` names, for a pull request the reviewer asked you to review, and for tagpr's release pull request. With `guards`, it is needed only for a change to ghmint's policies (`.github/ghmint/**`), the CI workflow (`.github/workflows/ci.yml`, or the path in `gate.ci_workflow`), `.tagpr` (its commands run with tagpr's token) and `.github` as a single entry, for the key places the project's `policy/gate.rego` names (`key_paths`, `key_paths_existing`), and for tagpr's release pull request, whatever it changes. The reviewer then decides by itself and requests your review only for those places. The release pull request needs your GitHub approval of its head in both modes, and stays yours to merge, since the auto-merge workflow never turns auto-merge on for it. In both modes a place matches in any case, since `claude.md` is `CLAUDE.md` on a Mac. In both modes a pull request from another repository (a fork) needs your approval whatever it changes, and the reviewer is not started on it until you approved its head on GitHub (or opened it yourself): a review runs what the head holds. In both modes the CI check counts only as a job of a run of the CI workflow (`.github/workflows/ci.yml`, or the path in `gate.ci_workflow`) that a `pull_request` event of the pull request made, so the gate's ghmint policy gives `actions: read`. The guards are the policies that bound what an agent's token may do, and the checks that gate a merge; every other file, `auto-merge.yml` and tagpr's workflow included, is the agents' to change.
- `gate.stops` are local commands whose failure stops every pull request until they pass: for example, a check that main's CI passes, so that work stops while main is broken, or a regression test too heavy for CI. Each has a `name`, a `command` (the program and its arguments; no shell), and either `on_main: true` (run when main's head moves) or `every` (a duration). `timeout` is 30m by default; a run that takes longer fails.
  - **Where they run:** the gate runs them outside the sandbox, as you, on a fresh checkout of main. Do not run a pull request's code in them, and remember that what they run from main is code that agents wrote and may have merged without you: put the scripts they run in the project's `key_paths` if you want to approve every change to them.
  - **What they get:** of the environment `cage up` was started with, only `PATH`, `HOME`, `USER`, `LOGNAME`, `SHELL`, `TMPDIR`, `TERM`, `TZ`, `LANG`, `LC_*` and `XDG_{CONFIG,CACHE,DATA,STATE}_HOME`, and from cage `CAGE_MAIN_SHA` and `CAGE_REPOSITORY`. Tokens, the SSH agent and the like are not passed on; a tool that keeps its login in a file or the keychain (`gh`) still finds it. Give a command another variable with `env`: `command: [env, GOFLAGS=-count=1, make, regress]`.
  - **Results:** a command with no result yet stops too. One that fails gives the last line it printed as the reason. That reason appears in the public `cage/gate` check, so keep secrets and local paths out of it. `cage task list` shows the failing ones.
  - **The fix itself:** to merge the pull request that fixes the failure, add your +1 to its description: a +1 lifts the stops for that pull request only.
- `cage jwks export --out .pages`, run at the root, reads the issuer from `cages.yaml`.
- `cage project info` prints the values the GitHub side needs (repository and owner IDs, this machine's sub, each role's App and ghmint policy name); the cage-ops-setup skill's [templates](skills/cage-ops-setup/templates/) are the policies and workflows to fill in with them.
- `cage project check` lists what the GitHub side needs: `cage/gate` required from the gate App, signed commits on all branches, auto-merge allowed, no bypass for the developer or reviewer App, the ghmint policies and tokens (among them `cage-reviewer-read`, the reviewer agent's own, which must give nothing but reads), each App ID in `cage.yaml` being that App's, and no ghmint policy in the cages repository (each GitHub repository its remotes name) that takes cage's ID tokens (an agent must get no token for it). A developer's or reviewer's policy may write `actions`, `contents`, `discussions`, `issues`, `packages`, `pull_requests` and `workflows`, and nothing else. `release-tags` reads `warning`, which keeps nothing from starting, unless rulesets restrict the creation, update and deletion of `v*` tags with no bypass for those Apps: the developer's token may write contents, so without them an agent can publish a release that nobody reviewed.

## Shell completion

```sh
source <(cage completion zsh)    # or bash; for fish: cage completion fish | source
```

## License

MIT
