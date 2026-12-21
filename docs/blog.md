# Letting Prometheus decide whether a canary ships

A bad release should be pulled back by the metrics, not by someone watching
a dashboard at 2am. This is how I built that with Argo Rollouts and
Prometheus, and how CI proves it on every push.

![How progressive-delivery-canary works](img/how-it-works.svg)

*The animation loops through the nine steps below. Steps 8 and 9 are the two
possible endings: a good build is promoted, a bad one is aborted.*

I built this from scratch as a portfolio project. The service is a small
demo app and all the traffic comes from a load generator; there are no real
users. Every number in this post comes from the repo or its CI logs.

## In one minute

- A new version goes to 20% of the pods first, then 40, 60 and 80, with a
  pause at each step. It is a Helm chart that renders an Argo Rollouts
  `Rollout`.
- From the first step a background `AnalysisRun` asks Prometheus two
  questions about the **canary pods only**: is the non-5xx share at least
  0.95, and is p95 latency at or under 250ms?
- If a gate fails twice, Argo Rollouts aborts. The canary pods are scaled to
  zero and every request stays on the previous version. If the gates keep
  passing until the steps run out, the new version is promoted.
- "Canary pods only" works because Argo Rollouts labels each pod with its
  ReplicaSet's template hash, and a ServiceMonitor copies that label onto
  every scraped series.
- An end-to-end job on a kind cluster ships a good build and a deliberately
  bad build on every push. In one measured run the good build was promoted
  201s after deploy and the bad one was aborted after 52s.

## The problem

Say your team ships a release that turns 25% of requests into 500s and adds
400ms to every response. With a plain Kubernetes `Deployment` and its rolling
update, the new pods pass their readiness probes (the process is up, after
all), so the rollout keeps going. A few minutes later every pod runs the bad
build. Someone notices from an alert or a customer, finds the change and runs
a rollback by hand.

A canary changes the order of events. The new version gets a small share of
the traffic first, and something checks how it is doing before it gets more.
That check is where most setups get weak. If a person does it by eye, it
depends on who is on call and how busy they are. If a tool does it, the tool
has to look at the right data. A success rate averaged over all pods hides
a broken canary that serves one request in five. And a canary that got
almost no traffic should not "pass" just because nothing went wrong yet.

So I wanted three things:

1. The decision to continue or stop comes from metrics, with thresholds
   written down in the chart.
2. The metrics come from the canary pods alone.
3. Both outcomes, promote and abort, are tested automatically, not only the
   happy path.

That bad release is not made up. It is exactly what `deploy/kind/releases/v3.yaml`
does, and the CI job checks that it never gets past the first step.

## How it works, step by step

The numbers match the badges in the diagram.

### 1. helm upgrade

A release is a values file. `deploy/kind/releases/v2.yaml` sets the image tag
to `2.0.0` and the simulated behaviour of the build (1% errors and 20ms of
extra latency, both well inside the gates). `make deploy-v2` runs
`scripts/deploy.sh v2`, which does a `helm upgrade --install` with the kind
profile and that release file. In a GitOps setup this would be a commit that
changes the tag. Helm only changes the `Rollout` spec; everything after that
is Argo Rollouts.

### 2. New revision

The Argo Rollouts controller watches the `Rollout`. A new pod template means a
new revision with a new `rollouts-pod-template-hash`. The e2e test waits for
exactly that: it polls `.status.currentPodHash` until it differs from the old
one.

### 3. setWeight 20

The first canary step is `setWeight: 20`. There is no `trafficRouting` block
in the chart, so the weight is a pod ratio. With 5 replicas and
`maxSurge: "20%"`, 20% means one canary pod next to the stable ones. The
`Rollout` card in the diagram shows the weight gauge and the status chip: it
stays `PROGRESSING` while the steps run.

### 4. Live traffic

The load generator (`deploy/kind/loadgen.yaml`) sends 20 requests per second
to the `canary-demo` Service from inside the cluster. kube-proxy spreads
connections over every ready pod behind the Service, stable and canary alike,
so the canary gets roughly its share. The load generator opens a new
connection for every request; I explain why under the hood.

