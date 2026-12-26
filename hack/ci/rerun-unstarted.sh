#!/usr/bin/env bash
# Re-run the binary-version legs of a workflow run that GitHub gave no runner. When no hosted runner of a label is free
# GitHub cancels the job, after about 15 minutes in the runs seen in December 2026, and the run fails with no step of the
# leg run (issue 576: macos-26). This re-runs the run's failed jobs, which are those legs and the jobs that need them.
#
# It does so only when every job that neither succeeded nor was skipped is such a leg: a binary that failed its check, or
# any other job that did not succeed, is left for a person. It leaves alone a pull request's run that a newer one
# replaced, whose re-run would cancel the newer one (host-binaries.yml's concurrency group), and stops at MAX_ATTEMPTS.
#
# Usage: rerun-unstarted.sh REPOSITORY RUN_ID
# GH selects the gh binary (default gh); needs jq.
set -euo pipefail

GH=${GH:-gh}

# The attempts a run gets in all, the first included: about two hours when each waits 15 minutes for a runner.
MAX_ATTEMPTS=8

die() {
  printf 'error: %s\n' "$*" >&2
  exit 1
}

leave() {
  printf 'left alone: %s\n' "$*"
  exit 0
}

[ "$#" -eq 2 ] || die "usage: rerun-unstarted.sh REPOSITORY RUN_ID"
[[ $1 =~ ^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$ ]] || die "'$1' is not a repository"
[[ $2 =~ ^[0-9]+$ ]] || die "'$2' is not a run ID"
api=repos/$1/actions
id=$2

run=$("${GH}" api "${api}/runs/${id}")
state=$(jq -r '"\(.status)/\(.conclusion)"' <<<"${run}")
[ "${state}" = completed/failure ] || leave "run ${id} is ${state}, not completed/failure"
attempt=$(jq -er '.run_attempt' <<<"${run}")
[ "${attempt}" -lt "${MAX_ATTEMPTS}" ] || leave "run ${id} has had ${attempt} attempts"

if [ "$(jq -r '.event' <<<"${run}")" = pull_request ]; then
  query=$(jq -er '"workflows/\(.workflow_id)/runs?event=pull_request&branch=\(.head_branch | @uri)&per_page=1"' <<<"${run}")
  newest=$("${GH}" api "${api}/${query}" | jq -r '.workflow_runs[0].id')
  [ "${newest}" = "${id}" ] || leave "run ${newest} replaced run ${id}"
fi

jobs=$("${GH}" api "${api}/runs/${id}/jobs?filter=latest&per_page=100")
jq -e '.total_count <= 100' <<<"${jobs}" >/dev/null || leave "run ${id} has more jobs than were read"
unstarted=$(jq -r '
  [.jobs[] | select(.conclusion != "success" and .conclusion != "skipped")]
  | if length > 0 and all(.[]; (.name | startswith("binary-version (")) and .conclusion == "cancelled"
      and (.runner_id // 0) == 0 and (.steps | length) == 0)
    then map(.name) | join(", ") else "" end' <<<"${jobs}")
[ -n "${unstarted}" ] || leave "run ${id} has a job that failed for another reason than getting no runner"

"${GH}" api --method POST "${api}/runs/${id}/rerun-failed-jobs"
printf 'attempt %s of %s got no runner for %s; started the next\n' "${attempt}" "${MAX_ATTEMPTS}" "${unstarted}"
