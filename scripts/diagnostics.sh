#!/usr/bin/env bash
# Dump what is needed to debug a failed rollout or e2e run. Safe to run any
# time; every command is best effort.
set -uo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

section() { printf '\n----- %s -----\n' "$*"; }

# prom_query <promql>: instant query against the in-cluster Prometheus, run
# from inside its own pod so no port-forward is needed.
prom_query() {
  local encoded
  encoded="$(printf '%s' "$1" | sed 's/ /%20/g; s/{/%7B/g; s/}/%7D/g; s/"/%22/g; s/=/%3D/g; s/,/%2C/g; s/\[/%5B/g; s/\]/%5D/g; s/~/%7E/g')"
  kubectl -n monitoring exec prometheus-kps-prometheus-0 -c prometheus -- \
    wget -qO- "http://localhost:9090/api/v1/query?query=$encoded"
  echo
}

section "rollout"
kubectl -n "$APP_NS" get rollout "$RELEASE" -o yaml

section "analysis runs"
kubectl -n "$APP_NS" get analysisrun -o wide
kubectl -n "$APP_NS" get analysisrun -o yaml

section "replica sets and pods"
kubectl -n "$APP_NS" get rs,pods -o wide --show-labels

section "events in $APP_NS"
kubectl -n "$APP_NS" get events --sort-by=.lastTimestamp | tail -n 60

section "load generator (last 20 lines)"
kubectl -n "$APP_NS" logs deploy/loadgen --tail=20

section "argo-rollouts controller (last 80 lines)"
kubectl -n argo-rollouts logs deploy/argo-rollouts --tail=80

section "prometheus: scrape health of $APP_NS targets"
prom_query "up{namespace=\"$APP_NS\"}"

section "prometheus: request rate by pod template hash and code"
prom_query "sum by (rollouts_pod_template_hash, code) (rate(http_requests_total{namespace=\"$APP_NS\"}[1m]))"
