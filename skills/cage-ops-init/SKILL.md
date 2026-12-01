---
name: cage-ops-init
license: MIT
description: Initialize a cages repository for cage, once per repository. Publish the machine's JWKS under .pages and write cages.yaml (issuer and the defaults copied into new projects). Use when the user starts using cage, or when a cages repository has no cages.yaml. For a project inside it, use cage-ops-setup.
---

# Initializing a cages repository

You are the operator, working with the user's own identity. Ask the user one question at a time, with your recommendation, for anything that is the user's to decide. Commit, push and open pull requests in the cages repository without asking; report what you did. Never guess an ID, a slug or a login: read it from a command or ask.

## First

Run `cage skill check "<this skill's base directory>/SKILL.md"`.
- Exit 0: go on.
- Exit 11: tell the user it could not be checked (what it printed), then go on.
- Any other exit: stop, and tell the user what it printed.

Work in the cages repository's root. If `cages.yaml` is already there, show it and ask whether the user wants to change it; do not overwrite it otherwise. For any command's flags, run `cage <command> --help`.

## Steps

1. Issuer: work it out, then ask the user to confirm it (one question, with the value). It is the Pages URL without the trailing `/`:
   - Take `<owner>/<repo>` from `git remote get-url origin`.
   - If Pages is already on, use its URL: `gh api repos/<owner>/<repo>/pages -q .html_url` (this also covers a custom domain).
   - Otherwise: `https://<owner>.github.io/<repo>`, or `https://<owner>.github.io` when the repository is `<owner>.github.io`.
   - If `.pages/.well-known/openid-configuration` exists and its `issuer` differs, show both and ask which is right; do not choose for the user.
2. Defaults, one question each:
   - `user`: suggest `gh api user -q .login`.
   - The three Apps (developer, reviewer, gate): slug (lowercase, without `[bot]`) and App ID (on the App's settings page). Ask; do not look them up. Then show the three slug → ID pairs together and have the user confirm them: two IDs are easy to swap. (`cage project check` verifies them later.)
   - `audience`: ghmint's host name. Omit the key if the user uses `sts.yagihash.dev`.
3. Write `cages.yaml`, show it to the user:
   ```yaml
   version: 1
   github:
     issuer: <issuer>
   defaults:
     github:
       user: <login>
       apps:
         developer: {slug: <slug>, id: <id>}
         reviewer:  {slug: <slug>,  id: <id>}
         gate:      {slug: <slug>,      id: <id>}
   ```
4. Run `cage jwks export --out .pages` in the root; it reads the issuer from `cages.yaml`, and adds this machine's key beside any already there. If the machine has no key, run `cage key create` first. Publishing `.pages` on GitHub Pages is the user's step; check afterwards that `<issuer>/jwks.json` can be fetched.
5. Tell the user the next step: add a project with the cage-ops-setup skill.

## Never

- Never replace a machine's key (`cage key create` refuses to anyway) or edit `~/.local/share/cage/`.
- Never change the Apps or the user in `cages.yaml` without the user's explicit yes.
