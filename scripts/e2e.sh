#!/usr/bin/env bash
# End-to-end test of the canary pipeline on a cluster that already has the
# platform installed (scripts/install-platform.sh) and the images loaded
# (scripts/build-image.sh).
#
#   1. v1 is deployed fresh and becomes stable.
#   2. v2 (good) is rolled out; the test asserts every step ran, the
#      background analysis passed, and v2 became stable.
#   3. v3 (bad) is rolled out; the test asserts the analysis failed, the
#      rollout aborted, the canary pods are gone and v2 is still serving.
#   4. The desired state is reverted to v2; the test asserts the Rollout
#      goes Healthy on the existing stable pods.
#
# On failure it dumps diagnostics (scripts/diagnostics.sh).
set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
require helm kubectl

PROMOTE_TIMEOUT="${PROMOTE_TIMEOUT:-600}"
ABORT_TIMEOUT="${ABORT_TIMEOUT:-420}"
POLL=5
SVC_URL="http://$RELEASE.$APP_NS.svc.cluster.local/"

on_exit() {
  local rc=$?
  if [[ $rc -ne 0 ]]; then
    "$REPO_ROOT/scripts/diagnostics.sh" || true
  fi
  exit "$rc"
}
trap on_exit EXIT

status_line() {
  printf 'phase=%-12s stepIndex=%s updatedReplicas=%s stableRS=%s currentPodHash=%s' \
    "$(rollout_field '{.status.phase}')" \
    "$(rollout_field '{.status.currentStepIndex}')" \
    "$(rollout_field '{.status.updatedReplicas}')" \
    "$(rollout_field '{.status.stableRS}')" \
    "$(rollout_field '{.status.currentPodHash}')"
}

# wait_for_new_hash <old-hash>: echo the new pod template hash once the
# controller has picked up a spec change.
wait_for_new_hash() {
  local old="$1" deadline=$((SECONDS + 90)) h
  while ((SECONDS < deadline)); do
    h="$(rollout_field '{.status.currentPodHash}')"
    if [[ -n "$h" && "$h" != "$old" ]]; then
      echo "$h"
      return 0
    fi
    sleep 2
  done
  die "rollout did not pick up the new revision within 90s"
}

# wait_until <description> <timeout-seconds> <success-check> [<fail-check>]
# Polls the check functions; prints progress while waiting.
wait_until() {
  local what="$1" timeout="$2" ok="$3" bad="${4:-}"
  local start=$SECONDS deadline=$((SECONDS + timeout)) last=0
  while ((SECONDS < deadline)); do
    if "$ok"; then
      info "$what after $((SECONDS - start))s: $(status_line)"
      return 0
    fi
    if [[ -n "$bad" ]] && "$bad"; then
      die "while waiting for $what: $(status_line); message: $(rollout_field '{.status.message}')"
    fi
    if ((SECONDS - last >= 20)); then
      info "$(status_line)"
      last=$SECONDS
    fi
    sleep "$POLL"
  done
  die "timed out after ${timeout}s waiting for $what: $(status_line)"
}

# analysis_phases <pod-hash>: phases of the AnalysisRuns created for a revision.
analysis_phases() {
  kubectl -n "$APP_NS" get analysisrun -l "rollouts-pod-template-hash=$1" \
    -o jsonpath='{range .items[*]}{.status.phase}{"\n"}{end}'
}

# analysis_report <pod-hash>: last measured value per metric.
analysis_report() {
  kubectl -n "$APP_NS" get analysisrun -l "rollouts-pod-template-hash=$1" \
    -o jsonpath='{range .items[*]}{range .status.metricResults[*]}{"    "}{.name}{": "}{.phase}{" (successful="}{.successful}{" failed="}{.failed}{" inconclusive="}{.inconclusive}{", last value "}{.measurements[-1:].value}{")\n"}{end}{end}'
}

probe_expect() {
  kubectl -n "$APP_NS" exec deploy/loadgen -- \
    /loadgen probe -url "$SVC_URL" -n 60 -expect-version "$1"
}

# pods_with_hash <pod-hash>: pods of a revision that still exist, including
# ones that are terminating (they keep serving during the drain delay).
pods_with_hash() {
  kubectl -n "$APP_NS" get pods -l "rollouts-pod-template-hash=$1" \
    --field-selector=status.phase!=Succeeded,status.phase!=Failed \
    -o name 2>/dev/null | wc -l | tr -d ' '
}

# ---------------------------------------------------------------------------
log "resetting namespace $APP_NS"
helm uninstall "$RELEASE" -n "$APP_NS" --wait >/dev/null 2>&1 || true
kubectl delete namespace "$APP_NS" --wait=true --ignore-not-found >/dev/null
kubectl create namespace "$APP_NS" >/dev/null

