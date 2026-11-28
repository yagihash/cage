#!/usr/bin/env bash
# Builds the release archives into dist/. tagpr.yml (release-binaries) and ci.yml (release-build, on pull requests) run it.
#
# usage: scripts/build-release-archives.sh <version without v, e.g. 1.2.3> [<ref>]
# <ref> is the Git ref the source tarball is made from (HEAD by default; a release passes the tag v<version>).
#
# It runs on macOS: cage is macOS only, and cage-se (Swift, CryptoKit) builds only there.
#
# dist/ gets:
#   - cage_<version>_darwin_arm64.tar.gz: cage, git-remote-cage (a link to cage, ADR-016), cage-se, the LICENSE of cage and the
#     license texts of what cage links (MIT, BSD and Apache-2.0 ask for them when a binary is distributed):
#       - modules: their files whose names start with LICENSE, LICENCE, COPYING, NOTICE or PATENTS
#       - the Go standard library: LICENSE and PATENTS of $(go env GOROOT)
#     A module without a license file fails the build, rather than ship without its text. cage-se links only the Swift runtime and
#     CryptoKit of macOS, which are part of the system.
#   - cage_<version>_source.tar.gz: the url and sha256 of the tap's formula. GitHub's archive/refs/tags/<tag>.tar.gz is not
#     guaranteed to keep its sha256. `git archive` depends only on the commit of the ref, and gzip -n leaves out the time and
#     the file name, so one ref gives one sha256. The top directory is cage-<version>/.
#   - cage_<version>_checksums.txt: SHA-256 of the tarballs.
set -euo pipefail

ver="${1:?usage: build-release-archives.sh <version without v> [<ref>]}"
ref="${2:-HEAD}"

if [ "$(uname -s)" != "Darwin" ]; then
  echo "build-release-archives.sh runs on macOS (cage-se needs swiftc and CryptoKit)" >&2
  exit 1
fi

sha256() { shasum -a 256 "$@"; }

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

rm -rf build dist
mkdir -p dist

# Stop the build when cage links a dependency under a copyleft license. The categories are go-licenses' (from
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
name="cage_${ver}_${GOOS}_${GOARCH}"
work="build/${name}"
"${tools}/go-licenses" check ./cmd/cage --disallowed_types=forbidden,restricted,reciprocal,unknown
mkdir -p "${work}/THIRD_PARTY_LICENSES/go"
go build -trimpath -ldflags "-s -X github.com/yagihash/cage/internal/cli.Version=${ver}" -o "${work}/cage" ./cmd/cage
ln -s cage "${work}/git-remote-cage"
swiftc -O -target arm64-apple-macos14 se/cage-se.swift -o "${work}/cage-se"
cp LICENSE "${work}/LICENSE"
cp "${go_license}" "${work}/THIRD_PARTY_LICENSES/go/LICENSE"
if [ -f "${goroot}/PATENTS" ]; then cp "${goroot}/PATENTS" "${work}/THIRD_PARTY_LICENSES/go/PATENTS"; fi
go list -deps -f '{{with .Module}}{{if not .Main}}{{.Path}}@{{.Version}} {{.Dir}}{{end}}{{end}}' ./cmd/cage | sort -u |
  while read -r mod dir; do
    dest="${work}/THIRD_PARTY_LICENSES/${mod}"
    mkdir -p "${dest}"
    found=0
    for f in "${dir}"/*; do
      # In any case: some modules ship License.txt (github.com/agnivade/levenshtein, through OPA).
      case "$(basename "$f" | tr '[:upper:]' '[:lower:]')" in
        license* | licence* | copying* | notice* | patents*)
          cp "$f" "${dest}/"
          found=1
          ;;
      esac
    done
    if [ "$found" -eq 0 ]; then
      echo "no license file in ${mod}" >&2
      exit 1
    fi
  done
unset GOOS GOARCH CGO_ENABLED
"${work}/cage" version | grep -qxF "cage ${ver}" || { echo "the built cage does not report version ${ver}" >&2; exit 1; }
tar -C build -czf "dist/${name}.tar.gz" "${name}"

# The source tarball, made twice to check that it is the same both times.
src="dist/cage_${ver}_source.tar.gz"
git archive --format=tar "--prefix=cage-${ver}/" "${ref}" | gzip -n > "${src}"
again="$(git archive --format=tar "--prefix=cage-${ver}/" "${ref}" | gzip -n | sha256 | cut -d' ' -f1)"
if [ "$(sha256 "${src}" | cut -d' ' -f1)" != "${again}" ]; then
  echo "the source tarball of ${ref} is not reproducible" >&2
  exit 1
fi

(cd dist && sha256 ./*.tar.gz > "cage_${ver}_checksums.txt")
cat dist/*_checksums.txt
