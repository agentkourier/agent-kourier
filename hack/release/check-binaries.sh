#!/usr/bin/env bash
# Check the host binaries that binaries.sh wrote, before anything signs or ships them, as the Dockerfile's verify stage
# checks the image's binary. Each of the four archives of VERSION in DIR must hold an agent-kourier whose Go build
# information says that it is Agent Kourier's command (github.com/agentkourier/agent-kourier/cmd/agent-kourier), built
# with no build tags (the test hooks need one), no GOEXPERIMENT and no GOFIPS140, with cgo off and -trimpath, for the
# operating system and architecture its archive names, at the baseline level of that architecture (GOAMD64=v1,
# GOARM64=v8.0). The build information leaves -ldflags out under -trimpath, so the version is checked by running each
# binary on its own platform (release.yml's binary-versions job), not here.
#
# Usage: check-binaries.sh VERSION DIR
#
# For the tests only: BINARIES_TEST_WANT_PATH is the package path to expect in place of Agent Kourier's command.
set -euo pipefail

die() {
  printf 'check-binaries: %s\n' "$*" >&2
  exit 1
}

WANT_PATH=${BINARIES_TEST_WANT_PATH:-github.com/agentkourier/agent-kourier/cmd/agent-kourier}
PLATFORMS=(darwin/amd64 darwin/arm64 linux/amd64 linux/arm64)

[ "$#" -eq 2 ] || die "usage: check-binaries.sh VERSION DIR"
VERSION=$1
DIR=$2
command -v go >/dev/null || die "go is required"

WORK=$(mktemp -d)
trap 'rm -rf -- "${WORK}"' EXIT

bad=0
fail() {
  printf 'check-binaries: %s\n' "$*" >&2
  bad=1
}

for platform in "${PLATFORMS[@]}"; do
  os=${platform%/*}
  arch=${platform#*/}
  name=agent-kourier_${VERSION}_${os}_${arch}.tar.gz
  dir=${WORK}/${os}_${arch}
  mkdir -- "${dir}"
  if [ ! -f "${DIR}/${name}" ]; then
    fail "${name}: missing from ${DIR}"
    continue
  fi
  if ! tar -xzf "${DIR}/${name}" -C "${dir}" agent-kourier; then
    fail "${name}: holds no agent-kourier"
    continue
  fi
  # go is told nothing by the caller's settings: it only reads the file.
  if ! info=$(env -u GOTOOLCHAIN GOFLAGS= GOENV=off GOWORK=off go version -m "${dir}/agent-kourier"); then
    fail "${name}: go version -m cannot read its build information"
    continue
  fi
  case "${arch}" in
    amd64) level=GOAMD64=v1 ;;
    arm64) level=GOARM64=v8.0 ;;
  esac
  for want in "path	${WANT_PATH}" "build	-trimpath=true" "build	CGO_ENABLED=0" "build	GOOS=${os}" \
    "build	GOARCH=${arch}" "build	${level}"; do
    grep -F -x -q -- "	${want}" <<<"${info}" || fail "${name}: its build information has no line '${want}'"
  done
  for setting in -tags GOEXPERIMENT GOFIPS140; do
    if line=$(grep -E -- "^	build	${setting}=" <<<"${info}"); then
      fail "${name}: built with ${line##*	}"
    fi
  done
  echo "ok: ${name}"
done
[ "${bad}" = 0 ] || die "the host binaries in ${DIR} are not the ones to ship"
