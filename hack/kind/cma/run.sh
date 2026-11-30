#!/usr/bin/env bash
# The CMA tier (make e2e-cma): one Claude Managed Agents add-on serving the ClaudeManagedAgents of two teams on a real API
# server, against the fake Managed Agents API (addons/cma/cmd/fakecma). It brings the tier up, or reuses it, runs the
# scenario, and leaves the cluster up for inspection; make e2e-cma-down (or make e2e-down) deletes it.
#
# The tier is a kind cluster of its own, agent-kourier-cma, with nothing in it but the add-on, its fake and the probe
# Jobs: no broker, no Slack, no operator. The scenario follows docs/how-to/connect-claude-managed-agents.md:
#   1. the platform team installs the chart (values.yaml) with managed agents on, an allowlist of team-a alone, the
#      Anthropic key Secret (a fake constant) and ANTHROPIC_BASE_URL at the fake;
#   2. team-a and team-b each apply a ClaudeManagedAgent with their caller token's digest; team-b is not allowlisted;
#   3. team-a's is Accepted with its status.url, team-b's Accepted=False with the reason IDNotAllowed;
#   4. in the cluster: team-a's card, a message with team-a's token that the fake answers, team-b's token at team-a's
#      path refused with 401, team-b's path 404, and /a2a 404 with no single agent (probe.sh team-a);
#   5. the platform team allows team-b with a helm upgrade (allow-team-b-values.yaml): without a restart of the add-on's
#      pod, team-b's agent is Accepted and answers (probe.sh both);
#   6. team-a, which the allowlist lets define its agents, applies a ClaudeManagedAgent that defines one (spec.agent)
#      beside its referenced one: Synced, served on the agent the add-on made in the fake, tagged with the object and
#      the CRD's UID, and answering (probe.sh defined);
#   7. team-a changes the defined agent's prompt: the same agent, at version 2 in the fake and in status.agentVersion,
#      still answering (probe.sh defined-edited);
#   8. team-a deletes its referenced agent: team-a's path answers 404, its sessions in the fake are archived, and team-b's
#      still answers (probe.sh team-a-gone);
#   9. team-a deletes its defined agent: its path answers 404 at once and its sessions are archived, but the agent in the
#      fake is archived only after the sweep gap, 60 seconds, which no setting shortens: its archived_at is at least that
#      long after the delete, both on the kind node's clock (probe.sh defined-gone);
#   10. TestAPIServerAgreesWithValidate (addons/cma/api/v1alpha1) sends the Validate table, the corpus and the probes to the
#      API server as dry-run creates: Go and the CRD's schema, CEL included, agree.
# A run starts by deleting both teams' agents, putting the allowlist back and restarting the add-on and the fake, so a
# second run on the same cluster starts where the first did.
#
# The broker is not installed (values.yaml: replicaCount 0): the probe Jobs call the add-on at the URL an AgentBackend
# would name, with the token a Binding would send. The caller tokens are fake constants; they go to the cluster through
# a pipe (never an argument list) and are never printed.
#
# Every kubectl and helm call names --context kind-agent-kourier-cma; assert_context aborts unless that is the local kind
# cluster this tooling made.
set -euo pipefail

