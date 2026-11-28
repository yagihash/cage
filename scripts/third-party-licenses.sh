#!/usr/bin/env bash
# Checks the licenses of what cage links, and copies their texts into a directory. build-release-archives.sh uses it for
# the release archive, and ci.yml's licenses job runs it alone on pull requests that change Go code (the full release build
# runs on the release pull request and when the build itself changes).
#
# usage: scripts/third-party-licenses.sh <dest>
#
# <dest> gets the license texts that MIT, BSD and Apache-2.0 ask for when a binary is distributed:
#   - modules: their files whose names start with LICENSE, LICENCE, COPYING, NOTICE or PATENTS, in any case
#     (some ship License.txt: github.com/agnivade/levenshtein, through OPA)
#   - the Go standard library: LICENSE and PATENTS of $(go env GOROOT), in go/
# A module without a license file fails, rather than ship without its text. What is linked is what darwin/arm64 links: the
# check is the same on any machine.
set -euo pipefail

dest="${1:?usage: third-party-licenses.sh <dest>}"

goroot="$(go env GOROOT)"
# The official Go distribution has $GOROOT/LICENSE. Homebrew's Go puts LICENSE one level above libexec (= GOROOT).
go_license=""
for d in "${goroot}" "${goroot}/.."; do
  if [ -f "${d}/LICENSE" ]; then go_license="${d}/LICENSE"; break; fi
done
if [ -z "${go_license}" ]; then
  echo "no LICENSE of Go found under ${goroot}" >&2
  exit 1
fi

# Stop when cage links a dependency under a copyleft license. The categories are go-licenses' (from
# https://github.com/google/licenseclassifier):
#   restricted: GPL, LGPL, AGPL and the like
#   reciprocal: MPL, EPL, CDDL and the like (they ask for changed files to be published)
#   forbidden:  no license, or one that restricts use (CC-BY-NC and the like)
#   unknown:    cannot be classified, so it is not let through. When its text is fine, add the package to --ignore here, so that
#               the exception shows in the diff of this file.
# renovate: datasource=go depName=github.com/google/go-licenses/v2
go_licenses_version=v2.0.1
tools="$(mktemp -d)"
trap 'rm -rf "${tools}"' EXIT
GOBIN="${tools}" go install "github.com/google/go-licenses/v2@${go_licenses_version}"

export GOOS=darwin GOARCH=arm64 CGO_ENABLED=0
"${tools}/go-licenses" check ./cmd/cage --disallowed_types=forbidden,restricted,reciprocal,unknown

mkdir -p "${dest}/go"
cp "${go_license}" "${dest}/go/LICENSE"
if [ -f "${goroot}/PATENTS" ]; then cp "${goroot}/PATENTS" "${dest}/go/PATENTS"; fi
go list -deps -f '{{with .Module}}{{if not .Main}}{{.Path}}@{{.Version}} {{.Dir}}{{end}}{{end}}' ./cmd/cage | sort -u |
  while read -r mod dir; do
    mdest="${dest}/${mod}"
    mkdir -p "${mdest}"
    found=0
    for f in "${dir}"/*; do
      case "$(basename "$f" | tr '[:upper:]' '[:lower:]')" in
        license* | licence* | copying* | notice* | patents*)
          cp "$f" "${mdest}/"
          found=1
          ;;
      esac
    done
    if [ "$found" -eq 0 ]; then
      echo "no license file in ${mod}" >&2
      exit 1
    fi
  done
