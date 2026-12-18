# Runbook: a canary rollout aborted

**Symptom:** the `canary-demo` Rollout shows `phase: Degraded` and
`status.abort: true`, usually with a message like
`RolloutAborted: Rollout aborted update to revision N: Metric "success-rate" assessed Failed due to failed (2) > failureLimit (1)`.

**What has already happened:** nothing needs rescuing in a hurry. When the
analysis fails, Argo Rollouts scales the canary ReplicaSet to zero and the
stable ReplicaSet back to full size. Users are on the previous version. The
job now is to find out why, and to stop the bad version from being retried
by accident.

## 1. Confirm the blast radius is closed

```bash
kubectl -n demo get rollout canary-demo \
  -o jsonpath='{.status.phase}{" abort="}{.status.abort}{" stable="}{.status.stableRS}{" current="}{.status.currentPodHash}{"\n"}'
kubectl -n demo get rs -l app.kubernetes.io/name=canary-demo
```

- `stable` and `current` differ, and the ReplicaSet for `current` has
  0 replicas: the canary is gone. Good.
- The stable ReplicaSet has the full replica count and all pods ready. If not,
  that is a separate incident: the stable version itself is unhealthy.

With the plugin, `kubectl argo rollouts get rollout canary-demo -n demo`
shows the same in one view.

## 2. Find which gate failed and by how much

```bash
kubectl -n demo get analysisrun -l rollouts-pod-template-hash=<current-hash>
kubectl -n demo get analysisrun <name> -o yaml   # status.metricResults
```

Each metric lists its measurements with the value Prometheus returned.

| Metric | Gate (defaults) | Typical causes |
|---|---|---|
| `success-rate` | non-5xx share >= 0.95 | new code path throwing, bad config or secret, a dependency the new version calls |
| `latency-p95` | p95 <= 250ms | N+1 queries, missing index, cold caches, CPU limit too low for the new build |

Phase meanings:

- **Failed**: the metric crossed the threshold more than `failureLimit`
  times. This is what aborts the rollout.
- **Inconclusive**: no data, or fewer than `minRequests` canary requests in
  the window. Too many of these *pause* the rollout instead of aborting it.
  Check the load on the service and that Prometheus is scraping the canary
  pods (step 3).
- **Error**: Prometheus could not be queried `consecutiveErrorLimit` times
  in a row. That is an observability failure, not evidence about the build.

## 3. Check the measurement was trustworthy

Before blaming the code, rule out the measurement:

```promql
# Are canary pods scraped at all?
up{namespace="demo", rollouts_pod_template_hash="<current-hash>"}

# Requests by version and status code
sum by (rollouts_pod_template_hash, code) (rate(http_requests_total{namespace="demo", handler="root"}[2m]))
```

If the canary hash has no series, the ServiceMonitor relabeling or the
Prometheus selector is broken and the abort was not about the build.
`make diagnostics` (or `scripts/diagnostics.sh`) runs both queries for you.

## 4. Look at the canary itself

The canary pods are gone, but their logs are usually still reachable for a
short while through your log pipeline. Search by the pod template hash or the
version. In this demo, `ERROR_RATE` and `EXTRA_LATENCY_MS` in the pod spec
are the whole story; in a real service, compare the diff between the stable
and canary revisions:

```bash
kubectl -n demo get rs -l rollouts-pod-template-hash=<current-hash> -o yaml
```

## 5. Decide what to do next

The aborted spec is still the desired state, so Argo Rollouts will not try it
again on its own, but a `retry` would. Pick one:

- **Fix forward (usual):** ship a new version through the normal pipeline.
  A new pod template starts a fresh canary with fresh analysis.
- **Revert the desired state:** set the image tag back to the stable version
  in Git (or `helm upgrade` with the previous values). The Rollout goes back to
  `Healthy` without starting new pods because the template matches stable.
  `kubectl argo rollouts undo canary-demo -n demo` does the same imperatively,
  but then Git and the cluster disagree until someone reconciles them.
- **Retry the same version:** only if step 3 showed the measurement was
  wrong (scrape gap, Prometheus outage). `kubectl argo rollouts retry rollout
  canary-demo -n demo`.

Do not `promote --full` a version the analysis failed. That skips every gate.

## 6. Afterwards

- If the gate caught a real regression, add a test that would have caught it
  before the canary.
- If the abort was a false positive, adjust the threshold, the window or
  `minRequests` in the chart values in a reviewed change, and say why in the
  commit message.
