#!/usr/bin/env bash
# Deploy one release of the demo: ./scripts/deploy.sh v1|v2|v3
#
# Each release is a values file under deploy/kind/releases/, which is how a
# GitOps repo would express it: a commit that changes the image tag (and here,
# the simulated behaviour). Helm only updates the Rollout spec; Argo Rollouts
# does the progressive part.
set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
require helm kubectl

release="${1:-}"
values="$REPO_ROOT/deploy/kind/releases/$release.yaml"
[[ -n "$release" && -f "$values" ]] || die "usage: $0 v1|v2|v3"

log "deploying $release"
helm upgrade --install "$RELEASE" "$REPO_ROOT/charts/canary-demo" \
  --namespace "$APP_NS" --create-namespace \
  --values "$REPO_ROOT/deploy/kind/canary-demo-values.yaml" \
  --values "$values"
