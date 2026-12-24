#!/bin/sh
# probe.sh PHASE: the CMA tier's in-cluster checks (hack/kind/cma/run.sh runs it as the Job cma-probe in namespace e2e,
# on lib.sh's CURL_IMAGE, from the ConfigMap cma-probe). It calls the CMA add-on as Agent Kourier would, through its
# Service, at each team's agent path, with the team's caller token from the Secret cma-callers (CALLER_TOKEN_A and
# CALLER_TOKEN_B). A token goes to curl in a header file, never on an argument list, and is never printed.
#
# PHASE is the state run.sh has set up:
#   team-a                              team-a's agent served, team-b's not allowlisted
#   both                                team-b allowlisted too
#   defined AGENT OWNER INSTALL         team-a's defined agent served on AGENT, at its first version
#   defined-edited AGENT                its prompt changed: AGENT at its second version
#   team-a-gone                         team-a's referenced agent deleted
#   defined-gone AGENT DELETED_AT       team-a's defined agent deleted at DELETED_AT (epoch seconds, the kind node's
#                                       clock): AGENT archived at least the sweep gap after it
# and, with ClaudeManagedAgents that reference the provider's objects, each message in the A2A context named, so that
# run.sh finds its session in the fake:
#   reference CONTEXT                   team-a's oncall served by its references
#   reference-claimed CONTEXT LITERAL   team-b's copycat, on an ID team-a holds, refused; oncall served, and team-b's deploys,
#                                       which names its IDs literally, in the context LITERAL
#   reference-unlisted CONTEXT          team-a's analyst, on a model not listed, refused; oncall served
#   reference-listed ANALYST            analyst served in the context ANALYST, its model listed since
#   references-refused LITERAL          none of the three served; deploys served in the context LITERAL
#   references-back CONTEXT ANALYST TASK
#                                       oncall and analyst served again; oncall still knows its task TASK from before
# Prints "ok: ..." per check, or "FAIL: ..." and exits 1.
set -eu

LEGACY=http://agent-kourier-cma.agent-kourier.svc:8090/a2a
BASE=${LEGACY}/agents
A=${BASE}/team-a/triage
B=${BASE}/team-b/deploys
D=${BASE}/team-a/reviewer
ONCALL=${BASE}/team-a/oncall
ANALYST=${BASE}/team-a/analyst
COPYCAT=${BASE}/team-b/copycat
CARD=/.well-known/agent-card.json
# The fake Managed Agents API's listing of the sessions not archived, at most 100, newest first.
FAKE_SESSIONS='http://fakecma.e2e.svc.cluster.local:8080/v1/sessions?limit=100'
# The fake's agents, by ID: GET answers the agent, archived or not.
FAKE_AGENTS=http://fakecma.e2e.svc.cluster.local:8080/v1/agents
# How long a check may take to come true: a change reaches the add-on through its informer, so a path may lag the status
# run.sh waited for by a moment.
SETTLE=60
# How long an archive may take after the delete: the sweep gap (60 seconds, which no setting changes), the leader's loop
# tick (10 seconds), and room to spare.
ARCHIVE_SETTLE=${ARCHIVE_SETTLE:-180}

umask 077
printf 'Authorization: Bearer %s\n' "${CALLER_TOKEN_A}" >/tmp/auth-a
printf 'Authorization: Bearer %s\n' "${CALLER_TOKEN_B}" >/tmp/auth-b
printf 'X-Probe: no-token\n' >/tmp/auth-none
seq=0

fail() {
  echo "FAIL: $*" >&2
  exit 1
}

# get AUTH URL: the status of a GET with the header file AUTH; the body is in /tmp/body.
get() { curl -s -m 15 -o /tmp/body -w '%{http_code}' -H @"$1" "$2" || true; }

# call AUTH URL METHOD PARAMS: the status of the A2A call METHOD with PARAMS (JSON), with the header file AUTH; the body is
# in /tmp/body. It names the protocol version, as Agent Kourier's client does.
call() {
  curl -s -m 60 -o /tmp/body -w '%{http_code}' -H @"$1" -H 'Content-Type: application/json' -H 'A2A-Version: 1.0' \
    -d "{\"jsonrpc\":\"2.0\",\"id\":\"${seq}\",\"method\":\"$3\",\"params\":$4}" "$2" || true
}