### 5. Scrape

Prometheus scrapes `/metrics` on every pod through a ServiceMonitor, every 5s
in the kind profile. The service exports `http_requests_total{handler,method,code}`
and the `http_request_duration_seconds` histogram, for `GET /` only. The
ServiceMonitor copies the pod's `rollouts-pod-template-hash` label onto every
series as `rollouts_pod_template_hash`. That one label is what makes the next
step possible.

### 6. Query canary

The `Rollout` starts a background `AnalysisRun` from the first step and passes
it the canary's hash. Every interval (15s in the kind profile, 1m in the chart
defaults) it runs two PromQL queries filtered to that hash:

- `success-rate`: share of non-5xx responses, must be `>= 0.95`
- `latency-p95`: `histogram_quantile(0.95, ...)`, must be `<= 0.25` seconds

Both queries also require a minimum number of canary requests in the window
(50 in the kind profile, 100 by default), or they return nothing.

### 7. Verdict

Each measurement is Successful, Failed or Inconclusive. `failureLimit: 1`
means one failed reading is tolerated and the second one fails the metric.
A failed metric fails the `AnalysisRun`, and the controller acts on that.

### 8. Pass: promote

If no metric fails, the controller keeps walking the steps: pause, 40%,
pause, 60%, pause, 80%, pause. When the steps run out, the canary ReplicaSet
becomes the stable one and the old one is scaled down. In the measured run
below, 2.0.0 was promoted 201s after deploy with 11 successful measurements
per metric.

### 9. Fail: abort

If a metric fails, Argo Rollouts aborts the update. The canary ReplicaSet is
scaled to zero, the stable ReplicaSet stays at full size, and the `Rollout`
goes `Degraded` with `status.abort: true`. Traffic never left the stable
version except for the canary's share. In the measured run, 3.0.0 was aborted
52s after deploy with this message:

```
RolloutAborted: Rollout aborted update to revision 3: Background analysis phase error/failed: Metric "success-rate" assessed Failed due to failed (2) > failureLimit (1)
```

What a person does next is in `docs/runbook-canary-aborted.md`: check the
canary is gone, find which gate failed, rule out a broken measurement, and then
fix forward or revert the desired state.

## Under the hood

### Selecting the canary pods in PromQL

The whole design depends on being able to ask Prometheus about the canary
pods and nothing else. Argo Rollouts already stamps every pod with
`rollouts-pod-template-hash`. The ServiceMonitor turns that pod label into a
series label:

`charts/canary-demo/templates/servicemonitor.yaml`

```yaml
      relabelings:
        # Argo Rollouts stamps every pod with the hash of its ReplicaSet's
        # template. Copying it onto the series is what lets the analysis query
        # look at canary pods only.
        - sourceLabels: [__meta_kubernetes_pod_label_rollouts_pod_template_hash]
          targetLabel: rollouts_pod_template_hash
          action: replace
```

The `Rollout` hands the canary's hash to the analysis:

`charts/canary-demo/templates/rollout.yaml`

```yaml
      analysis:
        startingStep: {{ .Values.analysis.startingStep }}
        templates:
          - templateName: {{ include "canary-demo.analysisTemplateName" . }}
        args:
          - name: canary-hash
            valueFrom:
              podTemplateHashValue: Latest
```

And the query filters on it:

`charts/canary-demo/templates/analysistemplate.yaml`

```yaml
          query: |
            (
              sum(rate(http_requests_total{ {{- $sel }}, code!~"5.."}[{{ $window }}]))
              /
              sum(rate(http_requests_total{ {{- $sel }}}[{{ $window }}]))
            )
            and
            sum(increase(http_requests_total{ {{- $sel }}}[{{ $window }}])) >= {{ $a.minRequests }}
```

`$sel` comes from a helper that ends in
`rollouts_pod_template_hash="{{args.canary-hash}}"`.

The trade-off: this uses absolute thresholds, not a comparison against the
stable pods. 95% and 250ms are easy to reason about and easy to put in a
runbook. Comparing canary to stable handles a service whose baseline drifts,
but it needs more traffic than a demo has to say anything meaningful.

