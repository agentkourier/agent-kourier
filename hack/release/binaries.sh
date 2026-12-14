#!/usr/bin/env bash
# Build Agent Kourier's host binaries for a release: the one binary the image carries, for macOS and Linux on amd64 and
# arm64, each packed with the licence, and a checksum file of the archives. Needs Go and nothing else (no Docker).
# Behind .github/workflows/release.yml's binaries job, which signs checksums.txt, checks each binary's version on a
# runner of its platform and attaches the files to the GitHub Release; hack/release/check-binaries.sh checks what it
# wrote.
#
# Usage: binaries.sh VERSION OUT
#
#   VERSION  the release tag, vX.Y.Z or vX.Y.Z-rc.1; it becomes main.version and part of each archive's name
#   OUT      the directory to write to; it is created, and must be empty if it exists
#
# OUT receives agent-kourier_<VERSION>_<os>_<arch>.tar.gz for darwin and linux on amd64 and arm64, each holding
# agent-kourier, LICENSE and, when the repository has one, THIRD_PARTY_NOTICES.md, and checksums.txt, a line
# "<sha256>  <archive>" for each archive, as `sha256sum -c` reads it.
#
# The binaries are built as the Dockerfile builds the image's: CGO_ENABLED=0, -trimpath and
# -ldflags "-X main.version=<VERSION>", with the caller's Go settings shut out so that only the repository decides what
# is built. It sets GOFLAGS to empty and GOENV=off (no build tag or flag from the environment or a `go env -w` file; the
# test hooks need a tag), GOWORK=off (no workspace beside the module), and GOOS and GOARCH. It unsets GOAMD64, GOARM64
# (each binary runs on any CPU of its architecture, as the image's does), GOEXPERIMENT, GOFIPS140 and GOTOOLCHAIN. With
# GOTOOLCHAIN unset and GOENV off, the Go installation's go.env sets it to auto: the go on PATH builds when it is at
# least the version go.mod names, and otherwise go fetches that version. Other variables reach the build as they are.
#
# For the tests only: BINARIES_TEST_PACKAGE is the package to build (default ./cmd/agent-kourier, relative to the
# repository), and BINARIES_TEST_NOTICES the notices file to pack when it exists (default THIRD_PARTY_NOTICES.md at the
# repository's root). check-binaries.sh refuses a binary of any package but ./cmd/agent-kourier.
set -euo pipefail

die() {
  printf 'binaries: %s\n' "$*" >&2
  exit 1
}

ROOT=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd)
PACKAGE=${BINARIES_TEST_PACKAGE:-./cmd/agent-kourier}
NOTICES=${BINARIES_TEST_NOTICES:-${ROOT}/THIRD_PARTY_NOTICES.md}
PLATFORMS=(darwin/amd64 darwin/arm64 linux/amd64 linux/arm64)

[ "$#" -eq 2 ] || die "usage: binaries.sh VERSION OUT"
VERSION=$1
OUT=$2
[[ "${VERSION}" =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z][0-9A-Za-z.-]*)?$ ]] ||
  die "VERSION must be a version tag such as v1.2.3 (got '${VERSION}')"
command -v go >/dev/null || die "go is required"
if command -v sha256sum >/dev/null; then
  sha256() { sha256sum "$@"; }
elif command -v shasum >/dev/null; then
  sha256() { shasum -a 256 "$@"; }
else
  die "sha256sum or shasum is required"
fi

mkdir -p -- "${OUT}"
OUT=$(cd -- "${OUT}" && pwd)
[ -z "$(ls -A -- "${OUT}")" ] || die "${OUT} is not empty: give a new or empty directory"

STAGE=$(mktemp -d)
trap 'rm -rf -- "${STAGE}"' EXIT

cd -- "${ROOT}"
archives=()
for platform in "${PLATFORMS[@]}"; do
  os=${platform%/*}
  arch=${platform#*/}
  name=agent-kourier_${VERSION}_${os}_${arch}
  dir=${STAGE}/${name}
  mkdir -- "${dir}"
  echo "==> ${os}/${arch}"
  env -u GOAMD64 -u GOARM64 -u GOEXPERIMENT -u GOFIPS140 -u GOTOOLCHAIN \
    GOFLAGS= GOENV=off GOWORK=off CGO_ENABLED=0 GOOS="${os}" GOARCH="${arch}" \
    go build -trimpath -ldflags "-X main.version=${VERSION}" -o "${dir}/agent-kourier" "${PACKAGE}"
  cp -- "${ROOT}/LICENSE" "${dir}/LICENSE"
  files=(agent-kourier LICENSE)
  if [ -f "${NOTICES}" ]; then
    cp -- "${NOTICES}" "${dir}/THIRD_PARTY_NOTICES.md"
    files+=(THIRD_PARTY_NOTICES.md)
  fi
  chmod 0755 "${dir}/agent-kourier"
  (cd -- "${dir}" && chmod 0644 "${files[@]:1}")
  # COPYFILE_DISABLE keeps macOS's tar from adding its ._ metadata files.
  COPYFILE_DISABLE=1 tar -C "${dir}" -czf "${STAGE}/${name}.tar.gz" "${files[@]}"
  archives+=("${name}.tar.gz")
done

(cd -- "${STAGE}" && sha256 "${archives[@]}") >"${STAGE}/checksums.txt"
for f in "${archives[@]}" checksums.txt; do
  mv -- "${STAGE}/${f}" "${OUT}/${f}"
done
echo "==> wrote ${#archives[@]} archives and checksums.txt to ${OUT}"
