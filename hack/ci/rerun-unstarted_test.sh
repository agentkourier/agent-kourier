#!/usr/bin/env bash
# Tests for rerun-unstarted.sh. Offline: a fake gh answers the reads from canned JSON and records the writes.
# Run as `hack/ci/rerun-unstarted_test.sh`.
set -euo pipefail

HERE=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
SCRIPT=${HERE}/rerun-unstarted.sh
REPOSITORY=agentkourier/agent-kourier

TMP=$(mktemp -d)
trap 'rm -rf "${TMP}"' EXIT

fake_gh=${TMP}/gh
cat >"${fake_gh}" <<'FAKE'
#!/usr/bin/env bash
set -eu
case "$*" in
  "api repos/agentkourier/agent-kourier/actions/runs/7") cat "${FAKE_DIR}/run.json" ;;
  "api repos/agentkourier/agent-kourier/actions/runs/7/jobs?filter=latest&per_page=100") cat "${FAKE_DIR}/jobs.json" ;;
  "api repos/agentkourier/agent-kourier/actions/workflows/3/runs?event=pull_request&branch=renovate%2Fgo&per_page=1")
    cat "${FAKE_DIR}/newest.json" ;;
  "api --method POST "*) printf '%s\n' "$*" >>"${FAKE_DIR}/writes" ;;
  *) echo "fake gh: unexpected call: $*" >&2; exit 1 ;;
esac
FAKE
chmod 0755 "${fake_gh}"

# The run and the jobs as GitHub reports them when one leg gets no runner: the run failed, the leg is cancelled with no
# step and no runner, and in a release the jobs that need it are skipped.
RUN='{"id":7,"workflow_id":3,"status":"completed","conclusion":"failure","run_attempt":1,"event":"pull_request","head_branch":"renovate/go"}'
JOBS='{"total_count":4,"jobs":[
  {"name":"binaries","conclusion":"success","runner_id":1,"steps":[{}]},
  {"name":"binary-version (darwin_amd64)","conclusion":"success","runner_id":2,"steps":[{}]},
  {"name":"binary-version (darwin_arm64)","conclusion":"cancelled","runner_id":0,"steps":[]},
  {"name":"publish","conclusion":"skipped","runner_id":0,"steps":[]}]}'
RERUN="api --method POST repos/${REPOSITORY}/actions/runs/7/rerun-failed-jobs"

failed=0
# expect DESCRIPTION WANT_WRITES RUN_FILTER JOBS_FILTER [NEWEST_RUN_ID]: the script's writes for RUN and JOBS as the jq
# filters change them.
expect() {
  local dir=${TMP}/case got
  rm -rf "${dir}" && mkdir "${dir}"
  jq "$3" <<<"${RUN}" >"${dir}/run.json"
  jq "$4" <<<"${JOBS}" >"${dir}/jobs.json"
  printf '{"workflow_runs":[{"id":%s}]}\n' "${5:-7}" >"${dir}/newest.json"
  touch "${dir}/writes"
  if ! FAKE_DIR=${dir} GH=${fake_gh} "${SCRIPT}" "${REPOSITORY}" 7 >"${dir}/out" 2>&1; then
    printf 'FAIL: %s: the script failed:\n%s\n' "$1" "$(cat "${dir}/out")" >&2
    failed=1
    return
  fi
  got=$(cat "${dir}/writes")
  if [ "${got}" = "$2" ]; then
    echo "ok: $1"
  else
    printf 'FAIL: %s:\nwant [%s]\ngot  [%s]\n%s\n' "$1" "$2" "${got}" "$(cat "${dir}/out")" >&2
    failed=1
  fi
}

echo "== re-runs"
expect "a leg that got no runner" "${RERUN}" . .
expect "a release's leg, with no look for a newer run" "${RERUN}" '.event="push" | .head_branch="v1.2.3"' . 8
expect "the last attempt but one" "${RERUN}" '.run_attempt=7' .

echo "== leaves alone"
expect "the last attempt" "" '.run_attempt=8' .
expect "a run that was cancelled" "" '.conclusion="cancelled"' .
expect "a run that succeeded" "" '.conclusion="success"' .
expect "a run someone already started again" "" '.status="in_progress" | .conclusion=null' .
expect "a pull request's run that a newer one replaced" "" . . 8
expect "a leg whose binary failed" "" . '.jobs[2] |= (.conclusion="failure" | .runner_id=3 | .steps=[{}])'
expect "a leg without a runner beside one that failed" "" . '.jobs[1].conclusion="failure"'
expect "a leg cancelled after it got a runner" "" . '.jobs[2].runner_id=3'
expect "a leg cancelled after a step" "" . '.jobs[2].steps=[{}]'
expect "another job that got no runner" "" . '.jobs[2].name="publish"'
expect "a failed run with no failed job" "" . '.jobs[2].conclusion="success"'
expect "a run with more jobs than one page" "" . '.total_count=101'

echo "== refusals"
if GH=${fake_gh} FAKE_DIR=${TMP} "${SCRIPT}" "${REPOSITORY}" '7/../8' >/dev/null 2>&1; then
  echo "FAIL: a run ID that is not a number: the script accepted it" >&2
  failed=1
else
  echo "ok: a run ID that is not a number"
fi

[ "${failed}" = 0 ] || exit 1
echo "all rerun-unstarted tests passed"
