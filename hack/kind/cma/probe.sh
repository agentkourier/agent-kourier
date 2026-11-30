#!/bin/sh
# probe.sh PHASE: the CMA tier's in-cluster checks (hack/kind/cma/run.sh runs it as the Job cma-probe in namespace e2e,
# on lib.sh's CURL_IMAGE, from the ConfigMap cma-probe). It calls the CMA add-on as Agent Kourier would, through its
# Service, at each team's agent path, with the team's caller token from the Secret cma-callers (CALLER_TOKEN_A and
# CALLER_TOKEN_B). A token goes to curl in a header file, never on an argument list, and is never printed.
#
# PHASE is the state run.sh has set up:
#   team-a         team-a's agent served, team-b's not allowlisted
#   both           team-b allowlisted too
#   team-a-gone    team-a's agent deleted
# Prints "ok: ..." per check, or "FAIL: ..." and exits 1.
set -eu

LEGACY=http://agent-kourier-cma.agent-kourier.svc:8090/a2a
BASE=${LEGACY}/agents
A=${BASE}/team-a/triage
B=${BASE}/team-b/deploys
CARD=/.well-known/agent-card.json
# The fake Managed Agents API's listing of the sessions not archived, at most 100, newest first.
FAKE_SESSIONS='http://fakecma.e2e.svc.cluster.local:8080/v1/sessions?limit=100'
# How long a check may take to come true: a change reaches the add-on through its informer, so a path may lag the status
# run.sh waited for by a moment.
SETTLE=60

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

# send AUTH URL TEXT: the status of an A2A SendMessage of TEXT, in a new context, with the header file AUTH; the body is
# in /tmp/body. It names the protocol version, as Agent Kourier's client does.
send() {
  seq=$((seq + 1))
  curl -s -m 60 -o /tmp/body -w '%{http_code}' -H @"$1" -H 'Content-Type: application/json' -H 'A2A-Version: 1.0' \
    -d "{\"jsonrpc\":\"2.0\",\"id\":\"${seq}\",\"method\":\"SendMessage\",\"params\":{\"message\":{\"messageId\":\"probe-$(date +%s)-$$-${seq}\",\"role\":\"ROLE_USER\",\"parts\":[{\"text\":\"$3\"}]}}}" \
    "$2" || true
}

# eventually DESCRIPTION COMMAND...: run COMMAND until it succeeds, for up to SETTLE seconds; then say ok, or fail with
# the last status and the start of the last body.
eventually() {
  what=$1
  shift
  deadline=$(($(date +%s) + SETTLE))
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

# replies AUTH URL TEXT: a SendMessage of TEXT answers 200 with the fake agent's echo of it, in a completed task.
replies() {
  last=$(send "$1" "$2" "$3")
  [ "${last}" = 200 ] && grep -qF "echo: $3" /tmp/body && grep -qF 'TASK_STATE_COMPLETED' /tmp/body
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
  *) fail "usage: probe.sh team-a|both|team-a-gone" ;;
esac
