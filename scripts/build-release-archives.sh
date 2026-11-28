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
#     license texts of what cage links, from scripts/third-party-licenses.sh, which also stops the build on a copyleft license
#     or on a module without a license file. cage-se links only the Swift runtime and CryptoKit of macOS, part of the system.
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

rm -rf build dist
mkdir -p dist

export GOOS=darwin GOARCH=arm64 CGO_ENABLED=0
name="cage_${ver}_${GOOS}_${GOARCH}"
work="build/${name}"
go build -trimpath -ldflags "-s -X github.com/yagihash/cage/internal/cli.Version=${ver}" -o "${work}/cage" ./cmd/cage
ln -s cage "${work}/git-remote-cage"
swiftc -O -target arm64-apple-macos14 se/cage-se.swift -o "${work}/cage-se"
cp LICENSE "${work}/LICENSE"
scripts/third-party-licenses.sh "${work}/THIRD_PARTY_LICENSES"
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
