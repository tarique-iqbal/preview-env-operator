# Preview Environment Operator

`preview-env-operator` is a Kubernetes operator that provisions and tears down isolated **preview environments** for pull
requests and feature branches, all from a single `PreviewEnv` custom resource.

> **Status: early development.** The `PreviewEnv` API is defined: two versions, CEL validation and a lossless
> conversion webhook. The reconciler doesn't create any resources yet. See [Roadmap](#roadmap).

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

## Design

- **Level-triggered, idempotent reconcile.** Child resources are applied with server-side apply or
  deterministic create/update checks. Reconciling unchanged state makes no writes.
- **Ordered cleanup with a finalizer** (`previewenv.portfolio.dev/cleanup`). A preview's resources live in
  their own namespace, and owner references can't cross namespaces. So cleanup goes through the finalizer: it
  deletes the preview namespace, and with it everything inside, before the finalizer is released. Cleanup must
  not leave a stuck finalizer when an external dependency is down.
- **TTL expiry.** Each reconcile computes the remaining lifetime and requeues for exactly that moment. On
  expiry the preview is deleted (`Delete`, the default) or scaled to zero and marked `Expired` (`ScaleToZero`).
- **Status through the status subresource only.** It reports `phase` (`Pending`, `Provisioning`, `Ready`,
  `Expired` or `Failed`), `url`, `observedGeneration` and the `Ready`, `RouteConfigured` and `QuotaApplied`
  conditions.
- **Validation at admission.** CEL rules on the CRD schema reject invalid hostnames, bad TTLs and similar
  errors. Webhooks handle only the checks that CEL can't express.
- **Versioned API.** `v1beta1` is the hub and storage version. `v1alpha1` is a spoke that converts through
  the conversion webhook and round-trips without loss.

## Roadmap

- [x] Project scaffold: API versions `v1alpha1` / `v1beta1`, conversion, defaulting and validating webhooks
- [x] `v1beta1` spec, status and CEL validation
- [x] `v1alpha1` fields and lossless hub/spoke conversion
- [ ] Webhook defaulting and validation
- [ ] Reconciler: finalizer, child resources, status and conditions, TTL requeue, watch predicates
- [ ] Prometheus metrics, ServiceMonitor, Grafana dashboard
- [ ] End-to-end test on kind: routing and cleanup

## Development

### Prerequisites

- Go 1.26. `go.mod` pins `toolchain go1.26.11`, and an older local Go downloads it automatically
  (`GOTOOLCHAIN=auto`).
- Docker, kubectl and [kind](https://kind.sigs.k8s.io/) for the end-to-end tests.
- A Kubernetes cluster with [cert-manager](https://cert-manager.io/) (webhook certificates) and the
  [Gateway API](https://gateway-api.sigs.k8s.io/) CRDs plus a Gateway implementation (routing).

Tools such as controller-gen, kustomize, setup-envtest and golangci-lint are installed into `bin/` by the
Makefile on first use.

### Common tasks

```sh
make manifests generate   # regenerate CRD/RBAC/webhook YAML and deepcopy code after API changes
make test                 # unit + envtest integration tests (real kube-apiserver and etcd)
make lint                 # golangci-lint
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
│   ├── controller/            PreviewEnv reconciler
│   └── webhook/v1beta1/       defaulting and validating webhooks, conversion envtests
├── test/
│   ├── e2e/                   end-to-end suite on kind (build tag e2e)
│   └── utils/                 e2e helpers
├── hack/                      code-generation header
├── Dockerfile
├── Makefile
└── PROJECT                    Kubebuilder metadata (generated)
```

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
