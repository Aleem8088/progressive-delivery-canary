#!/usr/bin/env bash
# Create the kind cluster if it does not exist yet.
set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
require "$KIND" kubectl

if "$KIND" get clusters 2>/dev/null | grep -qx "$CLUSTER_NAME"; then
  log "kind cluster '$CLUSTER_NAME' already exists"
else
  log "creating kind cluster '$CLUSTER_NAME'"
  "$KIND" create cluster --name "$CLUSTER_NAME" \
    --config "$REPO_ROOT/deploy/kind/kind-config.yaml" --wait 120s
fi
kubectl config use-context "kind-$CLUSTER_NAME" >/dev/null
kubectl get nodes
