# Preview Environment Operator

`preview-env-operator` is a Kubernetes operator that provisions and tears down isolated **preview environments** for pull
requests and feature branches, all from a single `PreviewEnv` custom resource.

> **Status: early development.** The project scaffold, the API versions and the webhooks are in place.
> The `PreviewEnv` fields and the reconcile logic are being built. See [Roadmap](#roadmap).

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

Planned shape of the resource (`apps.portfolio.dev/v1beta1`). The fields are not final yet:

```yaml
apiVersion: apps.portfolio.dev/v1beta1
kind: PreviewEnv
metadata:
  name: pr-1234
spec:
  source:
    prNumber: 1234
  image: ghcr.io/example/app:sha-abc123
  routing:
    host: pr-1234.preview.example.com
  expiration:
    ttlSeconds: 86400        # 24h
```

## Design

- **Level-triggered, idempotent reconcile.** Child resources are applied with server-side apply or
  deterministic create/update checks. Reconciling unchanged state makes no writes.
- **Ordered cleanup with a finalizer** (`previewenv.portfolio.dev/cleanup`). In-namespace children carry
  owner references and are garbage-collected. Cross-namespace or external resources are removed before the
  finalizer is released. Cleanup must not leave a stuck finalizer when an external dependency is down.
- **TTL expiry.** Each reconcile computes the remaining lifetime and requeues for exactly that moment. On
  expiry the preview is either deleted or scaled to zero and marked `Expired`.
- **Status through the status subresource only.** It reports `phase` (`Pending`, `Provisioning`, `Ready`,
  `Expired` or `Failed`), `url`, `observedGeneration` and the `Ready`, `RouteConfigured` and `QuotaApplied`
  conditions.
- **Validation at admission.** CEL rules on the CRD schema reject invalid hostnames, bad TTLs and similar
  errors. Webhooks handle only the checks that CEL can't express.
- **Versioned API.** `v1beta1` is the hub and storage version. `v1alpha1` is a spoke that converts through
  the conversion webhook and round-trips without loss.

## Roadmap

- [x] Project scaffold: API versions `v1alpha1` / `v1beta1`, conversion, defaulting and validating webhooks
- [ ] `v1beta1` spec, status and CEL validation
- [ ] `v1alpha1` fields and lossless hub/spoke conversion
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
export KUBEBUILDER_ASSETS="$(bin/setup-envtest use 1.37 --bin-dir bin -p path)"
go test ./internal/controller/ -v -ginkgo.focus "PreviewEnv Controller"
```

### Project layout

```
api/v1alpha1/            v1alpha1 types (spoke) and conversion to/from the hub
api/v1beta1/             v1beta1 types (hub, storage version)
internal/controller/     PreviewEnv reconciler
internal/webhook/v1beta1 defaulting, validating and conversion webhooks
config/                  Kustomize manifests (CRD, RBAC, manager, webhook, cert-manager, samples)
test/e2e/                end-to-end suite (build tag e2e)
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
