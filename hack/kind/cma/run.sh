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
# Then the references (docs/reference/claude-managed-agents.md, "References"), to the Agents and Environments of Crossplane's
# provider-claude-managed-agents. The tier has the provider's CRDs (provider-crds/) and no provider: this script writes the
# objects, their external names and their Ready conditions, as the provider would leave them:
#   11. team-a applies oncall, which references an Agent and an Environment, before the provider's CRDs are installed:
#      ReferenceNotReady, while team-b's deploys, which names its IDs literally, answers (probe.sh references-refused);
#   12. the CRDs and team-a's two objects: oncall is served on their IDs with no restart of the add-on, within the minute
#      between two looks for the CRDs and the first read, and answers (probe.sh reference);
#   13. the Agent's external name changes: oncall is served on the new ID, its session on the old one is archived, and its
#      context goes on in a new session;
#   14. team-b, whose entry has no ownEnvironmentRefs, applies copycat, which references an Environment of its own namespace:
#      IDNotAllowed. In an environment its entry lists, and with that ID on a Ready Agent of its own, copycat gets IDClaimed
#      and no route, and oncall keeps answering (probe.sh reference-claimed), before a restart of the add-on and after it;
#   15. team-a's analyst references an agent on a model its agentReferences do not list: IDNotAllowed (probe.sh
#      reference-unlisted); a helm upgrade lists the model (widen-references-values.yaml), and it answers (probe.sh
#      reference-listed);
#   16. the add-on's ClusterRole loses list and watch on the provider's kinds, and the add-on restarts: the references are
#      ReferenceNotReady and not routed, and the fake archives no session; once the rule is back, each agent is served
#      again in the session it had, and knows its task from before (probe.sh references-back);
#   17. the provider's CRDs are deleted: the references are ReferenceNotReady and their sessions archived, as of any agent
#      removed, while deploys answers in the session it has had since step 11 and the add-on does not restart.
# A run starts by deleting both teams' agents and the provider's CRDs, putting the allowlist back and starting the add-on and
# the fake empty (the add-on's store keeps which namespace holds an ID), so a second run on the same cluster starts where the
# first did.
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
# The API group of the provider's kinds, and their CRDs.
PROVIDER=managedagents.anthropic.m.agentkourier.dev
PROVIDER_CRDS=("agents.${PROVIDER}" "environments.${PROVIDER}")
# How long a reference may take to follow the provider's CRDs, or the right to read them, as they come and go: the 60
# seconds between two looks for them, then 10 to look again at a kind that the API server does not serve yet, 10 between two
# writes of a status, and 10 for the reads: 90, and 30 more for a loaded machine. No setting changes the first three.
REFERENCE_WAIT_SECONDS=120
# How long any other change may take to show in a status, whose writes are at least 10 seconds apart.
STATUS_WAIT_SECONDS=60
# kubectl for a call that a wait repeats: one that hangs ends, so that the wait's bound holds.
KW=("${K[@]}" --request-timeout=10s)
# The A2A contexts of the references' steps, one each for oncall, analyst and deploys, so that each agent's session in the
# fake is known by its context.
CONTEXT_ONCALL=kind-oncall
CONTEXT_ANALYST=kind-analyst
CONTEXT_DEPLOYS=kind-deploys

