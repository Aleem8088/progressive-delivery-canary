# progressive-delivery-canary

[![ci](https://github.com/Aleem8088/progressive-delivery-canary/actions/workflows/ci.yml/badge.svg)](https://github.com/Aleem8088/progressive-delivery-canary/actions/workflows/ci.yml)
[![e2e](https://github.com/Aleem8088/progressive-delivery-canary/actions/workflows/e2e.yml/badge.svg)](https://github.com/Aleem8088/progressive-delivery-canary/actions/workflows/e2e.yml)

I wanted a canary setup where a bad release gets pulled back by the metrics,
not by someone watching a dashboard at 2am. So I built one on Kubernetes with
Argo Rollouts and Prometheus, and wrote a test that ships a deliberately bad
version on every push and checks that it gets thrown out.

It was built from scratch as a portfolio project. The service is a small demo
app and all traffic comes from a load generator; there are no real users.

![How progressive-delivery-canary works: animated data flow](docs/img/how-it-works.svg)

[Read the full write-up](docs/blog.md). For sharing, there is also a GIF of
the same animation in [`docs/img/how-it-works.gif`](docs/img/how-it-works.gif).

## What it does

A new version goes out to 20% of the pods, then 40, 60, 80, with a pause at
each step. The whole time, a background analysis asks Prometheus two
questions about the **canary pods only**:

- Is the share of non-5xx responses at least 95%?
- Is p95 latency at or under 250ms?

If either answer is "no" more than once, Argo Rollouts aborts: the canary
pods are scaled away and all traffic stays on the previous version. If the
answers stay "yes" through the last step, the new version is promoted.

The CI end-to-end job proves both paths on a kind cluster on every push:

1. deploy **1.0.0**
2. roll out **2.0.0**, a good build (1% errors, +20ms), and assert it was
   promoted through every step with a successful analysis
3. roll out **3.0.0**, a bad build (25% errors, +400ms), and assert the
   analysis failed, the rollout aborted, the 3.0.0 pods are gone and every
   response comes from 2.0.0
4. revert the desired state to 2.0.0 and assert the Rollout goes back to
   Healthy without starting new pods

### What one run looked like

From the e2e log of
[run 50385972453](https://github.com/Aleem8088/progressive-delivery-canary/actions/runs/50385972453)
on 18 December 2026, on a GitHub-hosted `ubuntu-24.04` runner with the kind
profile timings. These are single-run numbers, not a benchmark:

| | Result | Analysis (last measurement) |
|---|---|---|
| 2.0.0 (good) | promoted 201s after deploy, 11 successful measurements per metric | success rate 0.996, p95 0.024s |
| 3.0.0 (bad) | aborted 52s after deploy, 2 failed measurements per metric | success rate 0.728, p95 0.495s |

The abort message Argo Rollouts wrote was:
`RolloutAborted: Rollout aborted update to revision 3: Background analysis phase error/failed: Metric "success-rate" assessed Failed due to failed (2) > failureLimit (1)`.
The whole job, including creating the cluster and installing Prometheus and
Argo Rollouts, took about 6 minutes.

## Architecture

```mermaid
flowchart LR
    subgraph demo[namespace: demo]
        LG[loadgen<br/>20 rps] -->|GET /| SVC[Service<br/>canary-demo]
        SVC --> S1[stable pods<br/>2.0.0]
        SVC --> C1[canary pod<br/>3.0.0]
        RO[Rollout<br/>canary-demo] -. manages .-> S1
        RO -. manages .-> C1
        AR[AnalysisRun<br/>success-rate, latency-p95]
    end

    subgraph monitoring[namespace: monitoring]
        PROM[Prometheus]
    end

    subgraph argo[namespace: argo-rollouts]
        CTRL[Argo Rollouts<br/>controller]
    end

    PROM -->|scrape /metrics<br/>via ServiceMonitor| S1
    PROM -->|scrape /metrics| C1
    CTRL -->|steps: setWeight / pause| RO
    CTRL -->|creates| AR
    AR -->|PromQL filtered by<br/>rollouts_pod_template_hash| PROM
    AR -->|Failed: abort| CTRL
```

The trick that makes "canary pods only" possible: Argo Rollouts labels every
pod with `rollouts-pod-template-hash`. The ServiceMonitor copies that label
onto every scraped series, and the Rollout passes the canary's hash into the
AnalysisTemplate (`podTemplateHashValue: Latest`). So the queries look like
this:

```promql
sum(rate(http_requests_total{..., rollouts_pod_template_hash="<canary>", code!~"5.."}[1m]))
/
sum(rate(http_requests_total{..., rollouts_pod_template_hash="<canary>"}[1m]))
and
sum(increase(http_requests_total{..., rollouts_pod_template_hash="<canary>"}[1m])) >= 50
```

## What's in here

- **`app/`**: a Go service and a load generator, built into one distroless image.
  - The service has `GET /`, `/healthz`, `/readyz` and `/metrics`. It exports
    `http_requests_total{handler,method,code}`,
    `http_request_duration_seconds` (with histogram buckets dense around the
    250ms gate) and `app_build_info{version}`.
  - `ERROR_RATE` (0..1) and `EXTRA_LATENCY_MS` turn a good build into a bad
    one. On SIGTERM it fails readiness, waits `DRAIN_DELAY`, then shuts down
    cleanly.
  - The load generator (`/loadgen run`) is open-loop with a concurrency cap.
    It disables keep-alives on purpose, because kube-proxy balances per
    connection and reused connections would stick to a few pods and skew the
    split. `/loadgen probe -expect-version X` is what the e2e test uses to
    check who is answering.
- **`charts/canary-demo/`**: the Helm chart.
  - A Rollout with canary steps and background analysis,
    `progressDeadlineAbort`, probes (startup, readiness, liveness),
    requests/limits, a restricted securityContext, topology spread per
    ReplicaSet, and `GOMEMLIMIT` set just under the memory limit.
  - An AnalysisTemplate with the two gates.
  - A Service, PDB, ServiceAccount (no token mounted) and ServiceMonitor.
  - A `values.schema.json` that rejects things like `errorRate: 1.5` or a
    single replica.
- **`deploy/platform/`**: values for kube-prometheus-stack (trimmed to the
  operator and one Prometheus) and Argo Rollouts.
- **`deploy/kind/`**: the kind cluster config, a chart profile with shorter
  timings, the load generator manifest, and one values file per release
  (`releases/v1.yaml`, `v2.yaml`, `v3.yaml`). Each release file is what a
  GitOps commit would look like.
- **`scripts/`**: the scripts behind `make` and CI (cluster, platform, image,
  deploy, e2e, diagnostics, chart validation).
- **`docs/runbook-canary-aborted.md`**: what to do when a canary aborts.

## Quickstart

You need Docker, [kind](https://kind.sigs.k8s.io/), kubectl, Helm 4 (CI uses
4.3.3; Helm 3.8+ should work but I have not tested it), make and bash. Go is
only needed for `make test`.

```bash
make up          # kind cluster + Prometheus + Argo Rollouts + images (a few minutes)
make e2e         # the same end-to-end test CI runs (about 4-5 minutes)
```

Or step through it by hand and watch:

```bash
make deploy-v1
make loadgen
make deploy-v2   # good build: watch it walk 20 -> 40 -> 60 -> 80 -> 100
make watch       # needs the kubectl-argo-rollouts plugin; or: kubectl -n demo get rollout -w
make deploy-v3   # bad build: aborted within about a minute of the first step
kubectl -n demo get analysisrun
make kind-down
```

The kind profile shortens the pauses to 45s and the analysis interval to 15s
so the demo fits in a CI job. The chart defaults (2m pauses, 1m interval, 2m
window) are what I would start from on a real cluster.

## How it is tested

| Check | Where | What |
|---|---|---|
| Go unit tests | `make test`, `ci` workflow | config parsing, error and latency injection (with a fake random source), metrics labels and buckets, readiness during drain, load generator counting/dropping, CLI exit codes. Run with `-race`. |
| Go lint | `make lint-go`, `ci` | gofmt, go vet, golangci-lint (gosec, errorlint, bodyclose, noctx, revive and others) |
| Chart | `make lint-chart`, `ci` | `helm lint --strict` with default, kind and per-release values; kubeconform `-strict` on the rendered chart and loadgen manifest, including the Argo and prometheus-operator CRD schemas; negative tests that bad values are rejected |
| Image | `ci` | builds the image, runs it, checks `/`, `/metrics`, the healthcheck and that it runs as 65532 |
| End to end | `make e2e`, `e2e` workflow | the promote / abort / revert cycle above on kind, with diagnostics dumped on failure |

## Design decisions and trade-offs

- **Replica-based split instead of an ingress or mesh.** With no
  `trafficRouting`, the weight is the ratio of canary to stable pods behind one
  Service. It works on any cluster and is reliable in kind, but it is coarse:
  with 5 replicas the smallest step is 20%, and the split is only as even as
  kube-proxy's per-connection balancing. I did not use ingress-nginx because
  the project has been retired; the Gateway API plugin for Argo Rollouts would
  be the next step for exact percentages.
- **Background analysis, not analysis steps.** One AnalysisRun covers the
  whole rollout from the first step, so a regression that only shows up at 60%
  still aborts. The cost is that a measurement never "completes" the run on
  its own; promotion happens when the steps run out.
- **Absolute thresholds, not canary-vs-stable comparison.** 95% and 250ms are
  simple to reason about and to put in a runbook. Comparing against stable
  handles services whose baseline drifts, but it needs more traffic to be
  statistically meaningful than a demo has.
- **Thin data is inconclusive, not a pass.** Both queries return nothing
  when the canary served fewer than `minRequests` requests in the window, and
  NaN when it served none. The conditions treat both as inconclusive. More
  than `inconclusiveLimit` of those pauses the rollout for a human rather than
  promoting a version nobody has really used.
- **`failureLimit: 1`.** One bad measurement is tolerated so a single blip
  does not abort; two fail it. In the kind profile that is about 45 seconds
  from the first canary pod.
- **Only `GET /` is instrumented.** Probes and scrapes would otherwise pad
  the success rate and drag down the latency.
- **Static `GOMEMLIMIT`, not a `resourceFieldRef`.** My first version read
  the memory limit through the downward API. The first e2e run failed on the
  v2 upgrade: the Argo Rollouts controller writes back a defaulted `divisor`
  on that field, and Helm 4's server-side apply then reported a field-manager
  conflict. A plain value avoids the fight over ownership.
- **One binary, three tags.** 1.0.0, 2.0.0 and 3.0.0 are the same image.
  What makes 3.0.0 bad is its values file. The thing under test is the
  rollout machinery, not a contrived code change.

## Limitations and what's not done

- The end-to-end test has only run on GitHub-hosted runners so far. On my
  own machine I ran the unit tests, linters, chart checks and the image smoke
  test, but not the kind cycle.
- One early e2e run failed on a race in the test itself: the Rollout reported
  Healthy while the old pods were still draining, and the probe caught three
  1.0.0 responses. The test now waits for the old pods to be gone before it
  probes. It is a timing-based test on shared runners, so treat a single red
  run as something to look at, not proof of a regression.
- Kind only. I have not run this on a managed cluster; the chart should work
  there, but the platform values are tuned for a laptop and a CI runner.
- No Grafana, Alertmanager or alert rules. The Argo Rollouts controller
  metrics are scraped, but nothing pages on an abort.
- No notifications (Slack, etc.) from Argo Rollouts.
- The image is built in CI but not published to a registry or signed.
- The kubeconform schemas are for Kubernetes 1.34, the newest published at
  the time; the kind node runs 1.37.
- Thresholds are fixed numbers. A real service would derive them from its SLO.

## Repo layout

```
app/                       Go service + load generator, Dockerfile
  cmd/server, cmd/loadgen
  internal/server          handlers, metrics, config
  internal/loadgen         load loop, probe, summaries
charts/canary-demo/        Helm chart (Rollout, AnalysisTemplate, Service, PDB, ServiceMonitor)
deploy/platform/           kube-prometheus-stack and Argo Rollouts values
deploy/kind/               kind config, kind chart profile, loadgen, releases/v1-3
scripts/                   kind-up, install-platform, build-image, deploy, e2e, diagnostics, validate-chart
docs/                      runbook for an aborted canary
.github/workflows/         ci.yml (tests, lint, chart, image), e2e.yml (kind)
```

## License

MIT