HERE=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
ROOT=$(cd "${HERE}/../../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=../lib.sh
. "${HERE}/../lib.sh"
use_tier cma
CTX=kind-${CLUSTER}
K=(kubectl --context "${CTX}")
H=(helm --kube-context "${CTX}")
CMA_IMAGE=agent-kourier-e2e/cma:dev
FAKECMA_IMAGE=agent-kourier-e2e/fakecma:dev
RELEASE=agent-kourier
ADDON_PODS=app.kubernetes.io/name=agent-kourier-cma,app.kubernetes.io/instance=${RELEASE}
SERVICE_URL=http://agent-kourier-cma.agent-kourier.svc:8090/a2a/agents
# The teams' caller tokens: fake constants, for this tier only.
CALLER_TOKEN_A='fake-cma-kind-caller-token-team-a'
CALLER_TOKEN_B='fake-cma-kind-caller-token-team-b'
# How long team-b may take to be served after the helm upgrade that allows it: the kubelet's update of the mounted
# ConfigMap (its sync period, a minute by default, and its cache), the add-on's re-read of the file every 5 seconds and
# its status write, with room to spare.
ALLOW_WAIT_SECONDS=${E2E_CMA_ALLOW_WAIT_SECONDS:-180}
[[ "${ALLOW_WAIT_SECONDS}" =~ ^[0-9]+$ ]] || die "E2E_CMA_ALLOW_WAIT_SECONDS must be a whole number of seconds"

for tool in docker kind kubectl helm go; do
  command -v "${tool}" >/dev/null || die "${tool} is required"
done
docker info >/dev/null 2>&1 || die "the Docker daemon is not reachable"
require_helm4
if command -v sha256sum >/dev/null; then
  SHA256=(sha256sum)
elif command -v shasum >/dev/null; then
  SHA256=(shasum -a 256)
else
  die "sha256sum or shasum is required"
fi

scratch=$(mktemp -d)
# Set once the context is known to be the tier's: from then on a failed run shows what the add-on said.
IN_CLUSTER=
# On any exit: a run that failed (a failed command, die or assert) prints the add-on's log and the ClaudeManagedAgents'
# status columns, neither of which holds a token; then the probe Job and the scratch directory go.
cleanup() {
  local status=$?
  if [ "${status}" -ne 0 ] && [ -n "${IN_CLUSTER}" ]; then
    echo "--- the add-on (last 60 lines), after a failure (exit ${status})" >&2
    "${K[@]}" -n agent-kourier logs -l "${ADDON_PODS}" --tail=60 >&2 2>/dev/null || true
    "${K[@]}" get claudemanagedagents -A -o wide >&2 2>/dev/null || true
  fi
  "${K[@]}" -n e2e delete job cma-probe --ignore-not-found --wait=false >/dev/null 2>&1 || true
  rm -rf "${scratch}"
}
trap cleanup EXIT
trap 'exit 130' INT TERM

# digest TOKEN: the token's digest, as a ClaudeManagedAgent lists it.
digest() { printf 'sha256:%s' "$(printf '%s' "$1" | "${SHA256[@]}" | cut -d' ' -f1)"; }

# agent NAMESPACE NAME AGENT_ID ENVIRONMENT_ID DIGEST: apply the team's ClaudeManagedAgent.
agent() {
  "${K[@]}" apply -f - >/dev/null <<YAML
apiVersion: cma.agentkourier.dev/v1alpha1
kind: ClaudeManagedAgent
metadata: {name: $2, namespace: $1}
spec:
  agentId: $3
  environmentId: $4
  callerTokenDigests: ["$5"]
YAML
}

# defined NAMESPACE NAME DIGEST SYSTEM: apply the team's ClaudeManagedAgent that defines its agent, with the system
# prompt SYSTEM, an MCP server on a host the allowlist names, and bash set to ask first.
defined() {
  "${K[@]}" apply -f - >/dev/null <<YAML
apiVersion: cma.agentkourier.dev/v1alpha1
kind: ClaudeManagedAgent
metadata: {name: $2, namespace: $1}
spec:
  agent:
    model: {id: claude-kind-model, effort: low}
    system: "$4"
    mcpServers:
      - {name: runbooks, url: "https://mcp.kind.example/mcp"}
    tools:
      - type: agent_toolset_20260401
        configs:
          - {name: bash, permissionPolicy: {type: always_ask}}
          - {name: web_fetch, allowedDomains: [docs.kind.example]}
      - {type: mcp_toolset, mcpServerName: runbooks}
  environmentId: env_kindTeamA
  callerTokenDigests: ["$3"]
YAML
}

# status NAMESPACE NAME JSONPATH: a field of the ClaudeManagedAgent.
status() { "${K[@]}" -n "$1" get claudemanagedagent "$2" -o "jsonpath=$3"; }

# condition NAMESPACE NAME FIELD: the Accepted condition's FIELD (status or reason).
condition() {
  "${K[@]}" -n "$1" get claudemanagedagent "$2" -o "jsonpath={.status.conditions[?(@.type==\"Accepted\")].$3}"
}

# addon_pod: the add-on's pod as name/uid/restarts, which a restart changes.
addon_pod() {
  "${K[@]}" -n agent-kourier get pods -l "${ADDON_PODS}" -o 'jsonpath={range .items[*]}{.metadata.name}/{.metadata.uid}/{.status.containerStatuses[0].restartCount}{" "}{end}'
}

# probe PHASE: run probe.sh PHASE as the Job cma-probe in namespace e2e, print its log, and die unless it succeeds.
probe() {
  local args
  args=$(printf ', "%s"' "$@")
  "${K[@]}" -n e2e delete job cma-probe --ignore-not-found --wait=true >/dev/null
  "${K[@]}" apply -f - >/dev/null <<YAML
apiVersion: batch/v1
kind: Job
metadata: {name: cma-probe, namespace: e2e}
spec:
  backoffLimit: 0
  activeDeadlineSeconds: 300
  template:
    spec:
      restartPolicy: Never
      automountServiceAccountToken: false
      securityContext: {runAsNonRoot: true, runAsUser: 65532, runAsGroup: 65532, seccompProfile: {type: RuntimeDefault}}
      containers:
        - name: probe
          image: ${CURL_IMAGE}
          command: [sh, /probe/probe.sh${args}]
          env:
            - {name: CALLER_TOKEN_A, valueFrom: {secretKeyRef: {name: cma-callers, key: team-a}}}
            - {name: CALLER_TOKEN_B, valueFrom: {secretKeyRef: {name: cma-callers, key: team-b}}}
          securityContext: {allowPrivilegeEscalation: false, readOnlyRootFilesystem: true, capabilities: {drop: [ALL]}}
          volumeMounts:
            - {name: probe, mountPath: /probe, readOnly: true}
            - {name: tmp, mountPath: /tmp}
      volumes:
        - {name: probe, configMap: {name: cma-probe}}
        - {name: tmp, emptyDir: {}}
YAML
  wait_job cma-probe 420
  "${K[@]}" -n e2e logs job/cma-probe || true
  [ "${JOB_RESULT}" = 0 ] || die "probe.sh $1 failed (Job result ${JOB_RESULT})"
}

echo "==> kind cluster ${CLUSTER}"
if cluster_exists; then
  assert_owned
else
  KUBECONFIG="${scratch}/setup" kind create cluster --name "${CLUSTER}" --config "${HERE}/kind-config.yaml" --image "${NODE_IMAGE}" --wait 120s
  previous=$(kubectl config current-context 2>/dev/null || true)
  kind export kubeconfig --name "${CLUSTER}" >/dev/null
  [ -z "${previous}" ] || kubectl config use-context "${previous}" >/dev/null
fi
assert_context cma
IN_CLUSTER=1
"${K[@]}" annotate nodes -l "${OWNER_LABEL}" "${CHECKOUT_KEY}=${ROOT}" --overwrite >/dev/null

echo "==> images: the CMA add-on (addons/cma/Dockerfile) and its fake (addons/cma/cmd/fakecma)"
docker build -q -f "${ROOT}/addons/cma/Dockerfile" --build-arg "GO_IMAGE=${GO_IMAGE}" --build-arg "RUNTIME_IMAGE=${RUNTIME_IMAGE}" \
  -t "${CMA_IMAGE}" "${ROOT}/addons" >/dev/null
case "$(docker info --format '{{.Architecture}}')" in
  aarch64 | arm64) goarch=arm64 ;;
  x86_64 | amd64) goarch=amd64 ;;
  *) die "unsupported Docker architecture" ;;