### Thin data is inconclusive, not a pass

The trailing `and ... >= minRequests` clause is the part I care most about.
Without it, a canary that served five requests, all fine, would look like a
perfect 100%. With it, the query returns an empty result below the floor, and
NaN when there is no traffic at all. The conditions treat both as neither
success nor failure:

`charts/canary-demo/templates/analysistemplate.yaml`

```yaml
{{- $hasData := "len(result) > 0 && !isNaN(result[0])" }}
...
      successCondition: {{ printf "%s && result[0] >= %v" $hasData $a.successRate.threshold | quote }}
      failureCondition: {{ printf "%s && result[0] < %v" $hasData $a.successRate.threshold | quote }}
```

So the measurement is Inconclusive. More than `inconclusiveLimit` (2) of those
pauses the rollout for a human instead of promoting a version nobody really
used. A Prometheus outage is different again: that is an Error, counted against
`consecutiveErrorLimit: 3`. The runbook calls this out, because an Error is an
observability problem and says nothing about the build.

The latency histogram is built for the same gate. Its buckets are dense
between 100ms and 500ms, because `histogram_quantile` interpolates inside a
bucket and coarse buckets around 250ms would make the gate fuzzy:

`app/internal/server/server.go`

```go
var LatencyBuckets = []float64{
	0.005, 0.01, 0.025, 0.05, 0.1, 0.15, 0.2, 0.25, 0.3, 0.4, 0.5, 0.75, 1, 2.5, 5,
}
```

Only `GET /` is instrumented. Probes and scrapes would otherwise pad the
success rate and pull down the latency.

### A replica-based split, and why the load generator avoids keep-alives

I did not use an ingress or a service mesh. With no `trafficRouting`, the
weight is the ratio of canary pods to stable pods behind one Service. It works
on any cluster and it is reliable in kind. The cost is that it is coarse (with
5 replicas the smallest step is 20%) and only as even as kube-proxy's
balancing. I left out ingress-nginx because the project has been retired. The
Gateway API plugin for Argo Rollouts would be the next step for exact
percentages.

kube-proxy balances per connection, not per request. A client that reuses
connections would stick to a few pods, and the canary could end up with far
more or far less than 20% of the traffic. So the load generator turns
keep-alives off:

`app/cmd/loadgen/main.go`

```go
// newHTTPClient disables keep-alives so every request opens a new connection.
// kube-proxy balances per connection, so reusing connections would pin the
// generator to a few pods and skew the replica-based traffic split.
func newHTTPClient(timeout time.Duration, maxConns int) *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.DisableKeepAlives = true
	tr.MaxConnsPerHost = maxConns
	return &http.Client{Timeout: timeout, Transport: tr}
}
```

It is also open-loop with a concurrency cap: when all workers are busy a tick
is dropped rather than queued, so a slow canary does not build an unbounded
backlog in the generator.

### Background analysis, one bad build, three tags

I used background analysis rather than analysis steps between the weights.
One `AnalysisRun` covers the whole rollout from the first step
(`startingStep: 1`, right after the first `setWeight`), so a regression that
only shows up at 60% still aborts. The cost is that a measurement never
"completes" the run on its own; promotion happens when the steps run out.

The three releases are the same image with three tags. What makes 3.0.0 bad
is its values file:

`deploy/kind/releases/v3.yaml`

```yaml
image:
  tag: "3.0.0"
app:
  errorRate: 0.25
  extraLatencyMs: 400
```

The thing under test is the rollout machinery, not a contrived code change.
The app reads `ERROR_RATE` and `EXTRA_LATENCY_MS` and turns them into 500s and
sleeps on `GET /`.

## How I tested it

