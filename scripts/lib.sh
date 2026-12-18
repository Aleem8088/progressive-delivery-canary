#!/usr/bin/env bash
# Shared settings and helpers for the scripts in this folder. Source it.

# Versions of the platform pieces. Bump them here (and in CI, which calls
# these same scripts).
KPS_CHART_VERSION="${KPS_CHART_VERSION:-96.8.1}"
ROLLOUTS_CHART_VERSION="${ROLLOUTS_CHART_VERSION:-2.44.1}"

CLUSTER_NAME="${CLUSTER_NAME:-canary}"
APP_NS="${APP_NS:-demo}"
RELEASE="${RELEASE:-canary-demo}"
IMAGE_REPO="${IMAGE_REPO:-canary-demo}"
VERSIONS=(1.0.0 2.0.0 3.0.0)

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
KIND="${KIND:-kind}"

log() { printf '\n==> %s\n' "$*" >&2; }
info() { printf '    %s\n' "$*" >&2; }
die() { printf '\nFAIL: %s\n' "$*" >&2; exit 1; }

require() {
  local missing=0
  for bin in "$@"; do
    if ! command -v "$bin" >/dev/null 2>&1; then
      printf 'missing required tool: %s\n' "$bin" >&2
      missing=1
    fi
  done
  [[ $missing -eq 0 ]] || exit 1
}

# rollout_field <jsonpath> prints a field of the Rollout, or nothing.
rollout_field() {
  kubectl -n "$APP_NS" get rollout "$RELEASE" -o "jsonpath=$1" 2>/dev/null || true
}
