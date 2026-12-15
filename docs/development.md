# Development

How to build, test and change the operator. Back to the [README](../README.md).

- [Prerequisites](#prerequisites)
- [Common tasks](#common-tasks)
- [Running locally](#running-locally)
- [Tests](#tests)
- [Continuous integration](#continuous-integration)
- [Project layout](#project-layout)
- [Making changes](#making-changes)

## Prerequisites

- **Go 1.26.** `go.mod` pins `toolchain go1.26.12`; an older local Go downloads it automatically
  (`GOTOOLCHAIN=auto`). Don't fall back to go1.26.0: its `go test -coverprofile` fails on packages without tests.
- **Docker, kubectl and [kind](https://kind.sigs.k8s.io/)** for the end-to-end tests.
- **For a real cluster:** cert-manager, the Gateway API CRDs and a Gateway implementation
  (see [Routing](routing.md#cluster-setup)).

The Makefile installs controller-gen, kustomize, setup-envtest, golangci-lint, actionlint and govulncheck into `bin/`
on first use, pinned to the versions in the Makefile. The Kubernetes test binaries (kube-apiserver, etcd) go into `bin/k8s/`.

## Common tasks

```sh
make manifests generate    # regenerate CRD/RBAC/webhook YAML and deepcopy code after API or marker changes
make fmt vet               # go fmt, go vet
make test                  # unit + envtest tests (runs manifests, generate, fmt, vet first)
make lint                  # golangci-lint, built with the plugins in .custom-gcl.yml
make lint-fix              # golangci-lint with automatic fixes
make lint-workflows        # actionlint on .github/workflows/ and examples/ (shellcheck when installed)
make verify                # fail if generated files, formatting or go.mod/go.sum are out of date (clean tree)
make vulncheck             # govulncheck: known vulnerabilities in code the manager calls
make run                   # run the manager against the current kubeconfig
make test-e2e              # kind cluster → e2e suite → delete the cluster
make docker-build IMG=…    # build the manager image for the local platform
make docker-buildx IMG=…   # build and push for linux/amd64 and linux/arm64
make build-installer IMG=… # write dist/install.yaml
```

## Running locally

`make run` runs the manager on your machine against the current kubeconfig, with webhooks enabled. Webhooks need
certificates and an endpoint the API server can reach, so for a quick loop disable them:

```sh
make install                                   # CRDs into the cluster
ENABLE_WEBHOOKS=false go run ./cmd/main.go     # add flags as needed
kubectl apply -f config/samples/apps_v1beta1_previewenv.yaml
```

Without webhooks, `--default-gateway` isn't applied, so set `spec.routing.gatewayRef` in the PreviewEnv, and
v1alpha1 objects can't be converted. The cluster still needs the Gateway API CRDs, or the manager exits at startup.

## Tests

There are three layers, from fast to realistic.

### Unit tests

Plain Go tests next to the code, for pure logic: naming, the desired child objects, the status computation, route
status parsing, the host owner and cap admission rules, event handlers (with a fake client), webhook helpers,
conversion round-trips including a fuzz test, and the metrics collector.

### envtest

Each package with Kubernetes behavior has one Ginkgo suite (`suite_test.go`) that starts a real kube-apiserver and
etcd from `bin/k8s/` (Kubernetes 1.37). No kubelet or controllers run, so the tests play their part: they mark the
Deployment available, write the HTTPRoute's `status.parents` like a Gateway would, and finalize namespaces. Time
comes from a fake clock, so TTL, retention and cleanup timeouts are tested without waiting.

| Suite | Covers |
|---|---|
| `api/v1beta1` | the CRD schema: defaults, CEL rules, immutability; and the PR workflow example's manifest against the CRD |
| `internal/controller` | the reconciler: provisioning, idempotency, updates, TTL, ScaleToZero, retention, cleanup and its timeout, routing, host conflicts, caps, NetworkPolicy, metrics |
| `internal/webhook/v1beta1` | defaulting and validation through real admission, conversion through the real conversion webhook |

The controller suite registers only v1beta1, because with both versions envtest would wire up a conversion webhook
that the suite doesn't run. It loads the HTTPRoute CRD from the Gateway API module in the Go module cache.

Run one suite or one spec:

```sh
export KUBEBUILDER_ASSETS="$(bin/setup-envtest use 1.37 --bin-dir "$(pwd)/bin" -p path)"
go test ./internal/controller/ -v -ginkgo.focus "cluster-wide cap"
```

### End-to-end

`make test-e2e` runs `test/e2e` (build tag `e2e`) against a real cluster:

1. creates the kind cluster `preview-env-operator-test-e2e` (override with `KIND_CLUSTER`);
2. builds the manager image and loads it into kind;
3. installs cert-manager, the standard Gateway API CRDs and Envoy Gateway (without the experimental Gateway API
   CRDs bundled in its manifest, which the standard CRDs' safe-upgrades policy refuses);
4. deploys the operator with `make deploy`, then adds the args
   `--default-gateway=gateway-system/preview --allowed-ingress-namespaces=envoy-gateway-system`;
5. creates a GatewayClass, an EnvoyProxy with a ClusterIP Service (kind has no load balancer) and the Gateway;
6. runs the specs;
7. deletes the cluster. It's left behind when the suite fails, for debugging.

| Spec | Proves |
|---|---|
| manager runs, metrics served, webhook certificates injected | the deployment works |
| a preview becomes `Ready` with the defaulted Gateway and an `https://` URL | provisioning end to end |
| the host returns 200 through Envoy; an unknown host returns 404 | routing, and the NetworkPolicy admitting Envoy's proxies |
| a direct request from another namespace doesn't connect | network isolation (skipped if the CNI doesn't enforce policies) |
| a duplicate host is rejected | the validating webhook over real TLS |
| a v1alpha1 PreviewEnv becomes `Ready` | the conversion webhook |
| `previewenv_*` metrics appear in a scrape | metrics |
| the example workflow's ServiceAccount can manage PreviewEnvs but not Secrets | the example RBAC |
| deleting the previews removes their namespaces; the host returns 404 | cleanup |

Skip installing a dependency that's already there with `CERT_MANAGER_INSTALL_SKIP=true`,
`GATEWAY_API_INSTALL_SKIP=true` or `ENVOY_GATEWAY_INSTALL_SKIP=true`.

Two practical notes:

- On Linux, running it next to another kind cluster can exhaust `fs.inotify.max_user_instances`, and kube-proxy fails
  with "too many open files". Raise the limit or stop the other cluster.
- `make deploy` rewrites the image in `config/manager/kustomization.yaml`. Restore it before committing.

## Continuous integration

`.github/workflows/ci.yml` runs on pushes to `main` and on pull requests. It calls three reusable workflows:

```
lint ─┐
      ├──► e2e
test ─┘
```

| Workflow | Runs |
|---|---|
| `lint.yml` | `make verify`, `make lint-config`, `make lint`, `make lint-workflows`, `make vulncheck` |
| `test.yml` | `make test` |
| `test-e2e.yml` | `make test-e2e` on a kind cluster (kind pinned) |

The end-to-end job runs only when lint and tests pass. A newer push to the same ref cancels the running pipeline.
Each workflow can also be started by hand from the Actions tab. Jobs run on `ubuntu-24.04`, and actions are pinned to
commit SHAs. On a pull request the checks appear as `Lint / static`, `Tests / envtest` and `E2E Tests / kind`.

Besides CI:

| Workflow | Runs |
|---|---|
| `govulncheck.yml` | `make vulncheck` weekly, because new vulnerabilities appear without code changes |
| `release.yml` | on a `v*` tag: the CI workflows again, then the multi-arch image and the GitHub Release ([Releasing](releasing.md)) |

Dependabot opens monthly pull requests for the actions and the Go modules.

`make verify` fails when someone changed a `+kubebuilder` marker or an import without regenerating: run
`make manifests generate fmt && go mod tidy` and commit the result. It needs a clean working tree, as in CI.

## Project layout

```
preview-env-operator/
├── api/
│   ├── v1alpha1/              v1alpha1 types (spoke, deprecated), conversion and fuzz tests
│   └── v1beta1/               v1beta1 types (hub, storage version), schema and example tests
├── cmd/main.go                manager: flags, cache, controller, webhooks, metrics, startup checks
├── config/                    Kustomize manifests
│   ├── crd/                   generated CRD, conversion webhook patch
│   ├── default/               entry point that combines the pieces below
│   ├── manager/               the operator's Deployment (flags go here)
│   ├── rbac/                  generated ClusterRole, editor/viewer/admin roles, metrics reader
│   ├── webhook/               webhook Service and configurations
│   ├── certmanager/           webhook certificates
│   ├── prometheus/            ServiceMonitor (off by default)
│   ├── network-policy/        traffic rules for the manager (off by default)
│   └── samples/               example PreviewEnvs (v1alpha1 and v1beta1)
├── docs/                      these documents
├── examples/github-actions/   PR workflow example, its RBAC and setup
├── grafana/                   dashboards generated by the Kubebuilder grafana plugin
├── hack/                      code-generation header, release notes script
├── internal/
│   ├── controller/            reconciler: children, routing, caps, status, cleanup, watches
│   ├── index/                 field index on spec.routing.host
│   ├── metrics/               custom Prometheus metrics
│   └── webhook/v1beta1/       defaulting, validation, conversion tests
├── test/
│   ├── e2e/                   end-to-end suite (build tag e2e)
│   └── utils/                 e2e helpers: kind, cert-manager, Gateway API, Envoy Gateway
├── Dockerfile, Makefile
└── PROJECT                    Kubebuilder metadata (generated)
```

Inside `internal/controller/`:

| File | Responsibility |
|---|---|
| `previewenv_controller.go` | `Reconcile`, namespace creation, applying children, status writes, watches, cache config |
| `resources.go` | desired state of every child |
| `naming.go` | namespace name, ownership labels and annotations |
| `status.go` | phase and conditions from what was observed |
| `routing.go` | route status parsing, host owner, host-peer wake-ups |
| `limits.go` | cap admission rule, waiting-preview wake-ups |
| `cleanup.go` | deletion and the finalizer |
| `predicates.go` | which events trigger a reconcile |

## Making changes

- **Generated files are never edited by hand:** `config/crd/bases/`, `config/rbac/role.yaml`,
  `config/webhook/manifests.yaml`, `zz_generated.*.go` and `PROJECT`. Change the markers or types and run
  `make manifests generate`.
- **Keep the `// +kubebuilder:scaffold:*` markers**; the Kubebuilder CLI inserts code there.
- **A new spec field** goes into `api/v1beta1`, with validation as CEL or OpenAPI markers where possible. It needs
  conversion code in `api/v1alpha1/previewenv_conversion.go` (kept in the conversion-data annotation if v1alpha1
  can't express it), so that v1alpha1 round-trips stay lossless. Add schema tests in `api/v1beta1`.
- **A new child resource type** needs `+kubebuilder:rbac` markers on the reconciler, `make manifests`, an entry in
  `CacheByObject`, a watch with a predicate in `SetupWithManager`, and the ownership labels and annotation.
- **A new operator policy** is a manager flag, not a spec field; document it in [Configuration](configuration.md).
- **A new metric** goes into `internal/metrics` without per-preview labels, moves at the same transition as an
  Event, and gets a panel in `grafana/custom-metrics/config.yaml`.
- **The PR workflow example** is checked by a test that extracts the manifest from its "Apply the PreviewEnv" step:
  keep that step name and the `<<EOF` heredoc, and add new `${VAR}`s to the test's sample values.
- After changing Go code: `make lint-fix`, `make test` and, before committing, `make verify`. For routing, webhook or deployment changes, also
  `make test-e2e`.