| Check | Where it runs | What it covers |
|---|---|---|
| Go unit tests | `make test`, `ci` workflow | 26 test functions in 4 files (12 for the server handlers and metrics, 5 for config parsing, 7 for the load generator, 2 for the loadgen CLI), run with `-race` |
| Go lint | `make lint-go`, `ci` | gofmt, go vet, golangci-lint (gosec, errorlint, bodyclose, noctx, revive and others) |
| Chart | `make lint-chart`, `ci` | `helm lint --strict` with default values, the kind profile and each of the 3 release files; kubeconform `-strict` on 3 renders, including the Argo and prometheus-operator CRD schemas; 5 negative tests that bad values are rejected |
| Image | `ci` | builds the image, runs it, checks `/`, `/metrics`, the healthcheck and that it runs as UID 65532 |
| End to end | `make e2e`, `e2e` workflow | the full promote, abort and revert cycle on kind |

In the most recent `ci` run before this post
([50445868426](https://github.com/Aleem8088/progressive-delivery-canary/actions/runs/50445868426)),
coverage was 95.5% for `internal/server`, 95.7% for `internal/loadgen` and
72.9% for `cmd/loadgen`, 75.7% in total (`cmd/server` has no tests). The
three kubeconform passes validated 6, 6 and 1 resources with no errors.

The unit tests make the random parts deterministic. The server takes its
random source and its sleep function as options, so a test can force "this
request fails" or check that a cancelled client during injected latency is not
counted as a success.

The e2e test (`scripts/e2e.sh`) is the one that matters most. On a fresh kind
cluster with Prometheus and Argo Rollouts installed, it:

1. deploys 1.0.0 and waits for it to be Healthy;
2. rolls out 2.0.0 and asserts it was promoted, that every AnalysisRun for its
   hash was Successful, and that only 2.0.0 answers a 60-request probe;
3. rolls out 3.0.0 and asserts the Rollout is Degraded with `status.abort`
   true, the stable ReplicaSet is still 2.0.0, there is a Failed AnalysisRun,
   the 3.0.0 pods are gone, and only 2.0.0 answers;
4. sets the desired state back to 2.0.0 and asserts the Rollout goes Healthy
   on the existing pods.

On failure it dumps the Rollout, AnalysisRuns, pods, events and controller
logs. The kind profile shortens pauses to 45s and the analysis interval to 15s
so all of this fits in a CI job.

From the e2e log of
[run 50385972453](https://github.com/Aleem8088/progressive-delivery-canary/actions/runs/50385972453)
on 18 December 2026, on a GitHub-hosted `ubuntu-24.04` runner. These are
single-run numbers, not a benchmark:

| | Result | Analysis (last measurement) |
|---|---|---|
| 2.0.0 (good) | promoted 201s after deploy, 11 successful measurements per metric | success rate 0.996, p95 0.024s |
| 3.0.0 (bad) | aborted 52s after deploy, 2 failed measurements per metric | success rate 0.728, p95 0.495s |

The whole job, including creating the cluster and installing the platform,
took about 6 minutes.

What I ran where: on my own machine I ran the unit tests, linters, chart
checks and the image smoke test. The kind cycle has only run on GitHub-hosted
runners so far.

## What broke along the way

Three CI failures, all in the first day, all visible in the Actions history.

**A lint rule I had turned on myself.** The first `ci` run
([50384673372](https://github.com/Aleem8088/progressive-delivery-canary/actions/runs/50384673372))
failed golangci-lint with two `noctx` findings in `server_test.go`:
`httptest.NewRequest` and `http.Get` without a context. The fix was to use the
context-aware versions in the tests (commit `e8c9ae6`).

**Helm and the controller fighting over a field.** The first e2e run
([50384673333](https://github.com/Aleem8088/progressive-delivery-canary/actions/runs/50384673333))
failed on the 1.0.0 to 2.0.0 upgrade, before any canary logic ran:

```
Error: UPGRADE FAILED: conflict occurred while applying object demo/canary-demo argoproj.io/v1alpha1, Kind=Rollout: Apply failed with 1 conflict: conflict with "rollouts-controller" using argoproj.io/v1alpha1: .spec.template.spec.containers[name="app"].env[name="GOMEMLIMIT"].valueFrom.resourceFieldRef
```

I had set `GOMEMLIMIT` from the container's memory limit through the downward
API. The Argo Rollouts controller writes back a defaulted `divisor` on that
field, which makes it a field owner, and Helm 4's server-side apply then
refuses to change it. I replaced it with a static value just under the limit
(commit `116220d`):

`charts/canary-demo/values.yaml`

```yaml
  # Soft heap limit for the Go runtime, kept a little under
  # resources.limits.memory so the GC works harder before the OOM killer
  # steps in. A static value rather than a resourceFieldRef: the Argo
  # Rollouts controller rewrites resourceFieldRef with a defaulted divisor,
  # which then conflicts with Helm 4's server-side apply on the next upgrade.
  goMemLimit: 56MiB
```

**A race in my own test.** A later e2e run
([50389113994](https://github.com/Aleem8088/progressive-delivery-canary/actions/runs/50389113994))
saw 2.0.0 promoted after 192s, and then the probe failed with
`expected only version 2.0.0, also saw 1.0.0=3`. The Rollout reports Healthy
as soon as the old ReplicaSet is scaled to zero, but those pods are still
inside their drain delay and can answer for a few seconds. The rollout was
fine; the test asked too early. It now waits until no pods of the previous
revision exist before it probes (commit `7e6dd4e`). The same commit relaxed a
2s client timeout in the load generator unit tests, which had failed once on a
starved host.

Because it is a timing-based test on shared runners, I treat a single red e2e
run as something to look at, not proof of a regression.

## Limitations and what I'd do next

- **Kind only.** I have not run this on a managed cluster. The chart should
  work there, but the platform values are tuned for a laptop and a CI runner.
- **Coarse weights.** The replica-based split moves in 20% steps with 5
  replicas. The Gateway API plugin for Argo Rollouts is what I would add for
  exact percentages.
- **Fixed thresholds.** 0.95 and 250ms are numbers in a values file. A real
  service would derive them from its SLO, and maybe compare against stable.
- **Nobody gets paged.** There is no Grafana, Alertmanager or alert rule, and
  no Argo Rollouts notifications. The controller metrics are scraped, but an
  abort only shows up if someone looks.
- **The image is not published or signed.** CI builds it and smoke-tests it,
  then throws it away.
- **Schema lag.** The kubeconform schemas are for Kubernetes 1.34, the newest
  published at the time, while the kind node runs 1.37.

## Try it yourself

You need Docker, kind, kubectl, Helm 4 (CI uses 4.3.3), make and bash. Go is
only needed for `make test`.

```bash
make up          # kind cluster + Prometheus + Argo Rollouts + images (a few minutes)
make e2e         # the same end-to-end test CI runs (about 4-5 minutes)
```

Or step through it and watch:

```bash
make deploy-v1
make loadgen
make deploy-v2   # good build: watch it walk 20 -> 40 -> 60 -> 80 -> 100
make watch       # needs the kubectl-argo-rollouts plugin; or: kubectl -n demo get rollout -w
make deploy-v3   # bad build: aborted within about a minute of the first step
kubectl -n demo get analysisrun
make kind-down
```

## Glossary

- **Canary release:** shipping a new version to a small share of traffic
  first and widening it only if it behaves.
- **Argo Rollouts:** a Kubernetes controller that adds a `Rollout` resource
  with canary and blue-green strategies, used in place of a `Deployment`.
- **AnalysisTemplate / AnalysisRun:** the template says which metrics to
  check and what counts as pass or fail. The run is one live instance of it
  for one revision, with its measurements.
- **Background analysis:** an AnalysisRun that runs alongside all the canary
  steps, instead of a one-off check between two steps.
- **Pod template hash:** a hash of a ReplicaSet's pod template, set as the
  `rollouts-pod-template-hash` label. Stable and canary pods have different
  hashes.
- **ServiceMonitor:** a prometheus-operator resource that tells Prometheus
  which Services to scrape and how to relabel the results.
- **Relabeling:** rewriting labels at scrape time, here to copy a pod label
  onto every metric series.
- **p95 latency:** the response time that 95% of requests are faster than.
- **kube-proxy:** the node component that spreads connections to a Service
  across its ready pods.
- **kind:** Kubernetes in Docker, a throwaway cluster that runs on a laptop
  or a CI runner.
