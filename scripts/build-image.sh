#!/usr/bin/env bash
# Build the image once and load it into kind under the three release tags.
#
# The three "releases" are the same binary. What makes 3.0.0 bad is its
# values file (deploy/kind/releases/v3.yaml), which turns on error and
# latency injection. That keeps the demo honest about what is being tested:
# the rollout machinery, not a contrived code change.
set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
require docker "$KIND"

log "building $IMAGE_REPO:build"
docker build --tag "$IMAGE_REPO:build" "$REPO_ROOT/app"

for v in "${VERSIONS[@]}"; do
  docker tag "$IMAGE_REPO:build" "$IMAGE_REPO:$v"
done

if [[ "${SKIP_KIND_LOAD:-0}" != "1" ]]; then
  log "loading images into kind cluster '$CLUSTER_NAME'"
  for v in "${VERSIONS[@]}"; do
    "$KIND" load docker-image "$IMAGE_REPO:$v" --name "$CLUSTER_NAME"
  done
fi
