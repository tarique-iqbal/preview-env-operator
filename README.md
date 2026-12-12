# Preview Environment Operator

`preview-env-operator` is a Kubernetes operator that provisions and tears down isolated **preview environments** for pull
requests and feature branches, all from a single `PreviewEnv` custom resource.

> **Status: early development.** The API, the webhooks, the reconciler and its metrics work. They are covered by
> envtest tests and by an end-to-end test on kind with a real Gateway. Release packaging is still to come. See
> [Roadmap](#roadmap).

## What it does

You apply one `PreviewEnv` object per pull request. The operator creates everything the preview needs
and removes it again when the preview is deleted or its TTL runs out.

```
PreviewEnv "pr-1234"  ──▶  preview-env-operator
                              │
                              ├─ Namespace       isolated namespace for the preview
                              ├─ Deployment      runs the PR's container image
                              ├─ Service         stable in-cluster address
                              ├─ HTTPRoute       public hostname via Gateway API
                              ├─ ResourceQuota   CPU/memory cap per preview
                              └─ NetworkPolicy   isolates previews from each other

PreviewEnv "pr-1234"  ◀──  status: phase, url, conditions
```

## API

`apps.portfolio.dev/v1beta1`, short names `pe` and `preview`:

```yaml
apiVersion: apps.portfolio.dev/v1beta1
kind: PreviewEnv
metadata:
  name: pr-1234
spec:
  source:
    prNumber: 1234
    branch: feature/login
  image: ghcr.io/example/app:sha-abc123
  routing:
    host: pr-1234.preview.example.com
  expiration:
    ttlSeconds: 86400        # 1 day
```

| Field | Required | Default | Rules |
|---|---|---|---|
| `source.branch`, `source.prNumber` | at least one | — | can't change after creation |
| `image` | yes | — | no whitespace, ≤ 512 characters |
| `replicas` | | `1` | 0–10 (0 pauses the preview) |
| `port` | | `8080` | 1–65535 |
| `expiration.ttlSeconds` | | `259200` (3 days) | 3600 (1 h) – 2592000 (30 d) |
| `expiration.action` | | `Delete` | `Delete` or `ScaleToZero` |
| `routing.host` | yes | — | lowercase DNS name, no wildcard, labels ≤ 63 characters |
| `routing.gatewayRef` | | operator default | `name`, optional `namespace` |
| `env` | | — | plain `name`/`value` pairs only (no Secret references), unique names, ≤ 64 |
| `configMapRefs` | | — | ConfigMaps exposed as environment variables, ≤ 16 |

The API server enforces all of these when the object is applied, through OpenAPI and CEL rules on the CRD.

```sh
kubectl get pe                # PHASE, URL, EXPIRES, AGE
kubectl get pe -o wide        # adds IMAGE
kubectl explain pe.spec       # field documentation
```

### API versions

- **`v1beta1`** is the current version and the one stored in etcd.
- **`v1alpha1`** is **deprecated** and still served, so kubectl prints a warning when it's used. It has a flat
  shape (`branch`, `prNumber`, `ingressHost`, `ttlSeconds`, `envVars` as a map, `configMaps`). The conversion
  webhook translates it to and from `v1beta1`.
- **Conversion is lossless in both directions.** v1alpha1 has no field for `port`, `expiration.action`,
  `routing.gatewayRef` or the order of `env`. When an object is read as v1alpha1, those values are kept in the
  annotation `previewenv.portfolio.dev/conversion-data` and restored when it's written back, so editing a preview
  through v1alpha1 doesn't reset them. A fuzz test round-trips 1000 random objects in each direction.

## Architecture

How a request reaches a preview. The operator writes the objects on the right; the Gateway and Kubernetes do the
rest:

```
browser ──► shared Gateway (Envoy Gateway, Istio, Cilium, …)   one wildcard listener, *.preview.example.com
              │  matches the Host header against HTTPRoutes
              ▼
            HTTPRoute  preview-default-pr-1234/app ─┐
              ▼                                     │  all in the preview's own namespace,
            Service app ──► pods of Deployment app  │  capped by a ResourceQuota and
                                                    │  fenced off by a NetworkPolicy
            ────────────────────────────────────────┘
```

What one reconcile of a PreviewEnv does:

```
get PreviewEnv ──► being deleted? ──► cleanup: delete namespace, wait, release finalizer
      │
      ├─ add finalizer (before anything is created)
      ├─ TTL ran out? ──► Delete: delete the PreviewEnv   ScaleToZero: replicas 0, phase Expired
      ├─ create the namespace, or verify it is ours (never adopt someone else's)
      ├─ server-side apply: ResourceQuota, NetworkPolicy, Deployment, Service
      ├─ routing: no Gateway / host held by an older preview? ──► no route, phase Failed
      │           otherwise apply the HTTPRoute and read the Gateway's answer
      ├─ write status only if it changed; emit an Event and update metrics on phase changes
      └─ requeue at the exact moment the TTL runs out
```

Children are watched too: a deleted Deployment, a rejected route or a removed namespace triggers a reconcile, and
predicates filter out changes that don't matter.

## Design

- **Level-triggered, idempotent reconcile.** Child resources are applied with server-side apply or
  deterministic create/update checks. Reconciling unchanged state makes no writes.
- **One namespace per preview**, `preview-<namespace>-<name>`, with Pod Security `restricted` enforced. Images
  must run as a non-root user: the stock `nginx` image is rejected, `nginxinc/nginx-unprivileged` works.
- **Cleanup with a finalizer** (`previewenv.portfolio.dev/cleanup`). Owner references can't cross namespaces, so
  children are tracked by labels and an owner annotation instead. On deletion the operator deletes the preview
  namespace, and with it everything inside, then releases the finalizer. If the namespace is still terminating
  after `--cleanup-timeout` (default 10m), the finalizer is released anyway, so nothing hangs forever.
- **Namespace safety.** An existing namespace that the operator didn't create for this PreviewEnv is never
  adopted, changed or deleted. The PreviewEnv reports `Failed` with reason `NamespaceConflict` instead.
- **Host conflicts.** Two previews can't share a host. The webhook rejects duplicates at admission, and the
  controller has the final say: the oldest PreviewEnv keeps the host, the others report `Failed` with reason
  `HostConflict` and get no route. When the owner is deleted or moves, the next in line takes over.
- **TTL expiry.** Each reconcile computes the remaining lifetime and requeues for exactly that moment. On
  expiry the preview is deleted (`Delete`, the default) or scaled to zero and marked `Expired` (`ScaleToZero`).
- **Status through the status subresource only.** It reports `phase` (`Pending`, `Provisioning`, `Ready`,
  `Expired` or `Failed`), `url`, `observedGeneration` and the `Ready`, `RouteConfigured` and `QuotaApplied`
  conditions.
- **Validation at admission.** CEL rules on the CRD schema reject invalid hostnames, bad TTLs and similar
  errors. Webhooks handle only the checks that CEL can't express.
- **Caps on active previews** (`--max-previews`, `--max-previews-per-namespace`). A preview that would go over a
  cap creates nothing and waits in `Pending` with reason `LimitReached`. Waiting previews are admitted oldest first
  as soon as a slot frees up, and running previews are never torn down, not even when the cap is lowered. Every
  provisioned preview counts, including `Failed` and `Expired` ones, because each holds a namespace. The count comes
  from the operator's cache, so in a rare race the cap can briefly be exceeded by one: it is a fair-use limit, not
  a hard guarantee.
- **Retention of expired previews.** A preview that expired with `ScaleToZero` keeps its namespace for
  `--expired-retention` (default 7 days) and is then deleted. Raising its TTL before then brings it back and moves
  the deletion time.
- **Versioned API.** `v1beta1` is the hub and storage version. `v1alpha1` is a spoke that converts through
  the conversion webhook and round-trips without loss.

## Trade-offs

- **One namespace per preview, not one shared namespace.** A namespace is the unit Kubernetes already isolates:
  quotas, NetworkPolicies, Pod Security and RBAC all attach to it, and deleting it removes everything at once. The
  cost is that the operator needs cluster-wide permission to create and delete namespaces.
- **Labels, an annotation and a finalizer instead of owner references.** Owner references can't point from one
  namespace to another, or from a Namespace to a namespaced object. So the operator watches children by label, maps
  them back through an owner annotation, and cleans up through its finalizer. The cost is code that Kubernetes'
  garbage collector would otherwise provide.
- **Server-side apply for children.** The operator states the fields it owns, and the API server merges them. That
  makes reconcile idempotent without read-compare-update code, and leaves fields owned by others alone. It still
  sends a request per child per reconcile, which is fine at preview scale.
- **CEL first, webhooks second.** Rules on the CRD schema run inside the API server, need no running operator and
  can't be bypassed. Webhooks handle only what CEL can't see: operator flags and other objects.
- **The controller decides host conflicts.** A webhook can't check atomically, because two creates can race. The
  controller applies one deterministic rule, oldest wins, so all contenders agree without coordination.
- **Fail fast without the Gateway API.** A preview without routing is not useful, so the operator refuses to start
  rather than run half-working.
- **Kustomize now, Helm later.** Kustomize is what Kubebuilder generates and keeps in sync with the code. A Helm
  chart will be generated from it once the API is stable.

## Roadmap

- [x] Project scaffold: API versions `v1alpha1` / `v1beta1`, conversion, defaulting and validating webhooks
- [x] `v1beta1` spec, status and CEL validation
- [x] `v1alpha1` fields and lossless hub/spoke conversion
- [x] Webhook defaulting and validation
- [x] Reconciler: finalizer, child resources, status and conditions, TTL requeue, watch predicates
- [x] Gateway API routing and host conflict resolution
- [x] Prometheus metrics, ServiceMonitor, Grafana dashboard
- [x] End-to-end test on kind: routing and cleanup
- [x] Limits: caps on active previews, retention of expired previews
- [x] Example GitHub Actions workflow: a preview per pull request
- [ ] Release engineering: multi-arch image, govulncheck, semver releases
- [ ] Helm chart

## Development

### Prerequisites

- Go 1.26. `go.mod` pins `toolchain go1.26.11`, and an older local Go downloads it automatically
  (`GOTOOLCHAIN=auto`).
- Docker, kubectl and [kind](https://kind.sigs.k8s.io/) for the end-to-end tests.
- A Kubernetes cluster with [cert-manager](https://cert-manager.io/) (webhook certificates) and the
  [Gateway API](https://gateway-api.sigs.k8s.io/) CRDs plus a Gateway implementation (routing). See
  [Routing](#routing).

Tools such as controller-gen, kustomize, setup-envtest and golangci-lint are installed into `bin/` by the
Makefile on first use.

### Common tasks

```sh
make manifests generate   # regenerate CRD/RBAC/webhook YAML and deepcopy code after API changes
make test                 # unit + envtest integration tests (real kube-apiserver and etcd)
make lint                 # golangci-lint
make lint-workflows       # actionlint on the GitHub workflows and the example (with shellcheck, if installed)
make run                  # run the manager against the current kubeconfig
make test-e2e             # create a kind cluster, run test/e2e, delete the cluster
```

Run a single envtest suite or spec:

```sh
export KUBEBUILDER_ASSETS="$(bin/setup-envtest use 1.37 --bin-dir "$(pwd)/bin" -p path)"
go test ./internal/controller/ -v -ginkgo.focus "PreviewEnv Controller"
```

### Project layout

```
preview-env-operator/
├── api/
│   ├── v1alpha1/              v1alpha1 types (spoke, deprecated)
│   │                          conversion to/from v1beta1, with conversion and fuzz tests
│   └── v1beta1/               v1beta1 types (hub, storage version), CRD schema tests
├── cmd/
│   └── main.go                manager entry point: registers the controller and webhooks
├── config/                    Kustomize manifests
│   ├── crd/                   generated CRD, conversion webhook patch
│   ├── default/               entry point that combines the pieces below
│   ├── manager/               the operator's Deployment
│   ├── rbac/                  generated permissions
│   ├── webhook/               webhook Service and configuration
│   ├── certmanager/           TLS certificates for the webhooks
│   ├── prometheus/            ServiceMonitor for metrics
│   ├── network-policy/        restricts traffic to the operator
│   └── samples/               example PreviewEnvs (v1alpha1 and v1beta1)
├── internal/
│   ├── controller/            PreviewEnv reconciler: child resources, routing, status, cleanup
│   ├── index/                 cache field index on spec.routing.host
│   ├── metrics/               custom Prometheus metrics
│   └── webhook/v1beta1/       defaulting and validating webhooks, conversion envtests
├── test/
│   ├── e2e/                   end-to-end suite on kind (build tag e2e)
│   └── utils/                 e2e helpers
├── examples/
│   └── github-actions/        PR workflow example: preview per pull request, its RBAC and setup
├── grafana/                   Grafana dashboards (generated by the Kubebuilder grafana plugin)
├── hack/                      code-generation header
├── Dockerfile
├── Makefile
└── PROJECT                    Kubebuilder metadata (generated)
```

## Routing

The operator doesn't run a Gateway. It attaches one HTTPRoute per preview to a shared Gateway that the cluster
admin provides:

1. Install the Gateway API CRDs (standard channel) and a Gateway implementation, such as Envoy Gateway, Istio or
   Cilium. **The operator refuses to start without the CRDs.**
2. Create a Gateway that accepts routes from preview namespaces. The operator labels each one
   `previewenv.portfolio.dev/preview: "true"`. TLS ends at the Gateway, so `status.url` is always `https://`.

   ```yaml
   apiVersion: gateway.networking.k8s.io/v1
   kind: Gateway
   metadata:
     name: preview
     namespace: gateway-system
   spec:
     gatewayClassName: <your-gateway-class>
     listeners:
       - name: https
         protocol: HTTPS
         port: 443
         hostname: "*.preview.example.com"
         tls:
           certificateRefs:
             - name: preview-wildcard-tls
         allowedRoutes:
           namespaces:
             from: Selector
             selector:
               matchLabels:
                 previewenv.portfolio.dev/preview: "true"
   ```
3. Point the operator at it with `--default-gateway=gateway-system/preview`, or set `spec.routing.gatewayRef` in
   each PreviewEnv.

**Where the Gateway's proxies run matters.** Each preview's NetworkPolicy admits traffic only from its own
namespace and from the Gateway's namespace. Istio and Cilium run their proxies in the Gateway's namespace by
default. Envoy Gateway runs them in `envoy-gateway-system`, so add that namespace with
`--allowed-ingress-namespaces=envoy-gateway-system`, as the end-to-end test does.

`RouteConfigured` reports what the Gateway answered:

| Reason | Meaning |
|---|---|
| `Accepted` | the Gateway accepted the route; `status.url` is set |
| `Pending` | the Gateway hasn't answered yet |
| `NoGateway` | no `gatewayRef` and no `--default-gateway` (phase `Failed`) |
| `HostConflict` | an older PreviewEnv holds the host (phase `Failed`) |
| the Gateway's own reason, e.g. `NotAllowedByListeners` | the Gateway rejected the route (phase `Failed`) |

## Use it from CI

[`examples/github-actions/`](examples/github-actions/) has a workflow to copy into an application repository. It
builds the PR's image, applies a PreviewEnv `pr-<number>`, waits for `Ready` and comments the URL on the PR. When
the PR closes, it deletes the PreviewEnv. The example also has least-privilege RBAC for the workflow and setup
steps. CI keeps it honest: actionlint checks the workflow, a test creates its PreviewEnv against the real CRD, and
the end-to-end test checks the RBAC.

## Configuration

Operator policy is set by the cluster admin through manager flags, not in the PreviewEnv API. Add them to the
manager's `args` in `config/manager/manager.yaml`.

| Flag | Default | Meaning |
|---|---|---|
| `--default-gateway` | none | Gateway written into PreviewEnvs that don't set `spec.routing.gatewayRef`, as `<namespace>/<name>` |
| `--allowed-image-registries` | all | comma-separated image prefixes, each ending in `/`, that images must start with |
| `--allowed-host-suffixes` | all | comma-separated domains that hosts must be subdomains of |
| `--allowed-ingress-namespaces` | none | comma-separated namespaces whose pods may reach previews, besides the Gateway's namespace |
| `--max-previews` | `0` (no limit) | active previews in the cluster |
| `--max-previews-per-namespace` | `0` (no limit) | active previews per PreviewEnv namespace |
| `--expired-retention` | `168h` | how long an `Expired` (ScaleToZero) preview is kept before it is deleted; `0` keeps it forever |
| `--cleanup-timeout` | `10m` | how long deletion waits for the preview namespace before releasing the finalizer anyway |

The rest are Kubebuilder's standard flags: metrics, health probes, leader election and webhook certificates. Run
the manager with `--help` to list them.

## Observability

The operator serves Prometheus metrics on its `/metrics` endpoint (HTTPS, with authentication). Besides
controller-runtime's own metrics, such as `controller_runtime_reconcile_time_seconds` and `workqueue_depth`, it
adds:

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `previewenv_previews` | gauge | `phase` | PreviewEnvs per phase, counted when scraped |
| `previewenv_time_to_ready_seconds` | histogram | | from creation to the first `Ready` |
| `previewenv_expirations_total` | counter | `action` (`Delete`, `ScaleToZero`, `RetentionEnded`) | TTL expiries, and deletions after the retention period |
| `previewenv_cleanups_total` | counter | `result` (`Completed`, `TimedOut`) | finished cleanups |
| `previewenv_conflicts_total` | counter | `reason` (`NamespaceConflict`, `HostConflict`) | conflicts |

None of them has a per-preview label, so the number of time series doesn't grow with the number of previews.

- **ServiceMonitor:** `config/prometheus/monitor.yaml` is off by default, because it needs the Prometheus Operator
  CRDs. To enable it, uncomment `- ../prometheus` in `config/default/kustomization.yaml`.
- **Dashboards:** `grafana/` holds dashboards for the controller runtime, the operator's resource use and the
  metrics above. Import the JSON files into Grafana. To change the custom panels, edit
  `grafana/custom-metrics/config.yaml` and run `bin/kubebuilder edit --plugins grafana.kubebuilder.io/v1-alpha`.

## Out of scope

- **Multi-tenant RBAC:** who may create PreviewEnvs in which namespaces is left to the cluster's own RBAC.
- **TLS for preview hosts:** TLS is expected to end at the shared Gateway, with a wildcard certificate.
- **DNS:** a wildcard DNS record for the preview domain is expected to point at the Gateway.

## Deploy

```sh
make docker-build docker-push IMG=<registry>/preview-env-operator:<tag>
make install                                   # install the CRDs
make deploy IMG=<registry>/preview-env-operator:<tag>
kubectl apply -k config/samples/               # create sample PreviewEnvs
```

Remove everything:

```sh
kubectl delete -k config/samples/
make undeploy
make uninstall
```

To build a single-file installer, run `make build-installer IMG=<registry>/preview-env-operator:<tag>`.
It writes `dist/install.yaml`.
