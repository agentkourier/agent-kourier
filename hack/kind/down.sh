#!/usr/bin/env bash
# Remove what up-full.sh, up-fast.sh, up-ax.sh and cma/run.sh created: the agent-kourier-full, agent-kourier-fast,
# agent-kourier-ax-launcher and agent-kourier-cma kind clusters and the images they built (mockllm, the test doubles, the
# E2E runner, the CMA add-on and its fake Managed Agents API). Nothing else is touched.
# Usage: down.sh [full|fast|ax|cma]; with no argument all tiers go, and one that is not up is skipped.
# One full tier per Docker host: worktrees share the fixed cluster names, so this deletes a
# cluster even when another checkout made it (and says so).
set -euo pipefail

HERE=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
ROOT=$(cd "${HERE}/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib.sh
. "${HERE}/lib.sh"

tiers=(full fast ax cma)
case "${1:-}" in
  "") ;;
  full | fast | ax | cma) tiers=("$1") ;;
  *) die "usage: down.sh [full|fast|ax|cma]" ;;
esac

for tier in "${tiers[@]}"; do
  use_tier "${tier}"
  if cluster_exists; then
    assert_owned
    owner=$(owner_checkout)
    [ "${owner}" = "${ROOT}" ] ||
      echo "warning: ${CLUSTER} was created from checkout ${owner}, not ${ROOT}; deleting it anyway" >&2
    kind delete cluster --name "${CLUSTER}"
  else
    echo "kind cluster ${CLUSTER} does not exist"
  fi
  if [ "${tier}" = ax ] && docker inspect kind-registry >/dev/null 2>&1; then
    [ "$(docker inspect -f '{{index .Config.Labels "dev.agent-kourier.ax-launcher-proof"}}' kind-registry)" = true ] || die "kind-registry is not owned by this tooling"
    docker rm -f kind-registry >/dev/null
  fi

  # The fast, full and AX tiers build the test doubles and the runner; only the full tier builds mockllm. The CMA tier
  # builds only the add-on and its fake.
  repos=(agent-kourier-e2e/fast-doubles agent-kourier-e2e/runner agent-kourier-e2e/agent-kourier-testhooks)
  [ "${tier}" = full ] && repos+=(agent-kourier-e2e/mockllm)
  [ "${tier}" = ax ] && repos+=(agent-kourier-e2e/ax-launcher localhost:5003/ax-launcher-fixture)
  [ "${tier}" = cma ] && repos=(agent-kourier-e2e/cma agent-kourier-e2e/fakecma)
  for repo in "${repos[@]}"; do
    for image in $(docker image ls --format '{{.Repository}}:{{.Tag}}' "${repo}" | sort -u); do
      docker image rm "${image}" >/dev/null 2>&1 || true
    done
  done
done