for tool in docker kind kubectl helm go jq; do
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
# On any exit: a run that failed (a failed command, die or assert) prints the add-on's log, the calls the fake had (their
# methods and paths) and the ClaudeManagedAgents' status columns, none of which holds a token; then the probe Job and the
# scratch directory go.
cleanup() {
  local status=$?
  if [ "${status}" -ne 0 ] && [ -n "${IN_CLUSTER}" ]; then
    echo "--- the add-on (last 60 lines), after a failure (exit ${status})" >&2
    "${K[@]}" -n agent-kourier logs -l "${ADDON_PODS}" --tail=60 >&2 2>/dev/null || true
    echo "--- the fake Managed Agents API (last 40 lines)" >&2
    "${K[@]}" -n e2e logs deploy/fakecma --tail=40 >&2 2>/dev/null || true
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

# referencing NAMESPACE NAME ENVIRONMENT DIGEST: apply the team's ClaudeManagedAgent that references the Agent of its own name,
# in the environment that ENVIRONMENT, a field of the spec, names.
referencing() {
  "${K[@]}" apply -f - >/dev/null <<YAML
apiVersion: cma.agentkourier.dev/v1alpha1
kind: ClaudeManagedAgent
metadata: {name: $2, namespace: $1}
spec:
  agentRef: {name: $2}
  $3
  callerTokenDigests: ["$4"]
YAML
}

# managed NAMESPACE KIND NAME ID: the team's managed resource of the provider's KIND, Agent or Environment, as Crossplane
# leaves one whose object it has made: ID in the external name, and Ready. An Agent's spec always says a model that the
# allowlist lists, whatever the agent in the fake runs on: the add-on must go by the agent.
managed() {
  local model=
  [ "$2" != Agent ] || model='model: {id: claude-kind-model}'
  "${K[@]}" apply -f - >/dev/null <<YAML
apiVersion: ${PROVIDER}/v1alpha1
kind: $2
metadata:
  name: $3
  namespace: $1
  annotations: {crossplane.io/external-name: $4}
spec:
  forProvider: {name: $3, ${model}}
YAML
  "${K[@]}" -n "$1" patch "$2.v1alpha1.${PROVIDER}" "$3" --subresource=status --type=merge >/dev/null \
    -p "{\"status\":{\"conditions\":[{\"type\":\"Ready\",\"status\":\"True\",\"reason\":\"Available\",\"lastTransitionTime\":\"$(date -u +%Y-%m-%dT%H:%M:%SZ)\"}]}}"
}

# fake PATH [BODY]: the fake's answer to a GET of PATH, or to a POST of BODY, through the API server's proxy to its Service.
fake() {
  local url=/api/v1/namespaces/e2e/services/http:fakecma:8080/proxy$1
  if [ $# -gt 1 ]; then
    "${KW[@]}" create --raw "${url}" -f - <<<"$2"
  else
    "${KW[@]}" get --raw "${url}"
  fi
}

# workspace_agent NAME MODEL: make an agent in the fake, as the provider would, and print its ID.
workspace_agent() { fake /v1/agents "$(jq -nc --arg name "$1" --arg model "$2" '{name: $name, model: {id: $model}}')" | jq -er .id; }

# sessions AGENT CONTEXT: the fake's sessions of the agent ID AGENT in the A2A context CONTEXT, a line each: its ID, its
# environment, and live or archived.
sessions() {
  fake "/v1/sessions?agent_id=$1&include_archived=true&limit=100" | jq -r --arg context "$2" '.data[]
    | select(.metadata.a2a_context_id == $context) | "\(.id) \(.environment_id) \(if .archived_at then "archived" else "live" end)"'
}

# sessions_are AGENT CONTEXT LINE: LINE is all that sessions prints: one session, and in that state.
sessions_are() { [ -n "$3" ] && [ "$(sessions "$1" "$2")" = "$3" ]; }

# one_live_session LINES ENVIRONMENT: LINES, what sessions printed, are one session, live, in ENVIRONMENT.
one_live_session() { [[ "$1" =~ ^[^[:space:]]+\ "$2"\ live$ ]]; }

# lacks STRING TEXT...: STRING is not empty and holds no TEXT.
lacks() {
  local string=$1 text
  [ -n "${string}" ] || return 1
  shift
  for text in "$@"; do
    [[ "${string}" != *"${text}"* ]] || return 1
  done
}

# archives: how many archives, of a session or an agent, the fake has been asked for since it started.
archives() { "${K[@]}" -n e2e logs deploy/fakecma | grep -c '/archive"' || true; }

# status NAMESPACE NAME JSONPATH: a field of the ClaudeManagedAgent.
status() { "${KW[@]}" -n "$1" get claudemanagedagent "$2" -o "jsonpath=$3"; }

# condition NAMESPACE NAME FIELD: the Accepted condition's FIELD (status, reason or message).
condition() {
  "${KW[@]}" -n "$1" get claudemanagedagent "$2" -o "jsonpath={.status.conditions[?(@.type==\"Accepted\")].$3}"
}

# refused NAMESPACE NAME REASON TEXT: the ClaudeManagedAgent is not accepted, for REASON, with TEXT in the message, and has
# no URL.
refused() {
  local got
  got=$(status "$1" "$2" '{.status.url}|{range .status.conditions[?(@.type=="Accepted")]}{.status}/{.reason}: {.message}{end}') || return 1
  [[ "${got}" == "|False/$3: "*"$4"* ]]
}

# served_on NAMESPACE NAME AGENT_ID ENVIRONMENT_ID: the ClaudeManagedAgent is served, at its URL, on these two IDs.
served_on() {
  local got
  got=$(status "$1" "$2" '{.status.url} {.status.agentId} {.status.environmentId} {.status.conditions[?(@.type=="Accepted")].status} {.status.conditions[?(@.type=="Ready")].status}') || return 1
  [ "${got}" = "${SERVICE_URL}/$1/$2 $3 $4 True True" ]
}

# within SECONDS DESCRIPTION COMMAND...: run COMMAND until it succeeds, for up to SECONDS; say how long that took, or fail.
within() {
  local bound=$1 what=$2 start=${SECONDS}
  shift 2
  until "$@"; do
    if [ $((SECONDS - start)) -ge "${bound}" ]; then
      echo "FAIL: ${what} (not within ${bound}s)" >&2
      exit 1
    fi
    sleep 1
  done
  echo "ok: ${what} ($((SECONDS - start))s, bound ${bound}s)"
}

# counts STATE N: the add-on, which counts in memory, has N ClaudeManagedAgents in STATE. A status may be the last pod's word;
# this is the pod's that runs.
counts() {
  local metrics
  metrics=$("${KW[@]}" get --raw /api/v1/namespaces/agent-kourier/services/http:agent-kourier-cma:8090/proxy/metrics) || return 1
  grep -qxF "agentkourier_cma_agents{state=\"$1\"} $2" <<<"${metrics}"
}

# serves_provider: the API server serves the provider's kinds. kubectl wait --for=condition=Established would fail on a CRD so
# new that its status has no conditions.
serves_provider() { "${KW[@]}" get "agents.${PROVIDER},environments.${PROVIDER}" --all-namespaces -o name >/dev/null 2>&1; }

# may_list yes|no: whether the API server lets the add-on's ServiceAccount list the provider's Agents in every namespace.
may_list() {
  [ "$("${KW[@]}" auth can-i list "agents.${PROVIDER}" --all-namespaces --as=system:serviceaccount:agent-kourier:agent-kourier-cma 2>/dev/null)" = "$1" ]
}

# restart_addon: restart the add-on, which then goes by its store and what it reads, and wait until it serves.
restart_addon() {
  "${K[@]}" -n agent-kourier rollout restart deploy/agent-kourier-cma >/dev/null
  "${K[@]}" -n agent-kourier rollout status deploy/agent-kourier-cma --timeout=180s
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
  "${K[@]}" -n e2e logs job/cma-probe | tee "${scratch}/probe.log" || true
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

echo "==> reset: no ClaudeManagedAgent, no provider CRD and no store left from a run before"
for ns in agent-kourier e2e team-a team-b; do
  "${K[@]}" create namespace "${ns}" --dry-run=client -o yaml | "${K[@]}" apply -f - >/dev/null
done
if [ -n "$("${K[@]}" get crd claudemanagedagents.cma.agentkourier.dev --ignore-not-found -o name)" ]; then
  for ns in team-a team-b; do
    "${K[@]}" -n "${ns}" delete claudemanagedagents --all --wait=true --timeout=60s >/dev/null
  done
fi
"${K[@]}" delete crd "${PROVIDER_CRDS[@]}" --ignore-not-found --wait=true --timeout=60s >/dev/null
# The add-on's Deployment and its store's volume, which the upgrade of step 1 makes again.
"${K[@]}" -n agent-kourier delete deploy/agent-kourier-cma pvc/agent-kourier-cma-data --ignore-not-found --cascade=foreground --wait=true --timeout=120s >/dev/null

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

echo "==> 11. team-a references an Agent and an Environment, and the provider's kinds are not installed"
assert "the provider's CRDs are not installed" is_empty "$("${K[@]}" get crd "${PROVIDER_CRDS[@]}" --ignore-not-found -o name)"
referencing team-a oncall 'environmentRef: {name: oncall}' "$(digest "${CALLER_TOKEN_A}")"
within "${STATUS_WAIT_SECONDS}" "oncall is ReferenceNotReady: the provider's kinds are not installed" \
  refused team-a oncall ReferenceNotReady "the provider's kinds are not installed"
probe references-refused "${CONTEXT_DEPLOYS}"
deploys_session=$(sessions agent_kindTeamB "${CONTEXT_DEPLOYS}")
assert "deploys has one live session in its context (${deploys_session:-none})" one_live_session "${deploys_session}" env_kindTeamB

echo "==> 12. the provider's CRDs, and team-a's Agent and Environment: oncall is served, with no restart of the add-on"
"${K[@]}" apply --server-side -f "${HERE}/provider-crds/managedagents.anthropic.m.agentkourier.dev_agents.yaml" \
  -f "${HERE}/provider-crds/managedagents.anthropic.m.agentkourier.dev_environments.yaml" >/dev/null
within 30 "the API server serves the provider's kinds" serves_provider
first_id=$(workspace_agent oncall claude-kind-model)
managed team-a Agent oncall "${first_id}"
managed team-a Environment oncall env_kindCrossplane
within "${REFERENCE_WAIT_SECONDS}" "oncall is served on the IDs its references carry (${first_id}, env_kindCrossplane)" \
  served_on team-a oncall "${first_id}" env_kindCrossplane
assert "the add-on's pod is still the same one" [ "$(addon_pod)" = "${pod_before}" ]
probe reference "${CONTEXT_ONCALL}"
first_session=$(sessions "${first_id}" "${CONTEXT_ONCALL}")
assert "the turn ran in one session, on that agent and environment (${first_session:-none})" one_live_session "${first_session}" env_kindCrossplane

echo "==> 13. the Agent's external name changes: oncall moves to the new ID"
second_id=$(workspace_agent oncall-replacement claude-kind-model)
"${K[@]}" -n team-a annotate "agents.${PROVIDER}/oncall" "crossplane.io/external-name=${second_id}" --overwrite >/dev/null
within "${STATUS_WAIT_SECONDS}" "oncall is served on the new ID (${second_id})" served_on team-a oncall "${second_id}" env_kindCrossplane
within "${STATUS_WAIT_SECONDS}" "its session on the old ID is archived" sessions_are "${first_id}" "${CONTEXT_ONCALL}" "${first_session% live} archived"
probe reference "${CONTEXT_ONCALL}"
oncall_session=$(sessions "${second_id}" "${CONTEXT_ONCALL}")
assert "its context goes on in one session on the new ID (${oncall_session:-none})" one_live_session "${oncall_session}" env_kindCrossplane
assert "the add-on's pod is still the same one" [ "$(addon_pod)" = "${pod_before}" ]

echo "==> 14. team-b puts team-a's agent ID on an Agent of its own; the ID stays team-a's, across a restart of the add-on too"
managed team-b Agent copycat "${second_id}"
referencing team-b copycat 'environmentRef: {name: copycat}' "$(digest "${CALLER_TOKEN_B}")"
within "${STATUS_WAIT_SECONDS}" "copycat is refused with IDNotAllowed for an Environment of its own namespace" \
  refused team-b copycat IDNotAllowed "does not let this namespace reference its own Environments (spec.environmentRef)."
referencing team-b copycat 'environmentId: env_kindTeamB' "$(digest "${CALLER_TOKEN_B}")"
within "${STATUS_WAIT_SECONDS}" "copycat is refused with IDClaimed" refused team-b copycat IDClaimed "does not hold the ID of the object named by spec.agentRef"
message=$(condition team-b copycat message)
assert "the message names neither the ID nor the namespace that holds it" lacks "${message}" "${second_id}" team-a
probe reference-claimed "${CONTEXT_ONCALL}" "${CONTEXT_DEPLOYS}"
restart_addon
within "${STATUS_WAIT_SECONDS}" "the restarted add-on counts copycat as claimed by another" counts id_claimed 1
within "${STATUS_WAIT_SECONDS}" "the restarted add-on serves the two others" counts served 2
assert "copycat is still refused with IDClaimed" refused team-b copycat IDClaimed "does not hold the ID of the object named by spec.agentRef"
assert "oncall is still served on its ID" served_on team-a oncall "${second_id}" env_kindCrossplane
probe reference-claimed "${CONTEXT_ONCALL}" "${CONTEXT_DEPLOYS}"
oncall_task=$(sed -n 's/^answer: //p' "${scratch}/probe.log" | jq -er .result.task.id)
assert "oncall is in the session it had before the restart" sessions_are "${second_id}" "${CONTEXT_ONCALL}" "${oncall_session}"
pod_before=$(addon_pod)

echo "==> 15. team-a references an agent on a model its allowlist entry does not list; a helm upgrade lists it"
analyst_id=$(workspace_agent analyst claude-kind-large)
managed team-a Agent analyst "${analyst_id}"
referencing team-a analyst 'environmentRef: {name: oncall}' "$(digest "${CALLER_TOKEN_A}")"
within "${STATUS_WAIT_SECONDS}" "analyst is refused with IDNotAllowed for its model" \
  refused team-a analyst IDNotAllowed "spec.agentRef: its model is not in agentReferences.models."
probe reference-unlisted "${CONTEXT_ONCALL}"
helm_install_agentkourier "${RELEASE}" "${HERE}/values.yaml" -f "${HERE}/allow-team-b-values.yaml" -f "${HERE}/widen-references-values.yaml"
within "${ALLOW_WAIT_SECONDS}" "analyst is served once its model is listed" served_on team-a analyst "${analyst_id}" env_kindCrossplane
assert "the add-on's pod is still the same one" [ "$(addon_pod)" = "${pod_before}" ]
probe reference-listed "${CONTEXT_ANALYST}"
analyst_session=$(sessions "${analyst_id}" "${CONTEXT_ANALYST}")
assert "the turn ran in one session, on that agent and environment (${analyst_session:-none})" one_live_session "${analyst_session}" env_kindCrossplane

echo "==> 16. the add-on restarts without the right to read the provider's kinds: nothing is let go of, and all is back with the right"
role=$("${K[@]}" get clusterrole -l "${ADDON_PODS}" -o name)
rules=$("${K[@]}" get "${role}" -o json | jq -c .rules)
rule=$(jq -er --arg group "${PROVIDER}" '[.[].apiGroups == [$group]] | index(true)' <<<"${rules}")
archives_before=$(archives)
assert "the fake's log shows the archives it was asked for (${archives_before})" [ "${archives_before}" -gt 0 ]
# The rule is patched in the cluster, and not in the chart. A run that fails here leaves it out: the next one's helm upgrade
# puts it back.
"${K[@]}" patch "${role}" --type=json -p "[{\"op\":\"remove\",\"path\":\"/rules/${rule}\"}]" >/dev/null
within 30 "the API server denies the add-on the provider's kinds" may_list no
restart_addon
for name in oncall analyst; do
  within "${STATUS_WAIT_SECONDS}" "${name} is ReferenceNotReady: the provider's kinds are denied" \
    refused team-a "${name}" ReferenceNotReady "the API server denies the add-on the right to read the provider's kinds"
done
probe references-refused "${CONTEXT_DEPLOYS}"
assert "oncall's session is not archived" sessions_are "${second_id}" "${CONTEXT_ONCALL}" "${oncall_session}"
assert "analyst's session is not archived" sessions_are "${analyst_id}" "${CONTEXT_ANALYST}" "${analyst_session}"
assert "the fake was asked for no archive since" [ "$(archives)" = "${archives_before}" ]
pod_before=$(addon_pod)
"${K[@]}" patch "${role}" --type=json -p "[{\"op\":\"add\",\"path\":\"/rules/${rule}\",\"value\":$(jq -c ".[${rule}]" <<<"${rules}")}]" >/dev/null
within 30 "the API server lets the add-on read the provider's kinds again" may_list yes
within "${REFERENCE_WAIT_SECONDS}" "oncall is served again" served_on team-a oncall "${second_id}" env_kindCrossplane
within "${STATUS_WAIT_SECONDS}" "analyst is served again" served_on team-a analyst "${analyst_id}" env_kindCrossplane
within "${STATUS_WAIT_SECONDS}" "copycat is refused with IDClaimed again" refused team-b copycat IDClaimed "spec.agentRef"
assert "the add-on's pod is still the same one" [ "$(addon_pod)" = "${pod_before}" ]
probe references-back "${CONTEXT_ONCALL}" "${CONTEXT_ANALYST}" "${oncall_task}"
assert "oncall answered in the session it had" sessions_are "${second_id}" "${CONTEXT_ONCALL}" "${oncall_session}"
assert "analyst answered in the session it had" sessions_are "${analyst_id}" "${CONTEXT_ANALYST}" "${analyst_session}"
assert "the fake was asked for no archive still" [ "$(archives)" = "${archives_before}" ]

echo "==> 17. the provider's CRDs are deleted: the references are refused, and deploys goes on"
"${K[@]}" delete crd "${PROVIDER_CRDS[@]}" --wait=true --timeout=60s >/dev/null
for name in team-a/oncall team-a/analyst team-b/copycat; do
  within "${REFERENCE_WAIT_SECONDS}" "${name} is ReferenceNotReady: the provider's kinds are not installed" \
    refused "${name%/*}" "${name#*/}" ReferenceNotReady "the provider's kinds are not installed"
done
probe references-refused "${CONTEXT_DEPLOYS}"
within "${STATUS_WAIT_SECONDS}" "oncall's session is archived, as of any agent removed" sessions_are "${second_id}" "${CONTEXT_ONCALL}" "${oncall_session% live} archived"
within "${STATUS_WAIT_SECONDS}" "analyst's session is archived" sessions_are "${analyst_id}" "${CONTEXT_ANALYST}" "${analyst_session% live} archived"
assert "deploys is in the one session it has had since step 11" sessions_are agent_kindTeamB "${CONTEXT_DEPLOYS}" "${deploys_session}"
assert "the add-on's pod is still the same one, with no restart" [ "$(addon_pod)" = "${pod_before}" ]
"${K[@]}" -n agent-kourier wait --for=condition=Ready pod -l "${ADDON_PODS}" --timeout=10s >/dev/null

echo "CMA tier: every step passed in ${SECONDS}s (context ${CTX}); the cluster stays up: make e2e-cma-down deletes it"
