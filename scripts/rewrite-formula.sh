#!/usr/bin/env bash
# Rewrites the `url` and `sha256` lines of the tap's Formula/cage.rb (stdin) and prints it (tagpr.yml's bump-tap uses it).
# usage: scripts/rewrite-formula.sh <url> <sha256> < Formula/cage.rb > cage.rb
# Only `url "..."` and `sha256 "..."` lines indented by two spaces (the formula's own declarations) change. It fails when
# either line is missing.
set -euo pipefail

url="${1:?usage: rewrite-formula.sh <url> <sha256>}"
sha="${2:?usage: rewrite-formula.sh <url> <sha256>}"
case "${url}${sha}" in
  *[\|\&\"\\]*)
    echo "the url or the sha256 has a character that the rewrite does not handle" >&2
    exit 1
    ;;
esac

out="$(sed -E "s|^  url \".*\"|  url \"${url}\"|; s|^  sha256 \".*\"|  sha256 \"${sha}\"|")"
if ! grep -qxF "  url \"${url}\"" <<<"${out}" || ! grep -qxF "  sha256 \"${sha}\"" <<<"${out}"; then
  echo "the formula has no url or sha256 line to rewrite" >&2
  exit 1
fi
printf '%s\n' "${out}"
