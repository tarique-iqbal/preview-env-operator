# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

@AGENTS.md

`AGENTS.md` above is Kubebuilder's generic guide: which files are generated and must not be edited, scaffold markers, CLI usage, and logging style. This file adds what is specific to this project.

## What this is

This is a Kubernetes operator built with Kubebuilder v4.16.0 and controller-runtime. It manages a namespaced `PreviewEnv` custom resource (`apps.portfolio.dev`). Each `PreviewEnv` provisions an isolated preview environment for a PR or branch: a Namespace, Deployment, Service, Gateway API HTTPRoute, ResourceQuota and NetworkPolicy. It tears the environment down on delete or when the TTL expires. Module: `github.com/tarique-iqbal/preview-env-operator`.

## Toolchain

- `go.mod` declares `go 1.26.0` and pins `toolchain go1.26.12`. If the local Go is older, `GOTOOLCHAIN=auto` downloads the pinned version. Don't drop back to go1.26.0: it breaks `make test`, because `-coverprofile` fails with `no such tool "covdata"` on packages that have no tests.
- The Makefile installs tools such as controller-gen, kustomize, setup-envtest and golangci-lint into `bin/`, which is gitignored. The kubebuilder CLI is also kept at `bin/kubebuilder`. Use it to scaffold new APIs and webhooks.

## Commands

- `make manifests generate`: regenerate the CRD, RBAC and webhook YAML and the deepcopy code. Run it after any change in `api/` or to a `+kubebuilder` marker.
- `make test`: unit tests plus envtest tests (a real kube-apiserver and etcd, Kubernetes 1.37 binaries in `bin/k8s/`). It also runs manifests, generate, fmt and vet first. The e2e tests are excluded.
- `make lint` / `make lint-fix`: golangci-lint, built with the plugins listed in `.custom-gcl.yml`.
- `make lint-workflows`: actionlint on `.github/workflows/` and `examples/github-actions/`. It runs shellcheck on `run:` scripts only when `shellcheck` is on the PATH (it is on GitHub runners).
- `make verify`: fails if `make manifests generate fmt` or `go mod tidy` would change anything (needs a clean tree; runs in CI). `make vulncheck`: govulncheck, also in CI and weekly. A finding is fixed by bumping the module, or the `toolchain` line for the standard library.
- `make run`: run the manager against the current kubeconfig. `make install` / `make deploy IMG=...`: apply the CRDs, or deploy the full operator.
- `make test-e2e`: creates the kind cluster `preview-env-operator-test-e2e`, installs cert-manager, the standard Gateway API CRDs and Envoy Gateway (without its bundled experimental CRDs), runs `test/e2e` (build tag `e2e`), then deletes the cluster. The cluster is left behind when the suite fails. On Linux, running it next to another kind cluster can exhaust `fs.inotify.max_user_instances` and break the cluster (kube-proxy: "too many open files").

Tests are Ginkgo/Gomega suites, and each package has one `suite_test.go` that starts envtest. To run one package or one spec:
```
export KUBEBUILDER_ASSETS="$(bin/setup-envtest use 1.37 --bin-dir "$(pwd)/bin" -p path)"
go test ./internal/controller/ -v -ginkgo.focus "PreviewEnv Controller"
```

## Documentation

`README.md` stays short: overview, example, quick start, links. The detailed, behavior-level documentation lives in `docs/` (api, architecture, lifecycle, routing, security, configuration, observability, development, releasing). When behavior, flags, status reasons, Events or metrics change, update the matching document in the same change. Docs describe the current state only.

## Releases

A pushed tag `vX.Y.Z` on `main` runs `.github/workflows/release.yml`: lint, tests and e2e again, a multi-arch image (amd64, arm64; the Dockerfile cross-compiles) pushed to GHCR with SBOM, provenance and a cosign signature, and a GitHub Release with `install.yaml` pinned by digest and notes from `hack/release-notes.sh`. Running it by hand is a dry run. Only exact version tags are published; `install.yaml` is not committed.

## API versions and conversion