# send AUTH URL TEXT [CONTEXT]: call with an A2A SendMessage of TEXT, in the context CONTEXT, or in a new one.
send() {
  seq=$((seq + 1))
  call "$1" "$2" SendMessage "{\"message\":{\"messageId\":\"probe-$(date +%s)-$$-${seq}\",${4:+\"contextId\":\"$4\",}\"role\":\"ROLE_USER\",\"parts\":[{\"text\":\"$3\"}]}}"
}

# eventually DESCRIPTION COMMAND...: run COMMAND until it succeeds, for up to SETTLE seconds; then say ok, or fail with
# the last status and the start of the last body.
eventually() {
  what=$1
  shift
  deadline=$(($(date +%s) + ${WITHIN:-${SETTLE}}))
  until "$@"; do
    if [ "$(date +%s)" -ge "${deadline}" ]; then
      fail "${what} (last status ${last:-none}, body: $(head -c 300 /tmp/body 2>/dev/null))"
    fi
    sleep 2
  done
  echo "ok: ${what}"
}

# status_is WANT AUTH URL: a GET answers WANT.
status_is() {
  last=$(get "$2" "$3")
  [ "${last}" = "$1" ]
}

# send_status_is WANT AUTH URL: a SendMessage answers WANT.
send_status_is() {
  last=$(send "$2" "$3" "refused")
  [ "${last}" = "$1" ]
}

# only_team_b_sessions: the fake holds sessions of team-b's CMA agent, and none of team-a's that is not archived.
only_team_b_sessions() {
  last=$(get /tmp/auth-none "${FAKE_SESSIONS}")
  [ "${last}" = 200 ] && grep -qF '"agent_kindTeamB"' /tmp/body && ! grep -qF '"agent_kindTeamA"' /tmp/body
}

# card_names AUTH URL: the agent card at URL answers 200 and names URL.
card_names() {
  last=$(get "$1" "$2${CARD}")
  [ "${last}" = 200 ] && grep -qF "\"$2\"" /tmp/body
}

# replies AUTH URL TEXT [CONTEXT]: a SendMessage of TEXT answers 200 with the fake agent's echo of it, in a completed task.
replies() {
  last=$(send "$1" "$2" "$3" "${4:-}")
  [ "${last}" = 200 ] && grep -qF "echo: $3" /tmp/body && grep -qF 'TASK_STATE_COMPLETED' /tmp/body
}

# knows_task AUTH URL TASK: a GetTask of TASK answers 200 with a completed task.
knows_task() {
  last=$(call "$1" "$2" GetTask "{\"id\":\"$3\"}")
  [ "${last}" = 200 ] && grep -qF "\"$3\"" /tmp/body && grep -qF 'TASK_STATE_COMPLETED' /tmp/body
}

# not_served NAME AUTH URL: a message to URL and its card answer 404, with the agent's own token.
not_served() {
  eventually "$1's path, not served: 404" send_status_is 404 "$2" "$3"
  eventually "$1's card, not served: 404" status_is 404 "$2" "$3${CARD}"
}

# deploys_answers CONTEXT: team-b's deploys, which references nothing, answers in CONTEXT.
deploys_answers() {
  eventually "team-b's deploys, which names its IDs literally, answers in its context" replies /tmp/auth-b "${B}" "team-b beside the references" "$1"
}

# agent_has ID TEXT...: the fake answers 200 for its agent ID, and the body holds every TEXT.
agent_has() {
  id=$1
  shift
  last=$(get /tmp/auth-none "${FAKE_AGENTS}/${id}")
  [ "${last}" = 200 ] || return 1
  for text in "$@"; do
    grep -qF "${text}" /tmp/body || return 1
  done
}

# no_sessions_of AGENT: the fake lists no session of AGENT that is not archived.
no_sessions_of() {
  last=$(get /tmp/auth-none "${FAKE_SESSIONS}")
  [ "${last}" = 200 ] && ! grep -qF "\"$1\"" /tmp/body
}