esac
mkdir "${scratch}/fakecma"
GOOS=linux GOARCH=${goarch} CGO_ENABLED=0 go build -C "${ROOT}/addons/cma" -trimpath -o "${scratch}/fakecma/fakecma" ./cmd/fakecma
docker build -q -f "${HERE}/Dockerfile" --build-arg "RUNTIME_IMAGE=${RUNTIME_IMAGE}" -t "${FAKECMA_IMAGE}" "${scratch}/fakecma" >/dev/null
kind load docker-image "${CMA_IMAGE}" "${FAKECMA_IMAGE}" --name "${CLUSTER}"

echo "==> reset: no ClaudeManagedAgent left from a run before"
for ns in agent-kourier e2e team-a team-b; do
  "${K[@]}" create namespace "${ns}" --dry-run=client -o yaml | "${K[@]}" apply -f - >/dev/null
done
if [ -n "$("${K[@]}" get crd claudemanagedagents.cma.agentkourier.dev --ignore-not-found -o name)" ]; then
  for ns in team-a team-b; do
    "${K[@]}" -n "${ns}" delete claudemanagedagents --all --wait=true --timeout=60s >/dev/null
  done
fi

echo "==> the fake Managed Agents API, the Secrets and the probe script"
# printf is a builtin: the values are on no process's argument list.
printf 'apiVersion: v1\nkind: Secret\nmetadata: {name: cma-anthropic, namespace: agent-kourier}\nstringData: {apiKey: "%s"}\n' \
  fake-anthropic-api-key-for-kind | "${K[@]}" apply -f - >/dev/null