- **v1beta1 is the hub and the storage version** (`+kubebuilder:storageversion`, `Hub()` in `api/v1beta1/previewenv_conversion.go`). **v1alpha1 is a spoke**: `ConvertTo`/`ConvertFrom` live in `api/v1alpha1/previewenv_conversion.go`. Any field added to either version needs conversion code, and the conversion must round-trip v1alpha1 objects without loss.
- Webhooks for defaulting, validation and conversion are all in `internal/webhook/v1beta1/`. Admission-time schema rules, such as DNS-label and TTL checks, belong in CEL `+kubebuilder:validation:XValidation` markers on the types. Use webhook validation only for checks that CEL can't express.
- The controller reconciles the hub type, v1beta1. Its envtest suite registers only v1beta1 in the scheme it gives envtest: with both versions there, envtest would wire up a conversion webhook that the suite doesn't run.

## Controller invariants (design spec summary)

- **Idempotency**: reconcile children with server-side apply or deterministic create/update checks. Reconciling the same state again must make no writes.
- **No owner references.** Children live in the preview namespace `preview-<ns>-<name>` (`NamespaceName`), not next to their PreviewEnv, and owner references can't cross namespaces. Every child carries the label `app.kubernetes.io/managed-by: preview-env-operator`, the label `previewenv.portfolio.dev/owner-uid` and the annotation `previewenv.portfolio.dev/owner: <ns>/<name>`. Watches map children back through that annotation (`handler.EnqueueRequestsFromMapFunc`), and the manager's cache holds only labeled children (`CacheByObject`).
- **Namespace safety**: a namespace whose owner-uid label doesn't match is never adopted, changed or deleted. It is created with `Create`, not apply, so an existing one fails instead of being taken over.
- **Finalizer** `previewenv.portfolio.dev/cleanup`: add it *before* creating anything. On deletion, cleanup deletes the preview namespace, which removes every child, and removes the finalizer once it's gone, or after `--cleanup-timeout` (default 10m) so a stuck namespace can't block the PreviewEnv forever.
- **Status** is written only through `Status().Update()`. Use `phase` (Pending/Provisioning/Ready/Expired/Failed), `url`, `observedGeneration` (set it on every write) and the `metav1.Condition` types `Ready`, `RouteConfigured` and `QuotaApplied`.
- **Watches** on owned Deployment and HTTPRoute objects use `builder.WithPredicates`, so that only meaningful status or generation changes trigger a reconcile and metadata-only edits do not cause loops.
- **TTL**: compute the remaining TTL on every reconcile and return `ctrl.Result{RequeueAfter: remaining}`. On expiry, either delete the CR or scale it to zero and set `phase: Expired`, according to the spec. Time comes from the reconciler's injectable `Clock`; tests use a fake clock.
- **Routing**: one HTTPRoute per preview attaches to a shared Gateway; `RouteConfigured` is read from the route's `status.parents` entry for that Gateway. The controller is the authority on host collisions: the oldest live PreviewEnv with a host wins (`hostOwner`). Host lookups use the `internal/index` field index through `PreviewEnvReconciler.CacheReader`, which must be a cache (the manager's cache in `main.go`, a suite-started cache in tests). The manager exits at startup if the Gateway API CRDs are missing.
- **Limits and policy are manager flags, not API fields** (`--max-previews`, `--max-previews-per-namespace`, `--expired-retention`, `--allowed-ingress-namespaces`), so they need no conversion code. The cap check (`internal/controller/limits.go`) runs before the namespace is created. Active means provisioned (`status.namespace` set) and not being deleted. Active previews are always admitted, and waiting ones are admitted oldest first; a waiting preview reports `Pending` / `LimitReached`. Counts come from `CacheReader`.
- **Metrics** live in `internal/metrics` and are registered on controller-runtime's registry. Counters move at the same transitions that emit Events. No per-preview labels. Reconcile duration and errors come from controller-runtime's built-in metrics; don't duplicate them. The Grafana dashboards in `grafana/` are generated by the Kubebuilder grafana plugin from `grafana/custom-metrics/config.yaml`.
- **The PR workflow example** in `examples/github-actions/` is checked by CI. `api/v1beta1/example_workflow_test.go` extracts the heredoc manifest from the deploy job's "Apply the PreviewEnv" step and creates it against the CRD, so keep that step name and the `<<EOF` heredoc, and add any new `${VAR}` to the test's sample values. The e2e suite applies `rbac.yaml` and checks it with `kubectl auth can-i`.
- New child resource types need `+kubebuilder:rbac` markers on the reconciler, followed by `make manifests`, and an entry in `CacheByObject`. The Gateway API (`sigs.k8s.io/gateway-api`, pinned to v1.6.x because v1.7 requires Go 1.27) is registered in the scheme in `cmd/main.go` and in the controller suite, which loads the HTTPRoute CRD from the module cache.