# --- v1 --------------------------------------------------------------------
"$REPO_ROOT/scripts/deploy.sh" v1
is_healthy() { [[ "$(rollout_field '{.status.phase}')" == "Healthy" ]]; }
wait_until "v1 Healthy" 240 is_healthy
H1="$(rollout_field '{.status.stableRS}')"
[[ -n "$H1" ]] || die "no stableRS after v1"
info "v1 stable hash: $H1"

log "starting the in-cluster load generator"
kubectl -n "$APP_NS" apply -f "$REPO_ROOT/deploy/kind/loadgen.yaml"
kubectl -n "$APP_NS" rollout status deployment/loadgen --timeout=120s
probe_expect 1.0.0 >/dev/null
info "probe: all responses from 1.0.0"

# --- v2: good build, must be promoted ---------------------------------------
"$REPO_ROOT/scripts/deploy.sh" v2
H2="$(wait_for_new_hash "$H1")"
info "v2 canary hash: $H2"

v2_promoted() {
  [[ "$(rollout_field '{.status.phase}')" == "Healthy" && "$(rollout_field '{.status.stableRS}')" == "$H2" ]]
}
rollout_degraded() { [[ "$(rollout_field '{.status.phase}')" == "Degraded" ]]; }
log "waiting for v2 to be promoted (timeout ${PROMOTE_TIMEOUT}s)"
wait_until "v2 promoted" "$PROMOTE_TIMEOUT" v2_promoted rollout_degraded

phases="$(analysis_phases "$H2")"
info "v2 analysis runs: $(echo "$phases" | tr '\n' ' ')"
analysis_report "$H2" >&2
[[ -n "$phases" ]] || die "no AnalysisRun was created for v2"
if grep -qv '^Successful$' <<<"$phases"; then
  die "v2 promoted but an AnalysisRun did not succeed: $phases"
fi
# "Healthy" is reported as soon as the old ReplicaSet is scaled to zero, but
# its pods are still draining and can answer for a few seconds. Wait for
# them to be gone before checking who serves.
no_v1_pods() { [[ "$(pods_with_hash "$H1")" == "0" ]]; }
wait_until "v1 pods gone" 120 no_v1_pods
probe_expect 2.0.0 >/dev/null
info "probe: all responses from 2.0.0"

# --- v3: bad build, must abort ---------------------------------------------
"$REPO_ROOT/scripts/deploy.sh" v3
H3="$(wait_for_new_hash "$H2")"
info "v3 canary hash: $H3"

v3_promoted() { [[ "$(rollout_field '{.status.stableRS}')" == "$H3" ]]; }
log "waiting for the v3 rollout to abort (timeout ${ABORT_TIMEOUT}s)"
wait_until "v3 aborted" "$ABORT_TIMEOUT" rollout_degraded v3_promoted

[[ "$(rollout_field '{.status.abort}')" == "true" ]] || die "rollout is Degraded but status.abort is not true"
[[ "$(rollout_field '{.status.stableRS}')" == "$H2" ]] || die "stableRS moved away from v2"
info "abort message: $(rollout_field '{.status.message}')"

phases="$(analysis_phases "$H3")"
info "v3 analysis runs: $(echo "$phases" | tr '\n' ' ')"
analysis_report "$H3" >&2
grep -qx 'Failed' <<<"$phases" || die "expected a Failed AnalysisRun for v3, got: $phases"

no_canary_pods() { [[ "$(pods_with_hash "$H3")" == "0" ]]; }
wait_until "v3 pods scaled away" 120 no_canary_pods

stable_ready() {
  [[ "$(rollout_field '{.status.availableReplicas}')" == "$(rollout_field '{.spec.replicas}')" ]]
}
wait_until "stable back at full strength" 120 stable_ready
probe_expect 2.0.0 >/dev/null
info "probe: all responses from 2.0.0"

# --- recovery: put the desired state back to v2 ----------------------------
# This is the "revert in Git" path from the runbook. The template matches the
# stable ReplicaSet, so the Rollout should go Healthy without a new canary.
"$REPO_ROOT/scripts/deploy.sh" v2
recovered() {
  [[ "$(rollout_field '{.status.phase}')" == "Healthy" &&
     "$(rollout_field '{.status.currentPodHash}')" == "$H2" &&
     "$(rollout_field '{.status.stableRS}')" == "$H2" ]]
}
wait_until "Rollout Healthy on v2 after revert" 120 recovered
probe_expect 2.0.0 >/dev/null

log "PASS: v2 promoted through every step; v3 aborted by analysis and v2 kept serving; revert to v2 went Healthy"