printf 'apiVersion: v1\nkind: Secret\nmetadata: {name: cma-callers, namespace: e2e}\nstringData: {team-a: "%s", team-b: "%s"}\n' \
  "${CALLER_TOKEN_A}" "${CALLER_TOKEN_B}" | "${K[@]}" apply -f - >/dev/null
"${K[@]}" -n e2e create configmap cma-probe --from-file=probe.sh="${HERE}/probe.sh" --dry-run=client -o yaml | "${K[@]}" apply -f - >/dev/null
"${K[@]}" apply -f "${HERE}/fakecma.yaml" >/dev/null
# Restarted so that a rebuilt image (same tag) is picked up, and the fake starts empty.
"${K[@]}" -n e2e rollout restart deploy/fakecma >/dev/null
"${K[@]}" -n e2e rollout status deploy/fakecma --timeout=120s

echo "==> 1. the platform team installs the chart: managed agents, team-a allowlisted"
helm_install_agentkourier "${RELEASE}" "${HERE}/values.yaml"
"${K[@]}" wait --for=condition=Established crd/claudemanagedagents.cma.agentkourier.dev --timeout=60s >/dev/null
# Restarted so that a rebuilt image (same tag) is picked up; Helm rolls the pod for neither that nor the allowlist.
"${K[@]}" -n agent-kourier rollout restart deploy/agent-kourier-cma >/dev/null
"${K[@]}" -n agent-kourier rollout status deploy/agent-kourier-cma --timeout=180s

echo "==> 2. team-a and team-b apply their ClaudeManagedAgents"
agent team-a triage agent_kindTeamA env_kindTeamA "$(digest "${CALLER_TOKEN_A}")"
agent team-b deploys agent_kindTeamB env_kindTeamB "$(digest "${CALLER_TOKEN_B}")"

echo "==> 3. team-a's is accepted with its URL; team-b's is not allowlisted"
"${K[@]}" -n team-a wait --for=condition=Accepted=True claudemanagedagent/triage --timeout=120s
"${K[@]}" -n team-a wait --for=jsonpath='{.status.url}'="${SERVICE_URL}/team-a/triage" claudemanagedagent/triage --timeout=30s
"${K[@]}" -n team-a wait --for=condition=Ready=True claudemanagedagent/triage --timeout=60s
"${K[@]}" -n team-b wait --for=condition=Accepted=False claudemanagedagent/deploys --timeout=120s
reason=$(condition team-b deploys reason)
assert "team-b's agent is refused with IDNotAllowed (got ${reason:-none})" [ "${reason}" = IDNotAllowed ]
url=$("${K[@]}" -n team-b get claudemanagedagent deploys -o 'jsonpath={.status.url}')
assert "team-b's agent has no status.url" is_empty "${url}"

echo "==> 4. in the cluster: team-a answers its own token and no other; team-b's path is not served"
probe team-a

echo "==> 5. the platform team allows team-b with a helm upgrade; the add-on's pod is not restarted"
pod_before=$(addon_pod)
generation_before=$("${K[@]}" -n agent-kourier get deploy/agent-kourier-cma -o 'jsonpath={.metadata.generation}')
upgraded=${SECONDS}
helm_install_agentkourier "${RELEASE}" "${HERE}/values.yaml" -f "${HERE}/allow-team-b-values.yaml"
"${K[@]}" -n team-b wait --for=condition=Accepted=True claudemanagedagent/deploys --timeout="${ALLOW_WAIT_SECONDS}s"
echo "team-b accepted $((SECONDS - upgraded))s after the upgrade (bound ${ALLOW_WAIT_SECONDS}s)"
"${K[@]}" -n team-b wait --for=jsonpath='{.status.url}'="${SERVICE_URL}/team-b/deploys" claudemanagedagent/deploys --timeout=30s
assert "the add-on's pod is the same one, with no restart (${pod_before})" [ "$(addon_pod)" = "${pod_before}" ]
assert "the add-on's Deployment did not change" [ "$("${K[@]}" -n agent-kourier get deploy/agent-kourier-cma -o 'jsonpath={.metadata.generation}')" = "${generation_before}" ]
probe both

