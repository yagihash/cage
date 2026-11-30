# cage

cage is a harness that lets AI coding agents develop software on your Mac. Each agent runs in a sandbox, as a GitHub App of its own, separate from you.

- **developer**: implements a task and opens a pull request.
- **reviewer**: reviews pull requests.
- **gate**: decides whether a pull request may be merged, and reports the `cage/gate` check. It is not an LLM.

GitHub's auto-merge merges only the pull requests that pass `cage/gate`. The AI that wrote a change never merges it itself, and you review the AI's pull requests as a reviewer, not as their author.

The design is in [docs/design.md](docs/design.md), and the decisions are in [docs/adr/](docs/adr/) (both in Japanese).

## Requirements

- macOS on Apple Silicon (the key lives in the Secure Enclave), and [Homebrew](https://brew.sh/)
- [gh](https://cli.github.com/), logged in as you (used for setup and checks)
- [Claude Code](https://docs.anthropic.com/en/docs/claude-code)
- [ghmint](https://github.com/yagihash/ghmint): exchanges ID tokens for GitHub App tokens. Run one that can mint tokens for cage's three Apps.
- Three GitHub Apps (developer, reviewer, gate), installed on the target repository. Note each App's slug and ID (shown on the App's settings page).
- A cages repository: a git repository that holds cage's configuration and publishes the JWKS on GitHub Pages.

## Getting started

### 1. Install cage and create the machine's key

```sh
brew install yagihash/tap/cage
cage key create     # create a key in the Secure Enclave
cage key show       # print the public key and this machine's sub
```

### 2. Prepare the cages repository

```sh
mkdir cages && cd cages && git init
```

Put `cages.yaml` at the root:

```yaml
version: 1
github:
  issuer: https://<owner>.github.io/<cages>   # where the JWKS will be published
  # audience: sts.example.com                 # ghmint's host name; sts.yagihash.dev if omitted
defaults:                                      # copied into each new project's cage.yaml
  github:
    user: <your login>
    apps:
      developer: {slug: <developer App>, id: <ID>}
      reviewer:  {slug: <reviewer App>,  id: <ID>}
      gate:      {slug: <gate App>,      id: <ID>}
```

Then export the JWKS and the OIDC discovery document. In the root, `cage jwks export` reads the issuer from `cages.yaml`:

```sh
cage jwks export --out .pages
```

Publish `.pages/` on GitHub Pages (upload `.pages` with an Actions workflow). Once published, check that `<issuer>/.well-known/openid-configuration` and `<issuer>/jwks.json` can be fetched.

### 3. Create a project

Make one directory under the cages repository for each target repository:

```
cages/
  cages.yaml
  practice/
    cage.yaml
    prompts/developer.md   # instructions for the developer
    prompts/reviewer.md    # instructions for the reviewer
    policy/gate.rego       # optional: the project's gate policy
```

```yaml
# practice/cage.yaml
name: practice                       # same as the directory's name
repositories: [<owner>/<repo>]       # exactly one, for now
claude: ~/.local/bin/claude          # the real claude (see below)
github:                              # copied from defaults in cages.yaml
  user: <your login>
  apps:
    developer: {slug: <developer App>, id: <ID>}
    reviewer:  {slug: <reviewer App>,  id: <ID>}
    gate:      {slug: <gate App>,      id: <ID>}
developer: {port: 18201, model: claude-sonnet-5-5, parallel: 2}   # parallel: 0 stops new tasks from starting
reviewer:  {port: 18202, model: claude-opus-5-5,  parallel: 1}
```

Give each project that runs at the same time ports of its own.

Set `claude` to the path of Claude Code itself. Without it, cage looks `claude` up on PATH, and that may find a wrapper (a terminal's shim, for example) that looks for the real claude on PATH again and fails inside the sandbox. `type -a claude` lists every `claude` on PATH; pick Claude Code's own (usually `~/.local/bin/claude`, a link to the installed version, which follows updates).

The prompts should at least fit cage's flow:
- developer: open the pull request as a draft, and mark it ready (`gh pr ready`) once CI passes. When changes are requested, fix them in the same conversation.
- reviewer: submit an Approve or a Request changes review on the latest commit. To have a human look at a pull request, request a review from the user.

### 4. Set up the target repository on GitHub

In the project directory, print the values to fill in:

```sh
cd practice
cage project info    # repository and owner IDs, this machine's sub, the issuer, each role's App and ghmint policy name
```

Add these to the target repository. Examples are in this repository's [.github/ghmint/](.github/ghmint/) and [.github/workflows/](.github/workflows/).

- `.github/ghmint/cage-developer.rego`, `cage-reviewer.rego` and `cage-gate.rego`: the policies that mint each role's token. Fill in the issuer, the App, and the values from `cage project info` (sub, `cage_role`, repository and owner IDs). Do not give the developer or the reviewer write access to `checks` or `statuses`.
- A CI that reports `ci-ok`: gate waits for `ci-ok` to pass.
- Auto-merge: a workflow that enables auto-merge on pull requests that are not drafts, and the ghmint policy that mints its token (see `auto-merge.yml` and `auto-merge.rego`). Restrict the workflow's environment to the default branch.

Set the repository's settings and rulesets like this:

- Allow auto-merge, and merge with merge commits.
- A ruleset on the default branch that requires the `cage/gate` check, with the gate App's ID as the only App allowed to report it.
- Signed commits, required by one ruleset on all branches (`~ALL`, no exclusions).
- Neither ruleset lets the developer or reviewer App bypass it.

Check the result, and fix things until every line reads `holds`:

```sh
cage project check
```

### 5. Add tasks and run

```sh
cage task add "Write the README" --body task.md   # queue a task; see --help for order and dependencies
cage task list
cage up                                            # runs in the foreground; Ctrl-C stops it
```

`cage up` starts only when every line of `cage project check` reads `holds`. It runs the proxy, gate, review and dispatch. Dispatch starts a developer on each waiting task. Once a pull request is open, the reviewer reviews it, gate decides on it, and auto-merge merges it.

## Shell completion

```sh
source <(cage completion zsh)    # or bash; for fish: cage completion fish | source
```

## Operator skills

To let Claude Code work with cage in your cages repository, install the skill:

```sh
cd cages
gh skill install yagihash/cage cage-ops-usage --agent claude-code
```

The skills are released with cage's tags. `cage skill check` tells whether a skill goes with the installed cage.

## License

MIT
