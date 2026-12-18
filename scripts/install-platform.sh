#!/usr/bin/env bash
# Install the platform layer the chart depends on: Prometheus (via
# kube-prometheus-stack, trimmed) and the Argo Rollouts controller.
# Both charts come from their projects' OCI registries at pinned versions.
set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
require helm kubectl

log "installing kube-prometheus-stack $KPS_CHART_VERSION"
helm upgrade --install kps \
  oci://ghcr.io/prometheus-community/charts/kube-prometheus-stack \
  --version "$KPS_CHART_VERSION" \
  --namespace monitoring --create-namespace \
  --values "$REPO_ROOT/deploy/platform/kube-prometheus-stack-values.yaml" \
  --wait --timeout 10m

# Installed second so its ServiceMonitor CRD already exists.
log "installing argo-rollouts $ROLLOUTS_CHART_VERSION"
helm upgrade --install argo-rollouts \
  oci://ghcr.io/argoproj/argo-helm/argo-rollouts \
  --version "$ROLLOUTS_CHART_VERSION" \
  --namespace argo-rollouts --create-namespace \
  --values "$REPO_ROOT/deploy/platform/argo-rollouts-values.yaml" \
  --wait --timeout 5m

log "waiting for Prometheus to be ready"
kubectl -n monitoring rollout status statefulset/prometheus-kps-prometheus --timeout=300s
kubectl -n argo-rollouts rollout status deployment/argo-rollouts --timeout=180s