echo "==> 6. team-a defines an agent beside its referenced one; the add-on makes it in the fake and serves it"
crd_uid=$("${K[@]}" get crd claudemanagedagents.cma.agentkourier.dev -o 'jsonpath={.metadata.uid}')
defined team-a reviewer "$(digest "${CALLER_TOKEN_A}")" "You triage team-a's alerts."
"${K[@]}" -n team-a wait --for=condition=Accepted=True claudemanagedagent/reviewer --timeout=60s
"${K[@]}" -n team-a wait --for=condition=Synced=True claudemanagedagent/reviewer --timeout=120s
"${K[@]}" -n team-a wait --for=condition=Ready=True claudemanagedagent/reviewer --timeout=60s
defined_id=$(status team-a reviewer '{.status.agentId}')
assert "the defined agent has an agent ID (got ${defined_id:-none})" [ -n "${defined_id}" ]
assert "the defined agent's ID is the one the add-on made, not the referenced agent's" [ "${defined_id}" != agent_kindTeamA ]
assert "the defined agent is at version 1" [ "$(status team-a reviewer '{.status.agentVersion}')" = 1 ]
assert "the referenced agent has its spec's ID in status.agentId and no version" \
  [ "$(status team-a triage '{.status.agentId}/{.status.agentVersion}')" = agent_kindTeamA/ ]
probe defined "${defined_id}" "team-a/reviewer/$(status team-a reviewer '{.metadata.uid}')" "${crd_uid}"

echo "==> 7. team-a changes its defined agent's prompt; the add-on writes version 2 to the same agent"
defined team-a reviewer "$(digest "${CALLER_TOKEN_A}")" "You triage team-a's alerts, and page no one."
"${K[@]}" -n team-a wait --for=jsonpath='{.status.agentVersion}'=2 claudemanagedagent/reviewer --timeout=60s
"${K[@]}" -n team-a wait --for=jsonpath='{.status.conditions[?(@.type=="Synced")].observedGeneration}'=2 claudemanagedagent/reviewer --timeout=60s
"${K[@]}" -n team-a wait --for=condition=Synced=True claudemanagedagent/reviewer --timeout=30s
assert "the edit kept the agent (${defined_id})" [ "$(status team-a reviewer '{.status.agentId}')" = "${defined_id}" ]
probe defined-edited "${defined_id}"

echo "==> 8. team-a deletes its referenced agent; team-b still answers"
"${K[@]}" -n team-a delete claudemanagedagent triage --wait=true --timeout=60s >/dev/null
probe team-a-gone
assert "the add-on's pod is still the same one" [ "$(addon_pod)" = "${pod_before}" ]

echo "==> 9. team-a deletes its defined agent; the fake archives it only after the sweep gap"
# The delete time is the kind node's clock, read before the delete is sent, so it is no later than the delete. The node
# and the fake's pod read one kernel clock, so probe.sh compares it with the fake's archived_at: this host's clock, and
# SECONDS, which include the probe pod's start, are another domain.
deleted_at=$(docker exec "${CLUSTER}-control-plane" date -u +%s)
"${K[@]}" -n team-a delete claudemanagedagent reviewer --wait=true --timeout=60s >/dev/null
probe defined-gone "${defined_id}" "${deleted_at}"
assert "the add-on's pod is still the same one" [ "$(addon_pod)" = "${pod_before}" ]

echo "==> 10. the API types' validation corpus on the API server: Go and the CRD's schema agree"
kind get kubeconfig --name "${CLUSTER}" >"${scratch}/kubeconfig"
# -run names one test, and a name that matches nothing makes go test exit 0, as does a skip: the PASS line is required.
# The lines of the subtests that pass are dropped; a failure prints its lines, and pipefail keeps go test's status.
CMA_APISERVER_KUBECONFIG=${scratch}/kubeconfig go test -C "${ROOT}/addons/cma" -count=1 -timeout 10m -v \
  -run '^TestAPIServerAgreesWithValidate$' ./api/v1alpha1/ | tee "${scratch}/corpus.out" | awk '!/^=== (RUN|PAUSE|CONT)/'
grep -q '^--- PASS: TestAPIServerAgreesWithValidate ' "${scratch}/corpus.out" ||
  die "TestAPIServerAgreesWithValidate did not run and pass (renamed, or skipped?)"

echo "CMA tier: every step passed in ${SECONDS}s (context ${CTX}); the cluster stays up: make e2e-cma-down deletes it"
