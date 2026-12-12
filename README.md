# ClusterView

A Kubernetes operator that watches Nodes and Pods, writes an aggregated summary into a
`ClusterView` custom resource's status, and serves an HTTP API and web UI for exploring cluster
state: nodes, conditions, capacity vs. allocatable vs. requested, pods per node, events and
live pod logs.

![ClusterView UI showing nodes, a selected node's conditions, resources, pods and events](docs/screenshot.png)

> **Intended deployment: behind an authenticating gateway.** The UI and API have no
> authentication of their own, and anyone who can reach them can read cluster-wide state and
> the logs of every pod. Expose them only through an authenticating gateway (oauth2-proxy,
> Pomerium, Cloudflare Access, a cloud identity-aware proxy, …) that admits only people
> allowed to see that, or use `kubectl port-forward`. See [Security](#security).

- **Operator:** Go, controller-runtime, a cluster-scoped `ClusterView` CRD with a namespace
  filter, a node selector and a refresh interval.
- **API + UI:** JSON API and a plain HTML/JS UI embedded with `go:embed`. It has live updates
  over SSE, click-through from node to pods, pod events and streaming pod logs.
- **Deployment:** distroless image, Kustomize manifests, least-privilege RBAC that's
  generated from code and asserted in e2e.
- **Automation:** every pull request runs lint, unit, envtest, fuzz and kind e2e checks. Every
  merged pull request is released with a semver tag derived from its
  [Conventional Commits](https://www.conventionalcommits.org) (`feat` → minor, breaking →
  major, else patch), as a signed multi-arch image with
  summarized notes.

---

## Contents

1. [Reviewing the deployment on the provided cluster](#reviewing-the-deployment-on-the-provided-cluster)
2. [Quick start (local kind cluster)](#quick-start-local-kind-cluster)
3. [Deploy to an existing cluster](#deploy-to-an-existing-cluster)
4. [Accessing the UI](#accessing-the-ui)
5. [Local development](#local-development)
6. [The ClusterView resource](#the-clusterview-resource)
7. [HTTP API](#http-api)
8. [Architecture](#architecture)
9. [Design decisions and tradeoffs](#design-decisions-and-tradeoffs)
10. [Testing, CI and releases](#testing-ci-and-releases)
11. [Supported scale and limits](#supported-scale-and-limits)
12. [Limitations and future work](#limitations-and-future-work)

---

## Reviewing the deployment on the provided cluster

ClusterView is deployed on the provided DigitalOcean Kubernetes cluster (3 nodes), in the
`clusterview-system` namespace, from release
[v0.5.0](https://github.com/fayep/clusterview/releases/tag/v0.5.0):

| Kind | Name | Notes |
|---|---|---|
| Deployment | `clusterview` | `ghcr.io/fayep/clusterview:0.5.0`, pinned by digest and signed |
| Service | `clusterview` | ClusterIP (not public; see [Security](#security)) |
| CustomResourceDefinition | `clusterviews.clusterview.example.com` | |
| ClusterView | `cluster` | the whole cluster |
| ClusterView | `system` | namespaces `kube-system` and `clusterview-system` |
| ServiceAccount, ClusterRole + binding | `clusterview`, `clusterview-manager` | least privilege; see the [RBAC table](#design-decisions-and-tradeoffs) |
| Role + binding | `clusterview-leader-election` | leader-election Lease in `clusterview-system` |

**Open the UI** with the kubeconfig for that cluster:

```sh
kubectl --kubeconfig <path-to-kubeconfig> -n clusterview-system port-forward svc/clusterview 8080:80
```

Then browse to **http://localhost:8080** (if 8080 is taken locally, use e.g. `9090:80` and
http://localhost:9090). Select a node to see its pods, and a pod to see its containers, events
and logs. `port-forward` exits if the operator pod is replaced; rerun it, or from a clone of
this repository use `KUBECONFIG=<path-to-kubeconfig> make port-forward` (`PORT=9090` to change
the port), which reconnects by itself.

**Inspect the operator from the command line:**

```sh
export KUBECONFIG=<path-to-kubeconfig>
kubectl get clusterviews                                  # summary columns
kubectl get clusterview cluster -o yaml                   # full status
kubectl -n clusterview-system get deploy clusterview \
  -o jsonpath='{.spec.template.spec.containers[0].image}' # deployed version
kubectl -n clusterview-system logs deploy/clusterview     # operator logs
```

**How it was deployed** (the same commands upgrade it to a newer release):

```sh
kubectl apply --server-side -f https://github.com/fayep/clusterview/releases/download/v0.5.0/install.yaml
kubectl wait --for=condition=Established crd/clusterviews.clusterview.example.com
kubectl apply -f https://github.com/fayep/clusterview/releases/download/v0.5.0/clusterview-samples.yaml
```

**Verify it** with the end-to-end smoke test, from a clone of this repository. It checks
status against the cluster, the RBAC allow/deny matrix and every API endpoint. It needs
`kubectl`, `jq` and `curl` on your PATH, and it **creates and deletes a short-lived probe
pod** (`e2e-probe`, a `pause` container) in `clusterview-system`:

```sh
KUBECONFIG=<path-to-kubeconfig> EXPECTED_VERSION=0.5.0 hack/e2e.sh
```

---

## Quick start (local kind cluster)

**Prerequisites:** Go ≥ 1.26, Docker (running), `make` (GNU make ≥ 3.81; the stock macOS
`make` is fine), `curl` and `jq`. `kind`, `kubectl` (if not already on your PATH),
`controller-gen`, `setup-envtest` and `golangci-lint` are installed automatically into `./bin`
on first use.

```sh
make e2e                 # create a 3-node kind cluster, build + load the image, deploy, run the smoke test
make kind-port-forward   # UI at http://localhost:8080 (add PORT=9090 to use another port)
```

Then open http://localhost:8080. The first `make e2e` downloads those tools, Go modules,
container images and the kind node image, so expect it to take several minutes; later runs
reuse the cluster and caches. The kind targets always use the kind cluster's kube context
(`kind-clusterview`), whatever your current context is. `make kind-deploy` does the same
without the smoke test, and `make kind-down` deletes the cluster.

## Deploy to an existing cluster

The operator image has to be in a registry the cluster can pull from.

```sh
export IMG=ghcr.io/<you>/clusterview:v0.1.0

# Build for the cluster's architecture. Cloud nodes are usually amd64, while Apple Silicon
# builds arm64 by default, so build both:
docker buildx build --platform linux/amd64,linux/arm64 -t "$IMG" --push .

# CRD, namespace, RBAC, Deployment, Service, then the sample ClusterViews (after the CRD is
# established). Uses your current kube context; add KUBE_CONTEXT=<context> to pick another.
make deploy IMG="$IMG"

kubectl get clusterviews
# NAME      NODES   READY   PODS   RUNNING   PENDING   FAILED   LAST SYNC
# cluster   3       3       14     14        0         0        7s
# system    3       3       13     13        0         0        7s
```

`make deploy` only needs `kubectl` and a kubeconfig pointing at the target cluster. It renders
`dist/install.yaml` (see `make manifests`), so you can also review or apply that file yourself:

```sh
make manifests IMG="$IMG"
kubectl apply --server-side -f dist/install.yaml
kubectl wait --for=condition=Established crd/clusterviews.clusterview.example.com
kubectl apply -f deploy/samples/
```

**From a release:** each release (see [the pipeline](#pull-request--main--release-pipeline))
attaches an `install.yaml` that's pinned to the signed image digest, the samples and the full
`CHANGELOG.md`. The `latest` URLs always point at the newest release; replace
`latest/download` with `download/vX.Y.Z` to pin one:

```sh
kubectl apply --server-side -f https://github.com/fayep/clusterview/releases/latest/download/install.yaml
kubectl wait --for=condition=Established crd/clusterviews.clusterview.example.com
kubectl apply -f https://github.com/fayep/clusterview/releases/latest/download/clusterview-samples.yaml
```

Changelog: https://github.com/fayep/clusterview/releases/latest/download/CHANGELOG.md

To remove everything: `make undeploy`.

## Accessing the UI

**Port-forward (recommended):**

```sh
make port-forward            # → http://localhost:8080 (PORT=9090 to change, KUBE_CONTEXT=… for another cluster)
# or, without the repo (pick another local port, e.g. 9090:80, if 8080 is taken):
kubectl -n clusterview-system port-forward svc/clusterview 8080:80
```

`kubectl port-forward` attaches to one pod and exits when that pod is replaced (a restart or
an upgrade). `make port-forward` (`hack/port-forward.sh`) reconnects by itself. The page rides
out short outages: requests are retried and the live stream reconnects. When it reconnects
to a different build of the operator, it reloads itself so the UI matches the new version.

**Public LoadBalancer:**

```sh
kubectl apply -f deploy/optional/service-loadbalancer.yaml
kubectl -n clusterview-system get svc clusterview-public -w   # wait for EXTERNAL-IP
# → http://<EXTERNAL-IP>/
```

> ⚠️ This exposes the unauthenticated UI directly, including logs from any pod in the
> cluster. It's meant for short-lived demos only: set `loadBalancerSourceRanges` in that file,
> consider `--enable-pod-logs=false`, and for anything longer-lived put an authenticating
> gateway in front instead. See [Security](#security).

**Behind an authenticating gateway (intended for shared access):** keep the `clusterview`
Service internal (ClusterIP, as deployed) and route to it from the gateway, e.g. an Ingress
whose authentication is handled by oauth2-proxy or your identity-aware proxy. The gateway must
pass through long-lived streaming responses (`/api/stream` and followed logs): disable
response buffering and use read timeouts of several minutes. See [Security](#security).

**Using the UI:**
- The **View** selector at the top applies a `ClusterView`'s filters to the whole page.
- Click a node to see its conditions, resources, pods and events.
- Click a pod to see its containers and events, and to stream its logs (with follow,
  previous-container and tail options).
- The page updates live. The indicator at the top right shows the SSE connection state.
- URLs are deep-linkable, e.g. `/#view=system&node=worker-1`.

## Local development

| Command | What it does |
|---|---|
| `make dev` | **No cluster needed.** Starts a real kube-apiserver + etcd (envtest), seeds fake nodes, pods and events that keep changing (a crash-looping pod, a flapping node), and runs the operator against it. UI at http://localhost:8080 (`PORT=9090` to change; it stops with an error if the port is taken). Pod logs don't work in this mode because there's no kubelet. |
| `make run` | Runs the operator locally against your current kube context (installs the CRD first). UI at http://localhost:8080 (`PORT=…` to change). |
| `make unit` | Fast unit tests, no extra binaries needed. |
| `make test` | All tests, including the envtest controller suite (downloads envtest binaries), with coverage. |
| `make fuzz` | Runs each fuzz target for `FUZZTIME` (default 30s). |
| `make lint` | golangci-lint (incl. gofmt/goimports), shellcheck (scripts and workflow `run:` blocks, pinned version), actionlint, esbuild JS syntax check, kubeconform, dependency license check. |
| `make generate` | Regenerates deepcopy code, the CRD and the ClusterRole from Go markers. |
| `make verify` | Everything CI's verify job runs: generated-file drift, lint, all tests. |
| `make hooks` | Installs git hooks: pre-commit (credentials, generated-file drift, lint, unit tests) and commit-msg (Conventional Commits). |
| `make check-commits` | Checks that commits since `origin/main` (or `BASE=…`) are Conventional Commits, as CI does. |
| `hack/github-setup.sh` | One-time GitHub repository configuration (token permissions, ruleset, auto-merge). |
| `make changelog` | Writes the full changelog for all release tags to `dist/CHANGELOG.md`. |
| `make version` | Shows the version a build would get and what the next release would be. |
| `make help` | Lists all targets. |

**Project layout**

```
api/v1alpha1/          ClusterView types (+kubebuilder markers → CRD)
cmd/                   main: manager, controller, API server wiring
internal/cluster/      pure aggregation of Nodes/Pods → summaries (shared by controller and API)
internal/controller/   ClusterView reconciler (+ fake-client and envtest tests)
internal/server/       HTTP API, SSE hub, pod logs/events
web/static/            UI (HTML/CSS/JS, embedded into the binary)
deploy/                CRD, RBAC, Deployment, Service, samples, optional LoadBalancer
internal/version/      build metadata set via -ldflags (version, commit, date)
hack/                  kind config, e2e smoke test, no-cluster dev env, git hooks,
                       release scripts (next-version, release-notes) + tests
.github/workflows/     ci (PRs) → checks; tag-release (on push to main) → release
```

## The ClusterView resource

```yaml
apiVersion: clusterview.example.com/v1alpha1
kind: ClusterView
metadata:
  name: team-a
spec:
  namespaces: [team-a, team-a-jobs]   # optional; empty = all namespaces
  nodeSelector:                       # optional; standard label selector
    matchLabels: { pool: general }
  refreshInterval: 30s                # optional; default 30s, minimum 5s (CEL-validated)
status:
  observedGeneration: 1
  lastSyncTime: "2026-12-11T19:04:24Z"
  nodeCount: 3
  readyNodes: 3
  notReadyNodes: 0
  podCount: 12
  unscheduledPods: 0
  podPhases: { pending: 0, running: 11, succeeded: 1, failed: 0, unknown: 0 }
  nodes:
    - { name: worker-1, ready: true, podCount: 5 }
    - { name: worker-2, ready: true, podCount: 7 }
  conditions:
    - type: Ready
      status: "True"
      reason: Aggregated
      message: Observing 3 nodes and 12 pods
```

The resource is cluster-scoped (short name `cv`). An invalid node selector sets
`Ready=False, reason=InvalidSpec` and clears the counts, so nothing from the previous spec is
reported as current; it isn't retried until the spec changes. If the summary can't be computed
(e.g. the cache is unavailable), `Ready=False, reason=SnapshotFailed` is set, the last good
counts and `observedGeneration` are kept, and the reconcile is retried with backoff.

## HTTP API

All endpoints are `GET` and return JSON unless noted. `?view=<ClusterView>` applies that view's
namespace and node filters.

| Endpoint | Returns |
|---|---|
| `/api/cluster[?view=]` | Summary (node readiness, pod phases, cluster capacity / allocatable / requested) and the list of nodes with status, conditions, roles, resources and pod counts |
| `/api/nodes/{name}[?view=]` | One node plus its pods (phase, ready count, restarts, reason, containers) |
| `/api/nodes/{name}/events` | Events whose involved object is that node, newest first |
| `/api/namespaces/{ns}/pods/{name}/events` | Events for a pod |
| `/api/namespaces/{ns}/pods/{name}/logs` | `text/plain` logs. Query: `container`, `tailLines` (default 500, max 5000), `previous`, `follow`, `timestamps` |
| `/api/views` | All ClusterViews with spec and status |
| `/api/version` | Operator version, commit, build date, Go version and platform |
| `/api/stream` | Server-Sent Events. Sends `change` when nodes, pods or views change (at most once per second) |

Errors are `{"error": "..."}` with a matching HTTP status: 400 for invalid names or parameters,
Kubernetes' own message for errors about the request (e.g. 404 for an unknown node), a generic
message for 401/403/5xx from the API server (details go to the operator log, not the browser),
and 504 when the API server doesn't answer in time. `/api/stream` is 404 when live updates are
disabled. Health probes are served on `:8081` (`/healthz`, `/readyz`) and Prometheus metrics
on `:8082/metrics`.

```sh
curl -s localhost:8080/api/cluster | jq .summary
curl -s localhost:8080/api/nodes/worker-1 | jq '.pods[] | {namespace, name, phase, restarts}'
curl -sN "localhost:8080/api/namespaces/default/pods/web-0/logs?follow=true"
```

## Architecture

```
                   ┌──────────────────────── clusterview pod ───────────────────────────┐
                   │                                                                    │
 kube-apiserver ◀──┤ list/watch   ┌──────────────────────┐                              │
   Nodes, Pods,    ├─────────────▶│ shared informer cache│  (managedFields stripped,    │
   ClusterViews    │              │  + Pod index on      │   Pod index spec.nodeName)   │
                   │              │    spec.nodeName     │                              │
                   │              └───┬──────────────┬───┘                              │
                   │      map funcs + │              │ reads (in-memory)                │
                   │      predicates  ▼              ▼                                  │
                   │   ┌──────────────────┐    ┌──────────────────────────┐             │
                   │   │ ClusterView      │    │ HTTP server (:8080)      │◀── browser  │
                   │   │ reconciler       │    │  /api/*  JSON            │    (UI, SSE)│
                   │   │ (leader only)    │    │  /api/stream  SSE ◀─ hub │             │
                   │   └────────┬─────────┘    │  / embedded UI           │             │
                   │            │              └───┬──────────────┬───────┘             │
                   │            │ status update    │ events: list │ pods/log: get       │
 kube-apiserver ◀──┼────────────┴──────────────────┴──────────────┘ (on demand, direct) │
                   └────────────────────────────────────────────────────────────────────┘
                            internal/cluster: pure Build(nodes, pods, filter) → summary,
                            shared by the reconciler and the API
```

- **One binary, one cache.** The controller-runtime manager owns a single informer cache for
  Nodes, Pods and ClusterViews. The reconciler and the HTTP API both read from it, so serving
  the API costs no extra API-server load.
- **Reconciler.** `For(ClusterView)`, plus `Watches(Node)` and `Watches(Pod)` through
  `EnqueueRequestsFromMapFunc`. Pod events only enqueue the views whose namespace filter
  matches. Every reconcile recomputes the whole summary from the cache (level-triggered), so
  it doesn't matter which event, or how many coalesced events, triggered it.
- **Aggregation** is a pure function in `internal/cluster` (`Build(nodes, pods, filter)`).
  It's unit-tested without a cluster and shared by the controller and the API, so the CR
  status and the UI can't disagree.
- **HTTP server** is a `manager.Runnable` with `NeedLeaderElection() == false`, so every
  replica serves the API from its own cache while only the leader reconciles.
- **Live updates.** Informer event handlers signal a hub, which tells SSE clients that
  something changed (coalesced to at most once per second). Clients then re-fetch the view
  they're showing.

## Design decisions and tradeoffs

**`refreshInterval` is a heartbeat, not a poll.** Status updates are event-driven: a Node or
Pod change enqueues the affected views right away, without waiting for the interval. How long
status takes to converge depends on the workload (API-server latency, watch delivery,
workqueue depth, other churn). The e2e test checks that a new pod shows up within 15s on a view
with a 1-minute interval. That limit leaves room for normal variance in CI while staying well
below the resync, so a pass proves the watch path. It isn't a latency guarantee.
`refreshInterval` is `RequeueAfter`, a periodic resync that also
refreshes `lastSyncTime`. Status is only written when its content changes or the interval has
elapsed, so API-server writes scale with real changes, not with pod churn.
*Tradeoff:* `lastSyncTime` means "last write", not "last time we looked". I chose that to avoid
writing identical status every few seconds in a busy cluster.

**Predicates cut most of the event volume.** Pod updates only trigger reconciles when `phase`
or `nodeName` changes. Node updates only trigger when readiness or labels change. Kubelet
heartbeats and restart-count bumps can't change the CR summary, so they're dropped. The
workqueue further dedups bursts per view. The UI still shows restart counts because it reads
the cache directly and uses its own (unfiltered) change signal.

**Status writes use `Update`, not a merge patch.** My first version used a JSON merge patch.
The envtest suite caught that a merge patch sends only *changed* fields, so a first write
containing zero-valued counters was rejected by the CRD schema. That's a bug the fake client
didn't reproduce. `Status().Update` sends the full status and carries `resourceVersion`, so a
write based on a stale cached object fails with a Conflict, which is requeued after one
second rather than reported as an error. Conflicts are rare because this controller is the
only status writer.

**Status is bounded.** It holds per-node summaries (name, ready, pod count) but never pod
lists, which would grow with the cluster toward etcd's ~1.5 MiB object limit. Per-pod detail
lives in the API. `status.nodes` lists at most 5,000 nodes (Kubernetes' tested limit, enforced
by the CRD schema); beyond that it keeps the first 5,000 by name, `status.nodesOmitted` counts
the rest, and the counts still cover every node.

**Cluster-scoped CRD.** A ClusterView describes nodes, which are cluster-scoped, and pods
across namespaces, so it can't meaningfully live in one namespace. It also keeps RBAC simple:
one ClusterRole.

**Caching choices.**
- Pods are cached cluster-wide, because a node's "requested" figure needs every pod on that
  node regardless of a view's namespace filter. That makes the pod cache the dominant memory
  cost, so Pods and Nodes are cached **trimmed to the fields ClusterView reads**
  (`cluster.TrimPod` / `TrimNode`; a test proves every derived value is unchanged by the trim).
  Measured with a realistic Deployment pod (two containers, an init container, env, volumes,
  probes, annotations), a cached pod costs about 5.7 KB instead of 21.8 KB with only managed
  fields stripped, and a node about 5.4 KB instead of 16.5 KB, mostly because the kubelet's
  image list is dropped (benchmark: `go test ./internal/cluster -run '^$' -bench
  CachedBytesPerObject`). The cost: any new Pod or Node field the code reads has to be added
  to the trim, or it reads as empty.
- Aggregation reads from the cache **without deep copies** (`client.UnsafeDisableDeepCopy`):
  `Build` and the `Convert*` functions never modify their inputs, so each reconcile and API
  request reads the cached objects directly instead of copying every pod first. The cost is a
  contract every future reader of those objects must keep: never mutate them.
- A field index on `spec.nodeName` makes "pods on this node" an indexed lookup instead of a
  full scan.
- **Events are deliberately not cached.** They're high-volume and only needed when someone
  opens a node or pod, so they're fetched on demand with a field selector (`list` only, no
  `watch`).
- Pod logs go through a client-go clientset (`pods/log` is a subresource stream the cached
  client can't serve). A non-follow request is capped at 4 MiB and 30s. A followed stream has
  no overall limit, since it lasts as long as someone watches, but opening it must succeed
  within 10s, it flushes chunk by chunk, and like the SSE stream it is dropped once a single
  write has been blocked for 30s (a client that stopped reading). Event lists time out after
  10s.

**Least-privilege RBAC.** The ClusterRole is generated from `+kubebuilder:rbac` markers next to
the code that needs each permission, and `hack/e2e.sh` asserts both what the service account
can and can't do with `kubectl auth can-i`.

| Permission | Why |
|---|---|
| `nodes`, `pods`: list, watch | Informer cache. No `get`: cached reads never hit the API |
| `clusterviews`: list, watch | Informer cache for the reconciler and `?view=` |
| `clusterviews/status`: update | Writing status. No write access to spec |
| `pods/log`: get | Log viewer (can be disabled with `--enable-pod-logs=false`) |
| `events`: list | Node/pod events on demand. No watch, no create |
| `leases` (own namespace): get, create, update | Leader election |
| `events` (own namespace): create, patch | Leader-election events |

Secrets, ConfigMaps, and any write to workloads or to ClusterView spec are denied (asserted in
e2e).

**Single process vs. separate API deployment.** Running the API in the operator process halves
the number of caches and watches, and gives one thing to deploy and secure. A separate
read-only API deployment would allow independent scaling and a smaller blast radius for a
public endpoint. That's worth doing if the UI is exposed widely, but it was unnecessary
complexity here.

**SSE sends invalidations, not data.** The server says "something changed" and clients
re-fetch whatever view and node they're showing. This keeps the hub filter-agnostic and
stateless. The cost is one extra request per update per client, which is acceptable with
coalescing to at most once per second. WebSockets would add complexity with no benefit,
because traffic is one-way. The page also refreshes every 15 seconds regardless, which keeps
Kubernetes Events (not watched, so they produce no notifications) and quiet clusters current,
and covers proxies that block SSE. Refreshes redraw only what changed, relative times tick on
their own, and an open pod dialog updates in place without interrupting its log stream.

**Vanilla JS UI, no build step.** It's about 500 lines of plain JS, so there's no Node
toolchain in the build, image or CI (its syntax is still linted, with esbuild via `go run`).
API data is only ever inserted with `textContent`, never `innerHTML`.

**"Requested" is an approximation** of scheduler accounting:
`max(sum(containers), max(initContainers)) + overhead`, excluding Succeeded/Failed pods. It
ignores sidecar (restartable init) containers. Actual *usage* would need metrics-server, which
isn't guaranteed to be installed. I chose requests vs. allocatable because that's what decides
whether a pod can be scheduled.

**Hardened runtime.** The image is distroless, static, nonroot (UID 65532) and about 50 MB.
It runs with a read-only root filesystem, all capabilities dropped and the RuntimeDefault
seccomp profile, in a namespace that enforces Pod Security `restricted`. Readiness waits for
the informer cache to sync, so a new replica never serves an empty cluster. The leader lease
is released on shutdown for fast handover during rollouts.

### Security

ClusterView is **designed to be deployed behind an authenticating gateway**. The UI and API are
unauthenticated, read-only views of cluster state, including pod logs from every namespace, and
the operator's service account can read all of it. So whoever can reach the UI effectively has
cluster-wide read access to nodes, pods, events and logs.

- **Shared access:** put an authenticating gateway in front (oauth2-proxy, Pomerium,
  Cloudflare Access, a cloud identity-aware proxy) and restrict it to people who would have
  that access through `kubectl` anyway. Keep the Service as ClusterIP so the gateway is the
  only way in.
- **Individual access:** `kubectl port-forward` (`make port-forward`) needs no gateway, because
  it requires your own kube credentials with port-forward rights in `clusterview-system`.
- **Reducing exposure:** `--enable-pod-logs=false` removes the logs endpoint (and `pods/log`
  can then be dropped from the ClusterRole). `loadBalancerSourceRanges` limits a public
  LoadBalancer to known networks, but that's network-level only, not authentication.

Built-in authentication is deliberately out of scope (see
[Limitations](#limitations-and-future-work)).

## Testing, CI and releases

| Layer | What it covers | Where |
|---|---|---|
| Unit | Aggregation: readiness, phases, filters, requests (init containers and overhead), pod conversion | `internal/cluster` |
| Fake client | HTTP handlers (status codes, filtering, events sorting, logs, SSE); reconciler status-write policy (no-op skips, heartbeat, invalid spec clears counts and stops heartbeats, snapshot failure reported and retried, `status.nodes` bound) with an injectable clock; watch predicates (irrelevant pod/node updates dropped, relevant ones passed) | `internal/server`, `internal/controller` |
| envtest | Real API server: watches drive updates (refreshInterval 1h, so the resync can't explain them), node readiness flips, pod deletion, namespace/selector views, the controller's own status writes and irrelevant pod updates trigger no reconciles, CRD CEL validation and defaulting | `internal/controller/envtest_test.go` |
| e2e (kind) | Image builds and deploys; status matches `kubectl`; reaction to a new pod via watch; RBAC allow/deny matrix; every API endpoint including logs and SSE; UI served | `hack/e2e.sh` |
| Release scripts | Commit-message validation (hook and range modes), version bumps from commit types and breaking-change footers, first release 0.1.0, semver ordering, idempotent re-runs, release-notes grouping by type and PR links (42 checks in throwaway git repos) | `hack/release-scripts_test.sh` |
| Fuzz | `FuzzBuild`: random clusters (quantities, phases, restarts, unscheduled and dangling pods) must keep the aggregation invariants (values within caps, counts add up, filter doesn't change node requests). `FuzzHandler`: arbitrary paths and queries never panic or produce a 5xx, and `/api/` errors are always JSON. Runs 30s per target in CI; failing inputs are uploaded and, once committed under `testdata/fuzz/`, replayed by every `go test` | `internal/cluster`, `internal/server` |

### Pull request → main → release pipeline

```
 pull request (opened / updated)
   └─ ci.yml → checks.yml, on GitHub's merge of the PR into main
        ├─ verify: generated-file drift, lint, unit + envtest + script tests
        ├─ fuzz:   30s per fuzz target
        └─ e2e:    build image, deploy to kind, hack/e2e.sh

 pull request merged into main (by a person, or by GitHub auto-merge / merge queue)
   └─ push to main → tag-release.yml
        tag     : next semver from the Conventional Commits since the last release,
                  annotated tag on that commit (the PR is looked up for the notes)
        release : release.yml: make verify on that commit, image, signature, notes, GitHub release
```

Nothing is merged automatically by these workflows; merging stays a pull request decision. To
make passing checks a precondition, `hack/github-setup.sh` requires the check runs
`checks / Generate, lint, test`, `checks / Fuzz`, `checks / Build image and e2e on kind` and
`Commit messages` on `main`. GitHub's own "auto-merge" option and the merge
queue (`merge_group` is already handled by `ci.yml`) work with this unchanged.

**Commit messages** follow [Conventional Commits](https://www.conventionalcommits.org):
`type(scope): description`, where type is one of `feat`, `fix`, `docs`, `refactor`, `perf`,
`test`, `build`, `ci`, `chore`, `revert` or `style`, and the scope is optional. They're
checked by the `commit-msg` hook (`make hooks`) and by the required *Commit messages* check on
every pull request (`hack/check-commits.sh`). Dependabot writes `build(deps):` and `ci(deps):`
messages.

**Versioning** (`hack/next-version.sh`, [semver](https://semver.org)), from the commits since
the last release:

| Commits include | Bump | Example |
|---|---|---|
| a breaking change: `type!:` or a `BREAKING CHANGE:` footer | major | 0.4.2 → 1.0.0 |
| a `feat` | minor | 0.4.2 → 0.5.0 |
| anything else | patch | 0.4.2 → 0.4.3 |

The first release is **0.1.0**. *Tag release* runs on every push to `main`, i.e. every merged
pull request, whatever the merge method. A manual run (`workflow_dispatch`) does the same for
the current `main`. Tagging is idempotent: an already-tagged commit is skipped. Run
`make version` to see what the current checkout would be released as.

**One version, everywhere.** `internal/version` holds `Version`, `Commit` and `BuildDate`,
set at link time with `-ldflags -X`:

| Build | Version |
|---|---|
| Release (`release.yml`) | the tag's semver, e.g. `0.3.0`, with the tagged commit and its commit time (so rebuilds are reproducible) |
| `make build` / `docker-build` / `dev` / `run` | `git describe`, e.g. `0.3.0`, `0.3.0-4-gabc1234` or `0.3.0-dirty`; `0.0.0-dev.<sha>` before the first tag |
| plain `go build` | `dev` |

It's exposed as `clusterview --version`, in the startup log, in the API server User-Agent
(`clusterview/0.3.0`, visible in audit logs), at `GET /api/version`, in the UI header, in the
`clusterview_build_info{version,commit}` metric, in OCI image labels and in the manifests'
`app.kubernetes.io/version` label. e2e asserts that the API and the label both match the
version the image was built with.

**Releases** (`release.yml`; called by tag-release, or by pushing a `vX.Y.Z` tag by hand):
- Builds `linux/amd64` + `linux/arm64` images, cross-compiled rather than emulated, and pushes
  them to `ghcr.io/<owner>/<repo>` as `X.Y.Z`, `X.Y` and `latest`, with SBOM and provenance
  attestations.
- Signs the image keylessly with cosign.
- Publishes a GitHub release titled `ClusterView X.Y.Z` with a digest-pinned `install.yaml`,
  the sample ClusterViews, and summarized release notes from `hack/release-notes.sh`. The notes
  have a headline for the kind of release, a one-line summary ("4 commits from 1 merged
  branch: 1 addition, 2 fixes, …" plus diff stats), sections by commit type (Breaking changes,
  Added, Fixed, Performance, Documentation, Maintenance) with the scope in bold, the merged
  pull requests, install commands, the image digest and a compare link. Commits from before
  the convention are grouped by their first word.
- Runs `make verify` on the tagged commit first, because `main` may have moved since the pull
  request's checks ran, so nothing is published without passing the gate. (Enable "Require
  branches to be up to date" or the merge queue if you also want e2e to have run against the
  exact merge commit.)
- The notes list every pull request merged since the previous release, with links.
- Attaches `CHANGELOG.md`: the notes of every release, newest first, generated from git
  history by `hack/changelog.sh`. It isn't committed to the repository, since `main` only
  changes through pull requests.

**Repository settings:** run `hack/github-setup.sh` once, with `gh` authenticated as a repo
admin. It is idempotent and sets:
- default `GITHUB_TOKEN` permissions to read-only (every workflow job declares the permissions
  it needs, e.g. `contents: write` to tag, `packages: write` to push images),
- a ruleset on `main`: changes only through pull requests, the Checks jobs and *Commit
  messages* must pass, no force pushes or deletion,
- "Allow auto-merge" (opt-in per pull request) and deleting head branches after merge.

Rulesets need a public repository or a paid plan. Making the GHCR package public is a manual
step in the package settings; the script prints the link.

Tags pushed with `GITHUB_TOKEN` don't trigger workflows, so *Tag release* calls the release
workflow directly. Because it runs on the push to `main` rather than on a pull request event, it
always runs with the base repository's token, including for merged pull requests from forks.
That's why it doesn't need `pull_request_target`, which GitHub restricts on public repositories
by default.

Dependabot keeps Go modules, actions and the base image current.

**Licensing:** the project is MIT. `make lint-licenses` (part of `make lint`, so it runs in CI
and the pre-commit hook) fails the build if any dependency compiled into the binary has a
forbidden, restricted, reciprocal or unknown license. Today every dependency is Apache-2.0,
BSD or MIT/ISC. The image ships all third-party license texts under `/licenses`.

## Supported scale and limits

**Kubernetes limits.** The operator targets clusters within Kubernetes' own tested limits:
5,000 nodes, 150,000 pods and 300,000 containers. Within those, aggregation is an in-memory
pass over the informer cache. It has been exercised on kind (3 nodes) and the `make dev` fake
cluster, not at those limits.

**Memory sizing.** Live memory is about **40 MiB + 6 KB per pod + 6 KB per node**: the 40 MiB
baseline is the operator's resident memory on a small cluster, and the per-object costs are the
measured sizes of trimmed cached objects (see [Caching choices](#design-decisions-and-tradeoffs)).
The default `limits.memory: 512Mi` with `GOMEMLIMIT=460MiB` covers clusters up to about
**50,000 pods** (about 330 MiB live, 290 MiB of it cached objects), leaving about a third of
the limit as headroom for the garbage collector. For larger clusters raise the limit by about 10 MiB per 1,000 pods and keep
`GOMEMLIMIT` at about 90% of it; e.g. the full 150,000-pod limit needs about 1.5 GiB.

**Per-value caps.** Every individual resource value (a node's capacity or allocatable, or one
container's request) is capped before aggregation, and anything larger is reported as the cap.
The caps sit far above current hardware, so in practice they only affect corrupt or hostile
objects. Such objects can exist: the API server accepts very large quantities, and a pod
created with `spec.nodeName` set skips the scheduler but still counts on that node.

| Value | Cap | Largest real-world values today |
|---|---|---|
| CPU | 65,536 cores | ~900–1,800 logical CPUs (largest single-system machines) |
| Memory | 1 PiB | ~32–48 TiB |
| Pods per node | 65,536 | 110 by default, a few hundred when tuned |

The caps are `MaxCPUMilli`, `MaxMemoryBytes` and `MaxPods` in `internal/cluster/build.go`.
Cluster and node totals are sums of capped values, and they saturate at the int64 maximum
rather than wrapping. That can only happen with hostile values, e.g. 300,000 containers each
requesting 1 PiB.

**Other limits:**

| Limit | Value |
|---|---|
| Events per node or pod returned by the API | 100 (newest first) |
| Log lines (`tailLines`) | default 500, max 5,000 |
| Log bytes per non-follow request | 4 MiB |
| Live-update notifications | at most one per second per client |
| Minimum `refreshInterval` | 5s (CEL-validated) |
| Decimal exponent of a resource value | 10⁻¹⁸ to 10³⁰. Larger values are reported as the cap; smaller positive values as one unit |

## Limitations and future work

- **Authentication:** none built in; it's intended to run behind an authenticating gateway
  (see [Security](#security)). A further step would be per-user authorization: forwarding the
  gateway's user identity and using SubjectAccessReview so each person only sees the
  namespaces and logs they could read with `kubectl`.
- **Very large clusters:** `/api/cluster` returns all nodes in one response, and the
  cluster-wide pod cache grows with pod count. For thousands of nodes I'd add pagination and
  consider a metadata-only or namespace-scoped cache per view.
- **Real usage:** integrate metrics-server (when present) to show usage next to requests.
- **Packaging:** Kustomize plus a single rendered `install.yaml` covers the requirement with no
  extra tooling. A Helm chart would be the next step for configurable installs (image, service
  type, flags).

## License

[MIT](LICENSE). Third-party licenses are included in the container image under `/licenses`.