case "${1:-}" in
  team-a)
    eventually "team-a's card, with team-a's token, names its URL" card_names /tmp/auth-a "${A}"
    eventually "team-a's card without a token: 401" status_is 401 /tmp/auth-none "${A}${CARD}"
    eventually "team-a's card with team-b's token: 401" status_is 401 /tmp/auth-b "${A}${CARD}"
    eventually "a message to team-a with team-a's token gets the fake agent's reply" replies /tmp/auth-a "${A}" "hello from team-a"
    eventually "a message to team-a with team-b's token: 401" send_status_is 401 /tmp/auth-b "${A}"
    eventually "team-b's path, not allowlisted: 404" send_status_is 404 /tmp/auth-b "${B}"
    eventually "team-b's card, not allowlisted: 404" status_is 404 /tmp/auth-b "${B}${CARD}"
    eventually "/a2a, with no single agent: 404" send_status_is 404 /tmp/auth-a "${LEGACY}"
    eventually "/a2a's card, with no single agent: 404" status_is 404 /tmp/auth-a "${LEGACY}${CARD}"
    ;;
  both)
    eventually "team-b's card, with team-b's token, names its URL" card_names /tmp/auth-b "${B}"
    eventually "a message to team-b with team-b's token gets the fake agent's reply" replies /tmp/auth-b "${B}" "hello from team-b"
    eventually "a message to team-b with team-a's token: 401" send_status_is 401 /tmp/auth-a "${B}"
    eventually "team-a still answers team-a" replies /tmp/auth-a "${A}" "team-a again"
    ;;
  team-a-gone)
    eventually "team-a's path, its agent deleted: 404" send_status_is 404 /tmp/auth-a "${A}"
    eventually "team-a's card, its agent deleted: 404" status_is 404 /tmp/auth-a "${A}${CARD}"
    eventually "team-a's sessions are archived in the fake, and team-b's are not" only_team_b_sessions
    eventually "team-b still answers team-b" replies /tmp/auth-b "${B}" "team-b after team-a left"
    ;;
  defined)
    [ -n "${2:-}" ] && [ -n "${3:-}" ] && [ -n "${4:-}" ] || fail "usage: probe.sh defined AGENT OWNER INSTALL"
    eventually "the defined agent's card, with team-a's token, names its URL" card_names /tmp/auth-a "${D}"
    eventually "the defined agent's card with team-b's token: 401" status_is 401 /tmp/auth-b "${D}${CARD}"
    eventually "the fake holds agent $2 at version 1, tagged with its owner and the install, not archived" \
      agent_has "$2" '"version":1,' "\"kourier_owner\":\"$3\"" "\"kourier_install\":\"$4\"" '"archived_at":null' \
      '"system":"You triage team-a'"'"'s alerts."'
    eventually "a message to the defined agent with team-a's token gets the fake agent's reply" replies /tmp/auth-a "${D}" "hello from the defined agent"
    eventually "team-a's referenced agent still answers" replies /tmp/auth-a "${A}" "team-a beside its defined agent"
    ;;
  defined-edited)
    [ -n "${2:-}" ] || fail "usage: probe.sh defined-edited AGENT"
    eventually "the fake holds agent $2 at version 2, with the new prompt" \
      agent_has "$2" '"version":2,' '"system":"You triage team-a'"'"'s alerts, and page no one."'
    eventually "the defined agent still answers on the same agent" replies /tmp/auth-a "${D}" "after the edit"
    ;;
  defined-gone)
    [ -n "${2:-}" ] && [ -n "${3:-}" ] || fail "usage: probe.sh defined-gone AGENT DELETED_AT (seconds since the epoch)"
    start=$(date +%s)
    eventually "the defined agent's path, its resource deleted: 404" send_status_is 404 /tmp/auth-a "${D}"
    eventually "the defined agent's sessions are archived in the fake" no_sessions_of "$2"
    # Within the sweep gap of the delete the agent is still there: one sweep alone never archives.
    agent_has "$2" '"archived_at":null' || fail "agent $2 is archived $(($(date +%s) - start))s into the probe, within the sweep gap"
    echo "ok: agent $2 is not archived $(($(date +%s) - start))s into the probe"
    WITHIN=${ARCHIVE_SETTLE} eventually "the fake's agent $2 is archived after the sweep gap" agent_has "$2" '"archived_at":"'
    echo "ok: archived $(($(date +%s) - start))s into the probe"
    # archived_at, to the second, against the delete time from the kind node's clock: the fake's pod reads the same one.
    agent_has "$2" '"archived_at":"' || fail "agent $2 is no longer archived"
    at=$(sed -n 's/.*"archived_at":"\([0-9-]*\)T\([0-9:]*\)[^"]*".*/\1 \2/p' /tmp/body)
    archived=$(date -u -d "${at}" +%s) || fail "agent $2 has an archived_at this probe cannot read: ${at}"
    [ $((archived - $3)) -ge 60 ] || fail "agent $2 was archived $((archived - $3))s after its resource's delete, within the 60s sweep gap"
    echo "ok: agent $2 was archived $((archived - $3))s after its resource's delete (sweep gap 60s)"
    eventually "team-b still answers team-b" replies /tmp/auth-b "${B}" "team-b after the defined agent left"
    ;;
  reference)
    [ -n "${2:-}" ] || fail "usage: probe.sh reference CONTEXT"
    eventually "oncall's card, with team-a's token, names its URL" card_names /tmp/auth-a "${ONCALL}"
    eventually "oncall's card with team-b's token: 401" status_is 401 /tmp/auth-b "${ONCALL}${CARD}"
    eventually "a message to oncall gets the fake agent's reply" replies /tmp/auth-a "${ONCALL}" "hello from the referenced agent" "$2"
    ;;
  reference-claimed)
    [ -n "${2:-}" ] && [ -n "${3:-}" ] || fail "usage: probe.sh reference-claimed CONTEXT LITERAL"
    not_served "team-b's copycat" /tmp/auth-b "${COPYCAT}"
    deploys_answers "$3"
    eventually "oncall, whose namespace holds the ID, still answers" replies /tmp/auth-a "${ONCALL}" "still team-a's" "$2"
    # run.sh reads the task's ID in it, for references-back. It holds no token.
    echo "answer: $(cat /tmp/body)"
    ;;
  reference-unlisted)
    [ -n "${2:-}" ] || fail "usage: probe.sh reference-unlisted CONTEXT"
    not_served "team-a's analyst" /tmp/auth-a "${ANALYST}"
    eventually "oncall, on a listed model, still answers" replies /tmp/auth-a "${ONCALL}" "oncall beside the refused analyst" "$2"
    ;;
  reference-listed)
    [ -n "${2:-}" ] || fail "usage: probe.sh reference-listed ANALYST"
    eventually "analyst's card, with team-a's token, names its URL" card_names /tmp/auth-a "${ANALYST}"
    eventually "a message to analyst gets the fake agent's reply" replies /tmp/auth-a "${ANALYST}" "hello from the analyst" "$2"
    ;;
  references-refused)
    [ -n "${2:-}" ] || fail "usage: probe.sh references-refused LITERAL"
    not_served "team-a's oncall" /tmp/auth-a "${ONCALL}"
    not_served "team-a's analyst" /tmp/auth-a "${ANALYST}"
    not_served "team-b's copycat" /tmp/auth-b "${COPYCAT}"
    deploys_answers "$2"
    ;;
  references-back)
    [ -n "${2:-}" ] && [ -n "${3:-}" ] && [ -n "${4:-}" ] || fail "usage: probe.sh references-back CONTEXT ANALYST TASK"
    eventually "oncall still knows its task from before" knows_task /tmp/auth-a "${ONCALL}" "$4"
    eventually "oncall answers again in its context" replies /tmp/auth-a "${ONCALL}" "oncall again" "$2"
    eventually "analyst answers again in its context" replies /tmp/auth-a "${ANALYST}" "analyst again" "$3"
    ;;
  *) fail "usage: probe.sh PHASE [ARGUMENT...]; the phases are at the top of this file" ;;
esac
