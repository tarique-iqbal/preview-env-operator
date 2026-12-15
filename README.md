# Preview Environment Operator

`preview-env-operator` is a Kubernetes operator that provisions and tears down isolated **preview environments** for pull
requests and feature branches, all from a single `PreviewEnv` custom resource.

> **Status: beta.** The API is `v1beta1` and versions are `v0.x`, so a minor release may still change it; breaking
> changes are called out in the release notes. The operator is covered by envtest tests and by an end-to-end test on
> kind with a real Gateway. Releases publish a signed multi-arch image and a one-file installer. See
> [Out of scope](#out-of-scope) for what it deliberately leaves to the cluster.

## What it does

You apply one `PreviewEnv` object per pull request. The operator creates everything the preview needs and removes
it again when the preview is deleted or its TTL runs out.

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

- **Isolated:** one namespace per preview with Pod Security `restricted`, a ResourceQuota and a NetworkPolicy.
- **Routed:** one HTTPRoute per preview on a shared Gateway; host conflicts are resolved oldest-first.
- **Self-cleaning:** a finalizer deletes everything on delete; a TTL deletes the preview or scales it to zero.
- **Bounded:** optional caps on active previews, cluster-wide and per namespace.
- **Safe:** never adopts or deletes a namespace it didn't create; no access to Secrets through the API.
- **Observable:** status conditions, Events, Prometheus metrics and Grafana dashboards.

## Example

```yaml
apiVersion: apps.portfolio.dev/v1beta1
kind: PreviewEnv
metadata:
  name: pr-1234
  namespace: team-a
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

```sh
$ kubectl get pe -n team-a
NAME      PHASE   URL                                   EXPIRES   AGE
pr-1234   Ready   https://pr-1234.preview.example.com   23h       58s
```

Every field, the status and the conditions are described in the [API reference](docs/api.md).

## Quick start

You need a cluster with [cert-manager](https://cert-manager.io/), the
[Gateway API](https://gateway-api.sigs.k8s.io/) CRDs (standard channel), a Gateway implementation and a shared
Gateway for the preview domain. [Routing](docs/routing.md#cluster-setup) walks through that setup.

Install the latest release:

```sh
kubectl apply -f https://github.com/tarique-iqbal/preview-env-operator/releases/latest/download/install.yaml
```

Add the operator's flags, at least `--default-gateway=<namespace>/<name>`, to the manager Deployment:
`kubectl edit deployment -n preview-env-operator-system preview-env-operator-controller-manager`. Applying a newer
`install.yaml` resets them; [Configuration](docs/configuration.md#setting-flags) shows a Kustomize overlay that keeps
them across upgrades.

Then create a preview. Replace the host with one under your preview domain:

```sh
kubectl create namespace demo
kubectl apply -f - <<EOF
apiVersion: apps.portfolio.dev/v1beta1
kind: PreviewEnv
metadata:
  name: hello
  namespace: demo
spec:
  source:
    prNumber: 1
  image: nginxinc/nginx-unprivileged:stable-alpine
  port: 8080
  routing:
    host: hello.preview.example.com
EOF
kubectl get pe -n demo -w
```

The webhook warns that `stable-alpine` is a mutable tag; that's fine for a demo. When the phase is `Ready`, the
preview answers at its URL. `kubectl delete pe hello -n demo` removes it with everything it created.

To deploy from source instead: `make docker-build docker-push IMG=<registry>/preview-env-operator:<tag>`, then
`make deploy IMG=…` (remove with `make undeploy`). Releases and how to verify them are described in
[Releasing](docs/releasing.md).

## Use it from CI

[`examples/github-actions/`](examples/github-actions/) has a workflow to copy into an application repository. It
builds the PR's image, applies a PreviewEnv `pr-<number>`, waits for `Ready` and comments the URL on the PR. When
the PR closes, it deletes the PreviewEnv. It comes with least-privilege RBAC and setup steps.

## Documentation

| Document | Covers |
|---|---|
| [API reference](docs/api.md) | fields, defaults, validation, status, conditions, API versions and conversion |
| [Architecture](docs/architecture.md) | components, the reconcile loop, watches, ownership, naming, design trade-offs |
| [Lifecycle](docs/lifecycle.md) | phases, provisioning, TTL and expiry, retention, caps, cleanup, outside changes |
| [Routing](docs/routing.md) | Gateway setup, the HTTPRoute, `RouteConfigured`, host conflicts, troubleshooting |
| [Security](docs/security.md) | isolation, Pod Security, quotas, NetworkPolicy, admission policies, RBAC |
| [Configuration](docs/configuration.md) | every manager flag, with examples |
| [Observability](docs/observability.md) | Events, metrics, scraping, dashboards, logs, queries |
| [Development](docs/development.md) | building, the three test layers, CI, project layout, making changes |
| [Releasing](docs/releasing.md) | versioning, cutting a release, the release workflow, verifying signatures and SBOMs |

## Development

```sh
make manifests generate   # regenerate CRD/RBAC/webhook YAML and deepcopy code after API changes
make test                 # unit + envtest tests (real kube-apiserver and etcd)
make lint                 # golangci-lint
make lint-workflows       # actionlint on the GitHub workflows and the example
make verify               # fail if generated files or go.mod are out of date
make vulncheck            # govulncheck
make test-e2e             # kind cluster with Envoy Gateway, run test/e2e, delete the cluster
```

Go 1.26 (the toolchain is pinned in `go.mod`), plus Docker, kubectl and kind for the end-to-end tests. Details in
[Development](docs/development.md).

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
- [x] Release engineering: multi-arch image, govulncheck, semver releases, signed images with SBOM

## Out of scope

- **Multi-tenant RBAC:** who may create PreviewEnvs in which namespaces is left to the cluster's own RBAC.
- **TLS and DNS for preview hosts:** TLS ends at the shared Gateway with a wildcard certificate, and a wildcard DNS
  record points at the Gateway.
