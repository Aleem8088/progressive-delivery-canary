#!/usr/bin/env bash
# Static checks for the chart and manifests:
#   * helm lint with the default values and with the kind profile
#   * kubeconform (strict) on the rendered chart and the loadgen manifest,
#     including the Argo Rollouts and prometheus-operator CRDs
#   * negative tests: values that must be rejected are rejected
#
# kubeconform runs from its container image unless a local binary is found.
set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
require helm

# Newest release with published schemas in yannh/kubernetes-json-schema at
# the time of writing; the kind node runs a newer Kubernetes.
K8S_VERSION="${K8S_VERSION:-1.34.1}"
KUBECONFORM_IMAGE="ghcr.io/yannh/kubeconform:v0.8.0@sha256:faffaf43f95aa6425306e1ab8d6fcad72acb9049158f38e574c085ea1ec0f64e"
CRD_SCHEMAS='https://raw.githubusercontent.com/datreeio/CRDs-catalog/main/{{.Group}}/{{.ResourceKind}}_{{.ResourceAPIVersion}}.json'
CHART="$REPO_ROOT/charts/canary-demo"
KIND_VALUES="$REPO_ROOT/deploy/kind/canary-demo-values.yaml"

kubeconform() {
  # type -P looks only for a binary on PATH, not this function.
  if type -P kubeconform >/dev/null 2>&1; then
    command kubeconform "$@"
  else
    require docker
    docker run --rm -i "$KUBECONFORM_IMAGE" "$@"
  fi
}

conform() {
  kubeconform -strict -summary -kubernetes-version "$K8S_VERSION" \
    -schema-location default -schema-location "$CRD_SCHEMAS" -
}

log "helm lint"
helm lint --strict "$CHART"
helm lint --strict "$CHART" --values "$KIND_VALUES"
for r in v1 v2 v3; do
  helm lint --strict "$CHART" --values "$KIND_VALUES" --values "$REPO_ROOT/deploy/kind/releases/$r.yaml" >/dev/null
done

log "kubeconform: chart (default values)"
helm template canary-demo "$CHART" --namespace demo | conform

log "kubeconform: chart (kind profile, release v3)"
helm template canary-demo "$CHART" --namespace demo \
  --values "$KIND_VALUES" --values "$REPO_ROOT/deploy/kind/releases/v3.yaml" | conform

log "kubeconform: loadgen manifest"
conform <"$REPO_ROOT/deploy/kind/loadgen.yaml"

log "negative tests: bad values must be rejected"
expect_reject() {
  local why="$1"
  shift
  if helm template canary-demo "$CHART" "$@" >/dev/null 2>&1; then
    die "chart accepted invalid values ($why)"
  fi
  info "rejected: $why"
}
expect_reject "errorRate above 1" --set app.errorRate=1.5
expect_reject "single replica" --set replicaCount=1
expect_reject "startingStep past the last step" --set analysis.startingStep=8
expect_reject "non-http prometheus address" --set analysis.prometheus.address=prometheus:9090
expect_reject "zero success threshold" --set analysis.successRate.threshold=0

log "chart checks passed"
